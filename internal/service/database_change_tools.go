package service

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type databaseToolDiff struct {
	SourceTable string `json:"sourceTable"`
	TargetTable string `json:"targetTable"`
	Offset      int    `json:"offset"`
	Limit       int    `json:"limit"`
}

type databaseToolSync struct {
	databaseToolDiff
	Fingerprint string   `json:"fingerprint"`
	RowIDs      []string `json:"rowIds"`
}

type databaseToolArchive struct {
	BackupID string `json:"backupId"`
}

func (p databaseToolDiff) validate() error {
	if !toolDatabaseIdentifier.MatchString(p.SourceTable) || !toolDatabaseIdentifier.MatchString(p.TargetTable) ||
		p.Offset < 0 || p.Limit < 1 || p.Limit > 20 {
		return ErrToolArguments
	}
	return nil
}

func (p databaseToolSync) validate() error {
	if p.databaseToolDiff.validate() != nil || len(p.RowIDs) == 0 || len(p.RowIDs) > p.Limit || !databaseToolDigest(p.Fingerprint) {
		return ErrToolArguments
	}
	for i, id := range p.RowIDs {
		if !databaseToolDigest(id) || slices.Contains(p.RowIDs[:i], id) {
			return ErrToolArguments
		}
	}
	return nil
}

func databaseToolDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func (p databaseToolArchive) validate() error {
	id, err := uuid.Parse(p.BackupID)
	if err != nil || id.String() != p.BackupID {
		return ErrToolArguments
	}
	return nil
}

func (s *Service) registerDatabaseChangeTools() error {
	const db = ToolDatabaseResource
	if err := errors.Join(
		registerPairedTool(s, "database.diff_rows", db, db, 0, databaseToolDiff.validate, s.diffDatabaseTool),
		registerPairedTool(s, "database.sync_rows", db, db, ToolWrite, databaseToolSync.validate, s.syncDatabaseTool),
		registerTool(s, "database.backup", db, ToolWrite, func(struct{}) error { return nil }, s.backupDatabaseTool),
		registerTool(s, "database.verify_backup", db, 0, databaseToolArchive.validate, s.verifyDatabaseTool),
		registerPairedTool(s, "database.trial_restore", db, db, ToolWrite, databaseToolArchive.validate, s.restoreDatabaseTool),
	); err != nil {
		return err
	}
	for name, inspect := range map[string]func(context.Context, ToolTarget, json.RawMessage) (ToolChangePreview, error){
		"database.sync_rows":     s.inspectDatabaseToolSync,
		"database.backup":        s.inspectDatabaseToolBackup,
		"database.trial_restore": s.inspectDatabaseToolRestore,
	} {
		policy := toolChangePolicy{manual: true, inspect: inspect}
		switch name {
		case "database.sync_rows":
			policy.reconcile = s.reconcileDatabaseToolSync
		case "database.backup":
			policy.reconcile = s.reconcileDatabaseToolBackup
		case "database.trial_restore":
			policy.reconcile = s.reconcileDatabaseToolRestore
		}
		if err := s.configureToolChange(name, policy); err != nil {
			return err
		}
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	for _, name := range []string{"database.sync_rows", "database.trial_restore"} {
		tool := s.tools.registry[name]
		tool.readPeer = true
		s.tools.registry[name] = tool
	}
	return nil
}

func (target ToolTarget) databaseEndpoint(table string) DatabaseCompareEndpoint {
	db := target.grant.database
	return DatabaseCompareEndpoint{WorkspaceID: target.grant.spec.WorkspaceID, ConnectionID: db.profile.ID,
		Database: db.database, Schema: db.schema, Table: table}
}

func (p databaseToolDiff) comparison(target ToolTarget) DatabaseDataCompareInput {
	return DatabaseDataCompareInput{Source: target.peer.databaseEndpoint(p.SourceTable),
		Target: target.databaseEndpoint(p.TargetTable), Offset: p.Offset, Limit: p.Limit}
}

func (target ToolTarget) databaseOutput(content any) ToolOutput {
	output := ToolOutput{Content: content, secrets: []string{target.grant.database.password}}
	if target.peer != nil {
		output.secrets = append(output.secrets, target.peer.grant.database.password)
	}
	return output
}

func (s *Service) diffDatabaseTool(ctx context.Context, target ToolTarget, p databaseToolDiff) (ToolOutput, error) {
	result, err := s.compareDatabaseToolRows(ctx, p.comparison(target), false)
	output := target.databaseOutput(result)
	output.Truncated = result.HasMore || result.Truncated
	return output, err
}

func (s *Service) compareDatabaseToolRows(ctx context.Context, input DatabaseDataCompareInput, forSync bool) (result DatabaseDataCompareResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, toolDatabaseTimeout)
	defer cancel()
	err = s.withDatabaseComparison(ctx, input.Source, input.Target, func(ctx context.Context, from, to *sql.Tx, engine string) error {
		if forSync {
			if err := pinDatabaseToolSync(ctx, from, to, engine, input.Source, input.Target, false); err != nil {
				return err
			}
		} else if err := pinDatabaseToolRows(ctx, from, to, engine, input.Source, input.Target); err != nil {
			return err
		}
		result = DatabaseDataCompareResult{Source: input.Source, Target: input.Target, Engine: engine,
			ComparisonMode: "full", Consistency: "independentRepeatableRead"}
		return compareDatabaseData(ctx, from, to, input, &result, nil)
	})
	return result, err
}

func pinDatabaseToolRows(ctx context.Context, source, target *sql.Tx, engine string, from, to DatabaseCompareEndpoint) error {
	if engine == DatabaseMySQL {
		if err := pinMySQLToolRows(ctx, source, from); err != nil {
			return err
		}
		return pinMySQLToolRows(ctx, target, to)
	}
	if engine != DatabasePostgres {
		return errToolDatabaseUnsupported
	}
	if _, err := pinToolDatabaseRelation(ctx, source, &toolDatabase{engine: engine, schema: from.Schema}, from.Table); err != nil {
		return err
	}
	_, err := pinToolDatabaseRelation(ctx, target, &toolDatabase{engine: engine, schema: to.Schema}, to.Table)
	return err
}

func pinMySQLToolRows(ctx context.Context, tx *sql.Tx, endpoint DatabaseCompareEndpoint) error {
	if endpoint.Database == "" || endpoint.Schema != endpoint.Database {
		return ErrToolDenied
	}
	if err := checkMySQLToolVersion(ctx, tx); err != nil {
		return err
	}
	// Comparison transactions return their connections to the pool. Acquire a
	// transaction-scoped metadata lock before reading the catalog, without
	// leaving a session-scoped HANDLER open on that connection.
	relation := databaseSyncQualified(DatabaseMySQL, endpoint)
	if _, err := tx.ExecContext(ctx, "SELECT 1 FROM "+relation+" LIMIT 0"); err != nil {
		return err
	}
	// A temporary table can shadow a permanent table in information_schema.
	var name, ddl string
	if err := tx.QueryRowContext(ctx, "SHOW CREATE TABLE "+relation).Scan(&name, &ddl); err != nil {
		return err
	}
	var safe bool
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) = 1 FROM information_schema.TABLES t
		WHERE t.TABLE_SCHEMA = ? AND t.TABLE_NAME = ? AND t.TABLE_TYPE = 'BASE TABLE' AND t.ENGINE = 'InnoDB'
		AND (SELECT COUNT(*) > 0 AND COUNT(SUB_PART) = 0 FROM information_schema.STATISTICS i
		     WHERE i.TABLE_SCHEMA=t.TABLE_SCHEMA AND i.TABLE_NAME=t.TABLE_NAME AND i.INDEX_NAME='PRIMARY')`,
		endpoint.Schema, endpoint.Table).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe || !strings.HasPrefix(ddl, "CREATE TABLE ") {
		return errors.New("MySQL 逐行比较和同步需要具有完整主键的 InnoDB 普通表")
	}
	return nil
}

func checkMySQLToolSyncTarget(ctx context.Context, tx *sql.Tx, to DatabaseCompareEndpoint) error {
	// TRIGGERS silently omits triggers without TRIGGER privilege. Check visibility
	// explicitly. INNODB_FOREIGN also covers child tables outside this grant;
	// fail closed if the server won't let us verify incoming references.
	var visible, safe bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM (
			SELECT GRANTEE FROM information_schema.USER_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER'
			UNION ALL SELECT GRANTEE FROM information_schema.SCHEMA_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER' AND TABLE_SCHEMA=?
			UNION ALL SELECT GRANTEE FROM information_schema.TABLE_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER' AND TABLE_SCHEMA=? AND TABLE_NAME=?
		) p WHERE BINARY GRANTEE=BINARY CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(),'@',1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(),'@',-1)))
	), NOT EXISTS (SELECT 1 FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA=? AND EVENT_OBJECT_TABLE=?)
	AND NOT EXISTS (SELECT 1 FROM information_schema.INNODB_FOREIGN WHERE LOWER(REF_NAME)=LOWER(?))`,
		to.Schema, to.Schema, to.Table, to.Schema, to.Table, to.Schema+"/"+to.Table).Scan(&visible, &safe)
	if err != nil {
		return fmt.Errorf("无法核验 MySQL 目标表的触发器和传入外键: %w", err)
	}
	if !visible || !safe {
		return errors.New("MySQL 逐行同步需要可核验且没有触发器或传入外键的目标表")
	}
	return nil
}

func pinDatabaseToolSync(ctx context.Context, source, target *sql.Tx, engine string, from, to DatabaseCompareEndpoint, write bool) error {
	if write && engine == DatabasePostgres {
		// This lock prevents trigger and foreign key DDL between validation and writes.
		relation := databaseSyncQualified(engine, to)
		if _, err := target.ExecContext(ctx, "LOCK TABLE ONLY "+relation+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	if err := pinDatabaseToolRows(ctx, source, target, engine, from, to); err != nil {
		return err
	}
	if engine == DatabaseMySQL {
		return checkMySQLToolSyncTarget(ctx, target, to)
	}
	var safe bool
	err := target.QueryRowContext(ctx, `SELECT NOT c.relhastriggers AND NOT c.relhasrules
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE inhrelid = c.oid)
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE contype='f' AND confrelid=c.oid)
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=$1 AND c.relname=$2`, to.Schema, to.Table).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("逐行同步要求目标表没有触发器、规则、继承或传入外键")
	}
	return nil
}

func (s *Service) inspectDatabaseToolSync(ctx context.Context, target ToolTarget, raw json.RawMessage) (ToolChangePreview, error) {
	var p databaseToolSync
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolChangePreview{}, err
	}
	result, err := s.compareDatabaseToolRows(ctx, p.comparison(target), true)
	if err != nil {
		return ToolChangePreview{}, err
	}
	if result.ComparisonMode != "full" || !result.CanDelete || result.Fingerprint != p.Fingerprint || len(result.SourceOnlyColumns) != 0 || len(result.TargetOnlyColumns) != 0 {
		return ToolChangePreview{}, errors.New("库表、方向或行版本已变化，或两端列不完整，请重新比较")
	}
	rows := make([]DatabaseRowDifference, 0, len(p.RowIDs))
	for _, row := range result.Differences {
		if slices.Contains(p.RowIDs, row.ID) && (row.Kind == "sourceOnly" || row.Kind == "changed" || row.Kind == "targetOnly") {
			rows = append(rows, row)
		}
	}
	if len(rows) != len(p.RowIDs) {
		return ToolChangePreview{}, errors.New("审批行必须来自当前差异页")
	}
	difference, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return ToolChangePreview{}, err
	}
	if len(difference) > 32<<10 {
		return ToolChangePreview{}, errors.New("审批范围过大，请减少所选行数")
	}
	tableName := func(e DatabaseCompareEndpoint) string {
		if result.Engine == DatabaseMySQL {
			return e.Database + "." + e.Table
		}
		return e.Database + "." + e.Schema + "." + e.Table
	}
	return ToolChangePreview{Version: result.Fingerprint, Risk: "high",
		Command:      fmt.Sprintf("%s → %s · 键 %v", tableName(result.Source), tableName(result.Target), result.KeyColumns),
		Difference:   SanitizeText(string(difference), target.grant.database.password, target.peer.grant.database.password),
		Impact:       fmt.Sprintf("同步这 %d 行。批次可能分别提交。", len(rows)),
		Verification: "按键核对写入值和批次日志。",
		Recovery:     "核对已提交和状态未知的批次，刷新差异后逐行重新审批。需要补偿时先核对独立备份。"}, nil
}

func (s *Service) syncDatabaseTool(ctx context.Context, target ToolTarget, p databaseToolSync) (ToolOutput, error) {
	job, err := s.PreviewDatabaseSync(ctx, DatabaseSyncInput{Comparison: p.comparison(target),
		ComparisonFingerprint: target.changeVersion, IncludedDifferenceIDs: &p.RowIDs, Update: true, Delete: true, toolScoped: true})
	if err != nil {
		return ToolOutput{}, err
	}
	if err := checkpointAgentReceipt(ctx, job.ID); err != nil {
		return ToolOutput{}, err
	}
	job, err = s.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: job.ID, SelectionRevision: job.Selection.Revision, toolScoped: true})
	if err == nil && job.Status != "complete" {
		err = fmt.Errorf("同步状态 %s。%s", job.Status, job.Error)
	}
	return target.databaseOutput(map[string]any{"job": job,
		"recovery": "核对已提交、失败和状态未知的批次，刷新差异后逐行重新审批。"}), err
}

func (s *Service) databaseToolArchivePath(target ToolTarget, id string) string {
	endpoint := target.databaseEndpoint("")
	// The namespace includes profile identity and configuration, with no client path input.
	profile := target.grant.database.profile
	scope := databaseSyncFingerprint([]any{profile.ID, profile.ServerID, profile.Host, profile.Port,
		profile.Transport, profile.SocketPath, profile.ContainerID, profile.Username, endpoint.Database, endpoint.Schema})
	return filepath.Join(s.dataDir, "database-tool-backups", hex.EncodeToString(scope[:]), id+".tfbackup")
}

func (s *Service) inspectDatabaseToolBackup(ctx context.Context, target ToolTarget, _ json.RawMessage) (ToolChangePreview, error) {
	endpoint := target.databaseEndpoint("")
	binding, err := s.databaseBackupTarget(endpoint.WorkspaceID, endpoint.ConnectionID)
	if err != nil || binding.lifetime != target.grant.database.lifetime {
		return ToolChangePreview{}, ErrToolDenied
	}
	version := databaseSyncFingerprint(binding.restoreKey)
	return ToolChangePreview{Version: hex.EncodeToString(version[:]), Risk: "high",
		Command:      "备份 " + endpoint.Database + "." + endpoint.Schema,
		Impact:       "读取所选数据库范围并创建本地备份。非事务表预检失败时停止。",
		Verification: "核验备份包与载荷校验和。", Recovery: "检查备份日志和部分文件位置后重新创建。"}, ctx.Err()
}

func (s *Service) backupDatabaseTool(ctx context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
	id := uuid.NewString()
	if err := checkpointAgentReceipt(ctx, id); err != nil {
		return ToolOutput{}, err
	}
	endpoint := target.databaseEndpoint("")
	path := s.databaseToolArchivePath(target, id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return ToolOutput{}, err
	}
	binding, err := s.databaseBackupTarget(endpoint.WorkspaceID, endpoint.ConnectionID)
	if err != nil || binding.lifetime != target.grant.database.lifetime {
		return ToolOutput{}, ErrToolDenied
	}
	version := databaseSyncFingerprint(binding.restoreKey)
	if hex.EncodeToString(version[:]) != target.changeVersion {
		return ToolOutput{}, ErrToolDenied
	}
	result, err := s.CreateDatabaseBackup(ctx, endpoint.WorkspaceID, endpoint.ConnectionID,
		DatabaseBackupInput{Path: path, Database: endpoint.Database, Schema: endpoint.Schema, scheduledSession: &binding.restoreKey}, nil)
	if err != nil {
		return target.databaseOutput(map[string]any{"backupId": id, "partialPath": result.PartialPath,
			"recovery": "检查数据库备份作业日志，确认部分文件状态后重新建包。"}), err
	}
	return target.databaseOutput(map[string]any{"backupId": id, "manifest": result.Manifest}), nil
}

func (s *Service) verifyDatabaseTool(ctx context.Context, target ToolTarget, p databaseToolArchive) (ToolOutput, error) {
	manifest, err := s.VerifyDatabaseBackup(ctx, s.databaseToolArchivePath(target, p.BackupID))
	return target.databaseOutput(manifest), err
}

func (s *Service) databaseToolRestoreInput(target ToolTarget, p databaseToolArchive) (DatabaseRestoreInput, error) {
	db, source := target.grant.database, target.peer.grant.database
	switch db.profile.Environment {
	case "development", "local", "test":
	default:
		return DatabaseRestoreInput{}, errors.New("请选择标为本地、开发或测试的空数据库进行试恢复")
	}
	if db.engine != source.engine || db.engine == DatabasePostgres && db.schema != source.schema ||
		db.lifetime == source.lifetime && db.database == source.database {
		return DatabaseRestoreInput{}, errors.New("试恢复需要同引擎、同 PostgreSQL schema 的独立空库")
	}
	return DatabaseRestoreInput{Path: s.databaseToolArchivePath(*target.peer, p.BackupID), Database: db.database}, nil
}

func (s *Service) inspectDatabaseToolRestore(ctx context.Context, target ToolTarget, raw json.RawMessage) (ToolChangePreview, error) {
	var p databaseToolArchive
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolChangePreview{}, err
	}
	input, err := s.databaseToolRestoreInput(target, p)
	if err != nil {
		return ToolChangePreview{}, err
	}
	endpoint := target.databaseEndpoint("")
	preview, err := s.PreviewDatabaseRestore(ctx, endpoint.WorkspaceID, endpoint.ConnectionID, input)
	if err != nil {
		return ToolChangePreview{}, err
	}
	source := target.peer.databaseEndpoint("")
	if preview.Manifest.Database != source.Database || preview.Manifest.Schema != source.Schema {
		return ToolChangePreview{}, ErrToolDenied
	}
	details, err := json.MarshalIndent(preview.Objects, "", "  ")
	if err != nil {
		return ToolChangePreview{}, err
	}
	if len(details) > 32<<10 {
		return ToolChangePreview{}, errors.New("试恢复审批的对象范围过大")
	}
	return ToolChangePreview{Version: preview.PreviewToken, Risk: "high",
		Command:    "试恢复 " + source.Database + "." + source.Schema + " → " + endpoint.Database + "." + endpoint.Schema,
		Difference: string(details), Impact: "将已核验备份导入指定的空试恢复库。",
		Verification: "核对导入状态与目标库对象。",
		Recovery:     "检查试恢复结果和目标目录。核对已创建对象后使用新的空目标库重新预览。"}, nil
}

func (s *Service) restoreDatabaseTool(ctx context.Context, target ToolTarget, p databaseToolArchive) (ToolOutput, error) {
	input, err := s.databaseToolRestoreInput(target, p)
	if err != nil {
		return ToolOutput{}, err
	}
	input.PreviewToken = target.changeVersion
	endpoint := target.databaseEndpoint("")
	result, err := s.RestoreDatabaseBackup(ctx, endpoint.WorkspaceID, endpoint.ConnectionID, input)
	return target.databaseOutput(map[string]any{"result": result, "target": endpoint,
		"recovery": "如果恢复中断，核对已创建对象及内容，再选择新的空目标库重新预览。"}), err
}

func (s *Service) reconcileDatabaseToolSync(ctx context.Context, target ToolTarget, raw json.RawMessage) (any, error) {
	if target.changeBackup == "" {
		return nil, errAgentMutationAbsent
	}
	record, err := s.loadDatabaseSync(target.changeBackup)
	if err != nil {
		return nil, err
	}
	var request databaseToolSync
	if json.Unmarshal(raw, &request) != nil || request.validate() != nil || !record.ToolScoped || target.changeVersion != request.Fingerprint ||
		record.Job.ComparisonFingerprint != request.Fingerprint || record.Input.IncludedDifferenceIDs == nil ||
		!slices.Equal(*record.Input.IncludedDifferenceIDs, request.RowIDs) {
		return nil, ErrToolDenied
	}
	// Reconnection may replace a workspace, never the saved connection, database or table.
	current := request.comparison(target)
	record.Job.Source.WorkspaceID, record.Job.Target.WorkspaceID = current.Source.WorkspaceID, current.Target.WorkspaceID
	if record.Job.Source != current.Source || record.Job.Target != current.Target {
		return nil, ErrToolDenied
	}
	job, err := s.reviewDatabaseSync(ctx, &record, false)
	if err != nil {
		return nil, err
	}
	if job.Review != nil && job.Review.Matched == len(request.RowIDs) && job.Review.Unfinished == 0 && job.Review.Conflicts == 0 {
		return map[string]any{"jobId": job.ID, "review": job.Review}, nil
	}
	if job.Review != nil && job.Review.Matched == 0 && job.Review.Unfinished == len(request.RowIDs) && job.Review.Conflicts == 0 &&
		!slices.ContainsFunc(job.Batches, func(batch DatabaseSyncBatch) bool {
			return batch.Status == "unknown" || batch.Status == "applying" || batch.Status == "committed"
		}) {
		return nil, errAgentMutationAbsent
	}
	return nil, fmt.Errorf("核对同步作业 %s 的批次记录与目标行", job.ID)
}

func (s *Service) reconcileDatabaseToolBackup(ctx context.Context, target ToolTarget, _ json.RawMessage) (any, error) {
	if target.changeBackup == "" {
		return nil, errAgentMutationAbsent
	}
	id := target.changeBackup
	manifest, err := s.VerifyDatabaseBackup(ctx, s.databaseToolArchivePath(target, id))
	if err != nil {
		return nil, err
	}
	return map[string]any{"backupId": id, "manifest": manifest}, nil
}

func (s *Service) reconcileDatabaseToolRestore(ctx context.Context, target ToolTarget, raw json.RawMessage) (any, error) {
	if target.changeBackup == "" {
		return nil, errAgentMutationAbsent
	}
	var job DatabaseBackupJob
	id := target.changeBackup
	if uuid.Validate(id) != nil {
		return nil, ErrToolArguments
	}
	data, err := os.ReadFile(filepath.Join(s.dataDir, "database-backup-jobs", id+".json"))
	if err == nil {
		err = json.Unmarshal(data, &job)
	}
	if err == nil && job.ID == id && job.Kind == "restore" && job.Status == "restore-verified" {
		return map[string]any{"jobId": job.ID, "status": job.Status}, nil
	}
	_, inspectErr := s.inspectDatabaseToolRestore(ctx, target, raw)
	return nil, errors.Join(fmt.Errorf("核对试恢复作业 %s", target.changeBackup), err, inspectErr)
}
