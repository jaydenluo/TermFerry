package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"strings"
)

var errDatabaseSyncConflict = errors.New("源表或目标表自预览后已变化，请重新预览")

func (dialect databaseSyncDialect) readAll(ctx context.Context, tx *sql.Tx, consume func([][]byte) error) (int, [32]byte, error) {
	columns := dialect.quoted(dialect.columns)
	order := make([]string, len(columns))
	for i, column := range columns {
		if dialect.engine == DatabaseMySQL {
			order[i] = "SHA2(CAST(" + column + " AS BINARY),256)"
		} else {
			order[i] = "pg_catalog.sha256(pg_catalog.convert_to(CAST(" + column + " AS TEXT),'UTF8')) NULLS FIRST"
		}
	}
	query := "SELECT " + strings.Join(columns, ", ") + " FROM " + dialect.relation + " ORDER BY " + strings.Join(order, ", ")
	queryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	rows, err := tx.QueryContext(queryCtx, query)
	if err != nil {
		return 0, [32]byte{}, err
	}
	defer rows.Close()
	digest := sha256.New()
	count := 0
	for rows.Next() {
		values := make([][]byte, len(columns))
		slots := make([]any, len(columns))
		for i := range values {
			slots[i] = &values[i]
		}
		if err := rows.Scan(slots...); err != nil {
			cancel()
			return 0, [32]byte{}, err
		}
		for _, value := range values {
			writeDatabaseSyncDigest(digest, value)
		}
		count++
		if consume != nil {
			if err := consume(values); err != nil {
				cancel()
				return 0, [32]byte{}, err
			}
		}
	}
	return count, [32]byte(digest.Sum(nil)), rows.Err()
}

func writeDatabaseSyncDigest(digest hash.Hash, value []byte) {
	var size [8]byte
	if value != nil {
		binary.BigEndian.PutUint64(size[:], uint64(len(value))+1)
	}
	_, _ = digest.Write(size[:])
	_, _ = digest.Write(value)
}

func (dialect databaseSyncDialect) empty(ctx context.Context, tx *sql.Tx, lock bool) (bool, error) {
	query := "SELECT 1 FROM " + dialect.relation + " LIMIT 1"
	if lock && dialect.engine == DatabaseMySQL {
		query += " FOR UPDATE"
	}
	var dummy int
	err := tx.QueryRowContext(ctx, query).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return false, err
}

func (s *Service) runDatabaseSyncFull(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord) error {
	batch := &record.Job.Batches[0]
	checkCommit := batch.Status == "applying" || batch.Status == "unknown"
	markApplying := func() error {
		batch.Status = "applying"
		batch.Error = ""
		return s.saveDatabaseSync(*record)
	}
	status, err := applyDatabaseSyncFull(ctx, source, target, record, checkCommit, markApplying)
	setDatabaseSpecialSyncStatus(&record.Job, batch, status, err)
	if record.Job.Status == "running" {
		record.Job.Status = "complete"
		record.Job.Remaining = &DatabaseDataDiffSummary{Equal: int64(record.Job.Planned.Inserts)}
	}
	return nil
}

func applyDatabaseSyncFull(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord, checkCommit bool, markApplying func() error) (string, error) {
	pending := "pending"
	if checkCommit {
		pending = "unknown"
	}
	sourceTx, err := source.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return pending, err
	}
	defer sourceTx.Rollback()
	connection, err := target.Conn(ctx)
	if err != nil {
		return pending, err
	}
	defer func() {
		// Release the connection-local staging table and session resources.
		_ = connection.Raw(func(any) error { return driver.ErrBadConn })
		_ = connection.Close()
	}()
	engine := record.Job.Engine
	targetTx, err := connection.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return pending, err
	}
	defer targetTx.Rollback()
	if err := databaseSyncSetUTC(ctx, sourceTx, engine); err != nil {
		return pending, err
	}
	if err := databaseSyncSetUTC(ctx, targetTx, engine); err != nil {
		return pending, err
	}
	from, to := record.Job.Source, record.Job.Target
	if engine == DatabasePostgres {
		if _, err := targetTx.ExecContext(ctx, "LOCK TABLE "+databaseSyncQualified(engine, to)+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return pending, err
		}
	}
	fromLayout, toLayout, err := databaseSyncReadLayouts(ctx, sourceTx, targetTx, engine, &from, &to)
	if err != nil {
		return pending, err
	}
	if databaseSyncLayoutSignature(fromLayout, toLayout) != record.LayoutSignature {
		return "conflict", errDatabaseSyncConflict
	}
	if err := databaseSyncCheckIdentities(ctx, sourceTx, targetTx, record, from, to); err != nil {
		if errors.Is(err, errDatabaseSyncConflict) {
			return "conflict", err
		}
		return pending, err
	}
	mappings := record.Input.Comparison.ColumnMappings
	fromDialect := newDatabaseSyncDialect(engine, from, nil, reverseDatabaseMappings(mappings), fromLayout.structure)
	toDialect := newDatabaseSyncDialect(engine, to, nil, mappings, toLayout.structure)
	empty, err := toDialect.empty(ctx, targetTx, true)
	if err != nil {
		return pending, err
	}
	if !empty {
		if !checkCommit {
			return "conflict", errors.New("目标表自预览后已有数据")
		}
		if err := verifyDatabaseSyncFull(ctx, targetTx, toDialect, record); err != nil {
			return "unknown", fmt.Errorf("目标内容无法确认先前的提交: %w", err)
		}
		return "verified", nil
	}

	if err := stageDatabaseSyncFull(ctx, sourceTx, targetTx, fromDialect, toDialect, record); err != nil {
		if errors.Is(err, errDatabaseSyncConflict) {
			return "conflict", err
		}
		if ctx.Err() != nil {
			return pending, ctx.Err()
		}
		return "failed", err
	}
	if err := markApplying(); err != nil {
		return pending, err
	}
	if err := targetTx.Commit(); err != nil {
		return "unknown", fmt.Errorf("提交状态未知: %w", err)
	}
	return "committed", nil
}

func stageDatabaseSyncFull(ctx context.Context, sourceTx, targetTx *sql.Tx, source, target databaseSyncDialect, record *databaseSyncRecord) error {
	stage := target
	stage.relation = quoteDatabaseIdentifier(stage.engine, "tf_sync_"+strings.ReplaceAll(record.Job.ID, "-", ""))
	statement := "CREATE TEMP TABLE " + stage.relation + " (LIKE " + target.relation + " INCLUDING DEFAULTS) ON COMMIT DROP"
	if stage.engine == DatabaseMySQL {
		statement = "CREATE TEMPORARY TABLE " + stage.relation + " LIKE " + target.relation
	}
	if _, err := targetTx.ExecContext(ctx, statement); err != nil {
		return err
	}
	var args []any
	rows, bytes := 0, 0
	flush := func() error {
		if rows == 0 {
			return nil
		}
		result, err := targetTx.ExecContext(ctx, stage.insert(rows), args...)
		if err := databaseSyncAffected(result, err, int64(rows)); err != nil {
			return err
		}
		args, rows, bytes = nil, 0, 0
		return nil
	}
	count, digest, err := source.readAll(ctx, sourceTx, func(values [][]byte) error {
		size := 0
		for _, value := range values {
			size += len(value)
		}
		if size > 16<<20 {
			return errors.New("单行超过 16 MiB 的迁移限制")
		}
		if rows > 0 && (rows >= databaseSyncBatchSize || len(args)+len(values) > 30000 || bytes+size > 4<<20) {
			if err := flush(); err != nil {
				return err
			}
		}
		args = append(args, stage.arguments(values, stage.columns)...)
		bytes += size
		rows++
		return nil
	})
	if err != nil {
		return err
	}
	if count != record.Job.Planned.Inserts || digest != record.FullDigest {
		return errDatabaseSyncConflict
	}
	if err := flush(); err != nil {
		return err
	}
	if err := verifyDatabaseSyncFull(ctx, targetTx, stage, record); err != nil {
		return fmt.Errorf("暂存表校验失败: %w", err)
	}
	columns := strings.Join(target.quoted(target.columns), ", ")
	publish := "INSERT INTO " + target.relation + " (" + columns + ") SELECT " + columns + " FROM " + stage.relation
	result, err := targetTx.ExecContext(ctx, publish)
	if err := databaseSyncAffected(result, err, int64(count)); err != nil {
		return err
	}
	return verifyDatabaseSyncFull(ctx, targetTx, target, record)
}

func verifyDatabaseSyncFull(ctx context.Context, tx *sql.Tx, dialect databaseSyncDialect, record *databaseSyncRecord) error {
	count, digest, err := dialect.readAll(ctx, tx, nil)
	if err != nil {
		return err
	}
	if count != record.Job.Planned.Inserts || digest != record.FullDigest {
		return errors.New("实际行数或数据摘要与预览不一致")
	}
	return nil
}

func databaseSyncCheckIdentities(ctx context.Context, source, target *sql.Tx, record *databaseSyncRecord, from, to DatabaseCompareEndpoint) error {
	sourceIdentity, err := databaseSyncTableIdentity(ctx, source, record.Job.Engine, from)
	if err != nil {
		return err
	}
	targetIdentity, err := databaseSyncTableIdentity(ctx, target, record.Job.Engine, to)
	if err != nil {
		return err
	}
	if sourceIdentity != record.SourceIdentity || targetIdentity != record.TargetIdentity {
		return errDatabaseSyncConflict
	}
	return nil
}

func setDatabaseSpecialSyncStatus(job *DatabaseSyncJob, batch *DatabaseSyncBatch, status string, err error) {
	batch.Status = status
	batch.Error = ""
	if err != nil {
		batch.Error = err.Error()
	}
	switch status {
	case "committed", "verified":
		return
	case "conflict", "failed":
		job.Status = status
	default:
		job.Status = "paused"
	}
	job.Error = batch.Error
}
