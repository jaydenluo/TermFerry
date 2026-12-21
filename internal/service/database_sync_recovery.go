package service

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"unicode/utf8"
)

type DatabaseSyncFailure struct {
	ID     string   `json:"id"`
	Batch  int      `json:"batch"`
	Key    []string `json:"key"`
	Reason string   `json:"reason"`
}

type DatabaseSyncReview struct {
	SourceRows int `json:"sourceRows"`
	TargetRows int `json:"targetRows"`
	Matched    int `json:"matched"`
	Skipped    int `json:"skipped"`
	Conflicts  int `json:"conflicts"`
	Unfinished int `json:"unfinished"`
}

// Probe only after a failed write, in the same transaction. Never commit
// diagnostic writes. If the batch alone fails, report that distinction.
func (r *databaseSyncRecord) locateFailures(ctx context.Context, tx *sql.Tx, d databaseSyncDialect, ops []databaseSyncIntent, values [][][]byte, cause error) error {
	reset := func() error { _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT sync_batch"); return err }
	if err := reset(); err != nil {
		return err
	}
	var failures []DatabaseSyncFailure
	add := func(op databaseSyncIntent, reason string) {
		f := DatabaseSyncFailure{ID: op.id(), Batch: op.Batch, Reason: reason}
		for _, part := range op.Key {
			v := string(part)
			if !utf8.Valid(part) {
				v = strconv.QuoteToASCII(v)
			}
			f.Key = append(f.Key, v)
		}
		failures = append(failures, f)
	}
	retrying := databaseSyncExclusionSet(r.Job.RetryIDs)
	for i, op := range ops {
		if err := d.writeBatch(ctx, tx, ops[i:i+1], values[i:i+1]); err != nil {
			add(op, err.Error())
		} else if retrying[op.id()] {
			// A successful probe is rolled back too. Keep this key available
			// for another selective retry without repeating the original error.
			add(op, "重试批次已回滚，单行检查通过，尚未提交")
		}
		if err := reset(); err != nil {
			return err
		}
	}
	if len(failures) == 0 {
		for _, op := range ops {
			add(op, "整批回滚，单行未复现："+cause.Error())
		}
	}
	for _, f := range r.Job.Failures {
		if len(retrying) > 0 && !retrying[f.ID] {
			failures = append(failures, f)
		}
	}
	r.Job.Failures = failures
	return nil
}

func (r *databaseSyncRecord) retryBatch(ids []string) (int, error) {
	invalid := errors.New("请选择当前失败批次的记录")
	wanted := databaseSyncExclusionSet(ids)
	if len(wanted) != len(ids) || r.Version < 3 {
		return 0, invalid
	}
	index := -1
	for _, f := range r.Job.Failures {
		if !wanted[f.ID] {
			continue
		}
		if index >= 0 && index != f.Batch-1 {
			return 0, invalid
		}
		index = f.Batch - 1
		delete(wanted, f.ID)
	}
	if len(wanted) > 0 || index < 0 || index >= len(r.Job.Batches) || databaseSyncFinished(r.Job.Batches[index].Status) {
		return 0, invalid
	}
	return index, nil
}

// RetryIDs are durable before the first write. While a receipt is outstanding
// recovery must inspect exactly this subset, never the rest of its batch.
func (s *Service) retryDatabaseSync(ctx context.Context, source, target *sql.DB, r *databaseSyncRecord) (DatabaseSyncJob, error) {
	j := &r.Job
	index, err := r.retryBatch(j.RetryIDs)
	if err != nil {
		return r.view(), err
	}
	b := &j.Batches[index]
	intents, err := s.databaseSyncIntents(ctx, r, index)
	if err != nil {
		return r.view(), err
	}
	wanted := databaseSyncExclusionSet(j.RetryIDs)
	excluded := databaseSyncExclusionSet(j.Selection.Excluded)
	var ops []databaseSyncIntent
	for _, op := range intents {
		id := op.id()
		if wanted[id] && !excluded[id] && b.Recovered[id] == "" {
			ops = append(ops, op)
		}
	}
	if len(ops) != len(wanted) {
		return r.view(), errors.New("重试选择已变化")
	}
	status, err := applyDatabaseSyncBatch(ctx, source, target, r, ops, b.Status == "applying" || b.Status == "unknown", func() error {
		b.Status, b.Error = "applying", ""
		return s.saveDatabaseSync(*r)
	})
	b.Status, b.Error = status, ""
	j.Status = "paused"
	if err != nil {
		b.Error, j.Error = err.Error(), err.Error()
		if status == "failed" {
			j.RetryIDs = nil
			j.Status = "failed"
		}
		if status == "conflict" || status == "stale" {
			j.NeedsPreview = true
		}
	} else {
		if b.Recovered == nil {
			b.Recovered = map[string]string{}
		}
		for _, op := range ops {
			b.Recovered[op.id()] = op.Kind
		}
		j.Failures = slices.DeleteFunc(j.Failures, func(f DatabaseSyncFailure) bool { return wanted[f.ID] })
		j.RetryIDs = nil
		if len(b.Recovered) < b.DatabaseSyncCounts.rows() {
			b.Status = "pending"
		} else {
			j.Progress.DoneBatches++
		}
		j.Progress.CompletedRows += len(ops)
	}
	j.Progress.Phase, j.Progress.Concurrency, j.Progress.ETASeconds = j.Status, 0, nil
	if err == nil && r.view().Pending.rows() == 0 {
		return s.reviewDatabaseSync(ctx, r, true)
	}
	return r.view(), s.saveDatabaseSync(*r)
}

// Read the selected keys and the original comparison in the same pair of
// repeatable-read snapshots. Whole-table differences include deliberate skips.
func (s *Service) reviewDatabaseSync(ctx context.Context, r *databaseSyncRecord, finish bool) (DatabaseSyncJob, error) {
	j := &r.Job
	j.Review = nil
	excluded := databaseSyncExclusionSet(j.Selection.Excluded)
	review := DatabaseSyncReview{Skipped: len(excluded), Conflicts: j.Planned.Conflicts}
	if !j.Update {
		review.Skipped += int(j.Summary.Changed)
	}
	if !j.Delete {
		review.Skipped += int(j.Summary.TargetOnly)
	}
	cmp := r.Input.Comparison
	cmp.Source, cmp.Target = j.Source, j.Target
	result := DatabaseDataCompareResult{Source: j.Source, Target: j.Target, Engine: j.Engine, ComparisonMode: "full", Consistency: "independentRepeatableRead"}
	stale := errors.New("连接或库表结构已变化，请重新预览")
	err := s.withDatabaseComparison(ctx, j.Source, j.Target, func(ctx context.Context, source, target *sql.Tx, engine string) error {
		srcSignature, err := s.databaseSyncSignature(j.Source)
		if err != nil {
			return err
		}
		dstSignature, err := s.databaseSyncSignature(j.Target)
		if err != nil {
			return err
		}
		if engine != j.Engine || srcSignature != r.SourceSignature || dstSignature != r.TargetSignature {
			return stale
		}
		from, to := j.Source, j.Target
		if r.ToolScoped {
			if err := pinDatabaseToolRows(ctx, source, target, engine, from, to); err != nil {
				return err
			}
		}
		for _, side := range []struct {
			tx       *sql.Tx
			endpoint DatabaseCompareEndpoint
			identity string
		}{{source, from, r.SourceIdentity}, {target, to, r.TargetIdentity}} {
			id, err := databaseSyncTableIdentity(ctx, side.tx, engine, side.endpoint)
			if errors.Is(err, sql.ErrNoRows) || err == nil && id != side.identity {
				return stale
			}
			if err != nil {
				return err
			}
		}
		a, err := readComparisonLayout(ctx, source, engine, &from)
		if err != nil {
			return err
		}
		b, err := readComparisonLayout(ctx, target, engine, &to)
		if err != nil {
			return err
		}
		if a.bestEffort || b.bestEffort || databaseSyncLayoutSignature(a, b) != r.LayoutSignature {
			return stale
		}
		src := newDatabaseSyncDialect(engine, from, reverseDatabaseMappings(cmp.KeyColumns), reverseDatabaseMappings(cmp.ColumnMappings), a.structure)
		dst := newDatabaseSyncDialect(engine, to, cmp.KeyColumns, cmp.ColumnMappings, b.structure)
		for i := range j.Batches {
			intents, err := s.databaseSyncIntents(ctx, r, i)
			if err != nil {
				return err
			}
			ops := databaseSyncSelected(intents, excluded)
			left, err := src.readSyncRows(ctx, source, ops, false)
			if err != nil {
				return err
			}
			right, err := dst.readSyncRows(ctx, target, ops, false)
			if err != nil {
				return err
			}
			for k, op := range ops {
				if left[k] != nil {
					review.SourceRows++
				}
				if right[k] != nil {
					review.TargetRows++
				}
				actual := databaseSyncReadDigest(right[k])
				switch {
				case !slices.Equal(databaseSyncReadDigest(left[k]), op.Source):
					review.Conflicts++
				case slices.Equal(actual, op.Source):
					review.Matched++
				case slices.Equal(actual, op.Target) || (!r.ToolScoped && right[k] == nil):
					review.Unfinished++
				default:
					review.Conflicts++
				}
			}
		}
		if err := compareDatabaseData(ctx, source, target, cmp, &result, nil); err != nil {
			return err
		}
		if result.ComparisonMode != "full" {
			return errDatabaseSyncVerificationOrder
		}
		return nil
	})
	if err != nil {
		if !finish && !errors.Is(err, stale) {
			return r.view(), err
		}
		j.Status, j.Error, j.NeedsPreview = "paused", err.Error(), errors.Is(err, stale) || errors.Is(err, errDatabaseSyncVerificationOrder)
	} else {
		j.Review, j.Remaining = &review, &result.Summary
		if finish {
			j.Status = "complete"
			if r.ToolScoped && (review.Conflicts != 0 || review.Unfinished != 0 || review.Matched != j.Planned.rows()) {
				j.Status, j.Error = "conflict", "同步后复核与审批行不一致，请核对批次记录并重新比较"
			}
		}
	}
	if j.Progress != nil {
		j.Progress.Phase, j.Progress.Concurrency, j.Progress.ETASeconds = j.Status, 0, nil
	}
	return r.view(), s.saveDatabaseSync(*r)
}
