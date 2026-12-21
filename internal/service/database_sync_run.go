package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

var errDatabaseSyncVerificationOrder = errors.New("目标复核期间排序规则已变化")

func (s *Service) RunDatabaseSync(ctx context.Context, input DatabaseSyncRunInput) (DatabaseSyncJob, error) {
	lockKey := s.dataDir + ":" + input.JobID
	if _, running := runningDatabaseSyncJobs.LoadOrStore(lockKey, struct{}{}); running {
		return DatabaseSyncJob{}, errors.New("同步任务正在运行")
	}
	defer runningDatabaseSyncJobs.Delete(lockKey)
	record, err := s.loadDatabaseSync(input.JobID)
	if err != nil {
		return record.view(), err
	}
	if record.Job.Status == "blocked" || record.needsPreview() {
		return record.view(), nil
	}
	selection := record.Job.Selection
	if record.ToolScoped && !input.toolScoped {
		return record.view(), errors.New("请通过共享工具重新审批并核对该作业")
	}
	if (input.SelectionRevision != 0 || record.Input.IncludedDifferenceIDs != nil && !input.ReviewOnly) &&
		(selection == nil || input.SelectionRevision != selection.Revision || !selection.Selected) {
		return record.view(), errors.New("同步选择已变化，请重新读取作业")
	}
	if input.ReviewOnly && (record.Version < 3 || len(input.RetryIDs) > 0) {
		return record.view(), errors.New("仅支持复核数据差异作业")
	}
	if record.Job.Status == "complete" && !input.ReviewOnly {
		return record.view(), nil
	}
	from, to := record.Job.Source, record.Job.Target
	if record.Input.IncludedDifferenceIDs != nil && ((input.SourceWorkspaceID != "" && input.SourceWorkspaceID != from.WorkspaceID) || (input.TargetWorkspaceID != "" && input.TargetWorkspaceID != to.WorkspaceID)) {
		return record.view(), errors.New("审批连接范围已变化，请重新比较")
	}
	if input.SourceWorkspaceID != "" {
		from.WorkspaceID = input.SourceWorkspaceID
	}
	if input.TargetWorkspaceID != "" {
		to.WorkspaceID = input.TargetWorkspaceID
	}
	pause := func(err error) (DatabaseSyncJob, error) {
		if record.Job.Status == "complete" || input.ReviewOnly {
			return record.view(), err
		}
		record.Job.Status, record.Job.Error = "paused", err.Error()
		if progress := record.Job.Progress; progress != nil {
			progress.Phase, progress.Concurrency, progress.ETASeconds = "paused", 0, nil
		}
		return record.view(), s.saveDatabaseSync(record)
	}
	sourceSignature, err := s.databaseSyncSignature(from)
	if err != nil {
		return pause(err)
	}
	targetSignature, err := s.databaseSyncSignature(to)
	if err != nil {
		return pause(err)
	}
	if sourceSignature != record.SourceSignature || targetSignature != record.TargetSignature {
		return s.databaseSyncIdentityPause(&record, "连接配置已变化，请重新预览")
	}
	source, sourceLifetime, sourceEngine, err := s.DatabaseSession(from.WorkspaceID, from.ConnectionID, from.Database)
	if err != nil {
		return pause(err)
	}
	target, targetLifetime, targetEngine, err := s.databaseTargetSession(to.WorkspaceID, to.ConnectionID, to.Database, !input.ReviewOnly)
	if err != nil {
		return pause(err)
	}
	// Profile replacement closes the old session. Recheck after acquiring
	// both pools so a concurrent reconnect cannot substitute a different target.
	if current, err := s.databaseSyncSignature(from); err != nil || current != sourceSignature || sourceLifetime.Err() != nil {
		return pause(errors.New("源连接已切换，请重新连接"))
	}
	if current, err := s.databaseSyncSignature(to); err != nil || current != targetSignature || targetLifetime.Err() != nil {
		return pause(errors.New("目标连接已切换，请重新连接"))
	}
	if sourceEngine != record.Job.Engine || targetEngine != record.Job.Engine {
		return s.databaseSyncIdentityPause(&record, "数据库引擎已变化，请重新预览")
	}
	if input.ReviewOnly {
		record.Job.Source, record.Job.Target = from, to
		return s.reviewDatabaseSync(ctx, &record, false)
	}
	if record.Input.IncludedDifferenceIDs != nil && record.Job.Status == "ready" {
		request := record.Input.Comparison
		request.Source, request.Target = from, to
		var current DatabaseDataCompareResult
		if record.ToolScoped {
			current, err = s.compareDatabaseToolRows(ctx, request, true)
		} else {
			current, err = s.CompareDatabaseData(ctx, request)
		}
		if err != nil {
			return record.view(), err
		}
		if current.ComparisonMode != "full" || current.Fingerprint != record.Job.ComparisonFingerprint {
			return s.databaseSyncIdentityPause(&record, "比较范围或行版本已变化，请返回对比页重新审批")
		}
	}
	if len(input.RetryIDs) > 0 {
		if input.SelectionRevision == 0 || len(record.Job.RetryIDs) != 0 || len(input.ExcludeOperations) > 0 {
			return record.view(), errors.New("请重新读取失败记录")
		}
		for _, b := range record.Job.Batches {
			if b.Status == "unknown" || b.Status == "applying" {
				return record.view(), errors.New("请先核对提交状态")
			}
		}
		if _, err := record.retryBatch(input.RetryIDs); err != nil {
			return record.view(), err
		}
		record.Job.RetryIDs = input.RetryIDs
	}
	// Older callers can still submit exclusions by index for an untouched preview.
	if len(input.ExcludeOperations) != 0 {
		if record.Job.Status != "ready" || record.Job.Mode != "difference" || selection.Revision != 1 {
			return record.view(), errors.New("仅可调整尚未执行的数据同步计划")
		}
		excluded := make([]string, 0, len(input.ExcludeOperations))
		for _, index := range input.ExcludeOperations {
			if index < 0 || index >= len(record.Intents) {
				return record.view(), errors.New("同步计划中的操作选择无效")
			}
			excluded = append(excluded, record.Intents[index].id())
		}
		if err := s.setDatabaseSyncExclusions(ctx, &record, excluded, false); err != nil {
			return record.view(), err
		}
	}
	if selection != nil {
		if !selection.Selected {
			return record.view(), errors.New("此表未选中")
		}
		selection.Revision++
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopSource := context.AfterFunc(sourceLifetime, cancel)
	defer stopSource()
	stopTarget := context.AfterFunc(targetLifetime, cancel)
	defer stopTarget()
	record.Job.Source, record.Job.Target = from, to
	record.Job.Review, record.Job.Remaining = nil, nil
	record.Job.Error = ""
	record.Job.Status = "running"
	if err := s.saveDatabaseSync(record); err != nil {
		return record.view(), err
	}
	switch record.Job.Mode {
	case "schema":
		if err := s.runDatabaseSyncSchema(ctx, source, target, &record); err != nil {
			return record.view(), err
		}
		return record.view(), s.saveDatabaseSync(record)
	case "full":
		if err := s.runDatabaseSyncFull(ctx, source, target, &record); err != nil {
			return record.view(), err
		}
		return record.view(), s.saveDatabaseSync(record)
	}
	if record.Version >= 3 {
		if len(record.Job.RetryIDs) > 0 {
			return s.retryDatabaseSync(ctx, source, target, &record)
		}
		return s.runDatabaseSyncPlan(ctx, source, target, &record)
	}
	// Older persisted plans retain their original batch boundaries.
	for i := range record.Job.Batches {
		if databaseSyncFinished(record.Job.Batches[i].Status) {
			continue
		}
		finished, err := s.runDatabaseSyncBatch(ctx, source, target, &record, i, true)
		if err != nil || !finished {
			return record.view(), err
		}
	}
	for i := range record.Job.Batches {
		if databaseSyncFinished(record.Job.Batches[i].Status) {
			continue
		}
		if ctx.Err() != nil {
			record.Job.Status = "paused"
			record.Job.Error = ctx.Err().Error()
			break
		}
		finished, err := s.runDatabaseSyncBatch(ctx, source, target, &record, i, false)
		if err != nil {
			return record.view(), err
		}
		if !finished {
			break
		}
	}
	if record.Job.Status == "running" {
		comparison := record.Input.Comparison
		comparison.Source, comparison.Target = from, to
		result, err := s.CompareDatabaseData(ctx, comparison)
		if err != nil {
			record.Job.Status = "paused"
			record.Job.Error = err.Error()
		} else if result.ComparisonMode != "full" {
			record.Job.Status = "conflict"
			record.Job.Error = errDatabaseSyncVerificationOrder.Error()
		} else {
			record.Job.Status = "complete"
			record.Job.Remaining = &result.Summary
		}
	}
	return record.view(), s.saveDatabaseSync(record)
}

func (s *Service) databaseSyncIdentityPause(record *databaseSyncRecord, message string) (DatabaseSyncJob, error) {
	record.Job.Status, record.Job.NeedsPreview = "paused", true
	record.Job.Error = message
	record.Job.Review, record.Job.Remaining = nil, nil
	if progress := record.Job.Progress; progress != nil {
		progress.Phase, progress.Concurrency, progress.ETASeconds = "paused", 0, nil
	}
	return record.view(), s.saveDatabaseSync(*record)
}

func databaseSyncFinished(status string) bool {
	return status == "committed" || status == "verified" || status == "skipped"
}

func (s *Service) runDatabaseSyncBatch(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord, index int, preflight bool) (bool, error) {
	batch := &record.Job.Batches[index]
	checkCommit := batch.Status == "applying" || batch.Status == "unknown"
	intents, err := s.databaseSyncIntents(ctx, record, index)
	if err != nil {
		return false, err
	}
	operations := databaseSyncSelected(intents, databaseSyncExclusionSet(record.Job.Selection.Excluded))
	if len(operations) == 0 {
		if preflight {
			return true, nil
		}
		batch.Status, batch.Error = "skipped", ""
		return true, s.saveDatabaseSync(*record)
	}
	var commitBatch func() error
	if !preflight {
		commitBatch = func() error {
			batch.Status = "applying"
			batch.Error = ""
			return s.saveDatabaseSync(*record)
		}
	}
	status, err := applyDatabaseSyncBatch(ctx, source, target, record, operations, checkCommit, commitBatch)
	if preflight && status == "validated" {
		return true, nil
	}
	batch.Status = status
	batch.Error = ""
	if err != nil {
		batch.Error = err.Error()
	}
	if status == "stale" {
		record.Job.Status, record.Job.NeedsPreview, record.Job.Error = "paused", true, batch.Error
	} else if status == "conflict" {
		record.Job.Status = "conflict"
		record.Job.Error = batch.Error
	} else if status == "failed" {
		record.Job.Status = "failed"
		record.Job.Error = batch.Error
	} else if status == "unknown" || status == "pending" {
		record.Job.Status = "paused"
		record.Job.Error = batch.Error
	}
	return status == "committed" || status == "verified", s.saveDatabaseSync(*record)
}

func applyDatabaseSyncBatch(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord, operations []databaseSyncIntent, checkCommit bool, beforeCommit func() error) (string, error) {
	pending := "pending"
	if checkCommit {
		pending = "unknown"
	}
	sourceTx, err := source.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return pending, err
	}
	defer sourceTx.Rollback()
	targetTx, err := target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: beforeCommit == nil})
	if err != nil {
		return pending, err
	}
	defer targetTx.Rollback()
	engine := record.Job.Engine
	if err := databaseSyncSetUTC(ctx, sourceTx, engine); err != nil {
		return pending, err
	}
	if err := databaseSyncSetUTC(ctx, targetTx, engine); err != nil {
		return pending, err
	}
	from, to := record.Job.Source, record.Job.Target
	if record.ToolScoped || record.Input.IncludedDifferenceIDs != nil && engine == DatabasePostgres {
		if err := pinDatabaseToolSync(ctx, sourceTx, targetTx, engine, from, to, beforeCommit != nil); err != nil {
			return "stale", err
		}
	}
	sourceIdentity, err := databaseSyncTableIdentity(ctx, sourceTx, engine, from)
	if errors.Is(err, sql.ErrNoRows) {
		return "stale", errors.New("源表已不存在，请重新预览")
	}
	if err != nil {
		return pending, err
	}
	targetIdentity, err := databaseSyncTableIdentity(ctx, targetTx, engine, to)
	if errors.Is(err, sql.ErrNoRows) {
		return "stale", errors.New("目标表已不存在，请重新预览")
	}
	if err != nil {
		return pending, err
	}
	if sourceIdentity != record.SourceIdentity || targetIdentity != record.TargetIdentity {
		return "stale", errors.New("源表或目标表身份已变化，请重新预览")
	}
	fromLayout, err := readComparisonLayout(ctx, sourceTx, engine, &from)
	if err != nil {
		return pending, err
	}
	toLayout, err := readComparisonLayout(ctx, targetTx, engine, &to)
	if err != nil {
		return pending, err
	}
	if fromLayout.bestEffort || toLayout.bestEffort || databaseSyncLayoutSignature(fromLayout, toLayout) != record.LayoutSignature {
		return "stale", errors.New("库表结构已变化，请重新预览")
	}
	comparison := record.Input.Comparison
	fromDialect := newDatabaseSyncDialect(engine, from, reverseDatabaseMappings(comparison.KeyColumns), reverseDatabaseMappings(comparison.ColumnMappings), fromLayout.structure)
	// Read the current approved source keys after waiting for target locks.
	// A repeatable-read snapshot alone can miss a concurrent edit during that wait.
	fromDialect.shareLock = record.ToolScoped && engine == DatabaseMySQL && beforeCommit != nil
	toDialect := newDatabaseSyncDialect(engine, to, comparison.KeyColumns, comparison.ColumnMappings, toLayout.structure)
	before, after := true, true
	targetRows, err := toDialect.readSyncRows(ctx, targetTx, operations, beforeCommit != nil)
	if err != nil {
		return pending, err
	}
	for i, intent := range operations {
		state := databaseSyncReadDigest(targetRows[i])
		before = before && slices.Equal(intent.Target, state)
		after = after && slices.Equal(intent.Source, state)
	}
	targetRows = nil
	if checkCommit {
		if after {
			return "verified", nil
		}
		if !before {
			return "unknown", errors.New("目标未完整匹配提交前或提交后的状态，请重新比较并核对")
		}
	} else if !before {
		return "conflict", errors.New("目标数据自预览后已变化，请重新预览")
	}
	sourceRows, err := fromDialect.readSyncRows(ctx, sourceTx, operations, false)
	if err != nil {
		return pending, err
	}
	for i, intent := range operations {
		if !slices.Equal(intent.Source, databaseSyncReadDigest(sourceRows[i])) {
			return "conflict", errors.New("源数据自预览后已变化，请重新预览")
		}
	}
	if beforeCommit == nil {
		return "validated", nil
	}
	if record.Version >= 3 {
		if _, err := targetTx.ExecContext(ctx, "SAVEPOINT sync_batch"); err != nil {
			return pending, err
		}
	}
	if err := toDialect.writeBatch(ctx, targetTx, operations, sourceRows); err != nil {
		if ctx.Err() != nil {
			return "pending", ctx.Err()
		}
		if record.Version >= 3 {
			if checkErr := record.locateFailures(ctx, targetTx, toDialect, operations, sourceRows, err); checkErr != nil {
				return pending, checkErr
			}
		}
		return "failed", fmt.Errorf("批次写入失败: %w", err)
	}
	targetRows, err = toDialect.readSyncRows(ctx, targetTx, operations, true)
	if err != nil {
		return pending, err
	}
	for i, intent := range operations {
		if !slices.Equal(intent.Source, databaseSyncReadDigest(targetRows[i])) {
			return "conflict", errors.New("写入后按键回读不一致，本批已回滚")
		}
	}
	if err := beforeCommit(); err != nil {
		return pending, err
	}
	if err := targetTx.Commit(); err != nil {
		return "unknown", fmt.Errorf("提交状态未知: %w", err)
	}
	return "committed", nil
}

func reverseDatabaseMappings(mappings []DatabaseCompareMapping) []DatabaseCompareMapping {
	result := make([]DatabaseCompareMapping, len(mappings))
	for i, mapping := range mappings {
		result[i] = DatabaseCompareMapping{Source: mapping.Target, Target: mapping.Source}
	}
	return result
}

func databaseSyncReadDigest(values [][]byte) []databaseSyncValueDigest {
	if values == nil {
		return nil
	}
	result := make([]databaseSyncValueDigest, len(values))
	for i, value := range values {
		if value == nil {
			result[i].Null = true
		} else {
			result[i].Hash = databaseCompareValueHash(value)
		}
	}
	return result
}
