package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func (record *databaseCrossRecord) run(_ context.Context, service *Service, pools databaseCrossPools) error {
	ctx, result := pools.ctx, &record.Result
	source, err := pools.source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer source.Rollback()
	if err := databaseSyncSetUTC(ctx, source, result.SourceEngine); err != nil {
		return err
	}
	sourceLayout, err := readComparisonLayout(ctx, source, result.SourceEngine, &result.Source)
	if err != nil {
		return err
	}
	sourceIdentity, err := databaseSyncTableIdentity(ctx, source, result.SourceEngine, result.Source)
	if err != nil {
		return err
	}
	if sourceLayout.bestEffort || sourceIdentity != record.SourceIdentity ||
		databaseSyncLayoutSignature(sourceLayout, databaseCompareLayout{}) != record.SourceLayout {
		return errors.New("源表已变化，请重新预览")
	}
	sourceColumns := comparisonColumnMap(sourceLayout.structure.Columns)
	types := make([]crossType, len(result.Columns))
	for i, column := range result.Columns {
		types[i], err = databaseCrossType(result.SourceEngine, sourceColumns[column.Source], sourceLayout.metadata[column.Source])
		if err != nil {
			return err
		}
	}

	isNew := record.TargetIdentity == ""
	target, err := pools.target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer func() { _ = target.Rollback() }()
	if err := databaseSyncSetUTC(ctx, target, result.TargetEngine); err != nil {
		return err
	}
	if err := record.checkTarget(ctx, target, isNew); err != nil {
		return err
	}
	if record.Input.StructureOnly {
		if err := record.createTarget(ctx, service, target); err != nil {
			return err
		}
		return record.commitTarget(service, target)
	}

	stage := result.Target
	stage.Table = "tf_cross_" + strings.ReplaceAll(result.ID, "-", "")
	if result.TargetEngine == DatabasePostgres {
		stage.Schema = "pg_temp"
	} else {
		stage.Schema = result.Target.Schema
	}
	stageName := databaseSyncQualified(result.TargetEngine, stage)
	stageDDL := databaseCrossCreateDDL(result.TargetEngine, stageName, result.Columns, result.Keys)
	stageDDL = strings.Replace(stageDDL, "CREATE TABLE ", "CREATE TEMPORARY TABLE ", 1)
	if _, err := target.ExecContext(ctx, stageDDL); err != nil {
		return fmt.Errorf("创建暂存表失败: %w", err)
	}
	if err := record.stageData(ctx, source, target, stage, types); err != nil {
		return err
	}

	if isNew {
		if err := record.createTarget(ctx, service, target); err != nil {
			return err
		}
		if result.TargetEngine == DatabaseMySQL {
			// CREATE TABLE implicitly commits InnoDB. The temporary table survives in this same session.
			if err := target.Commit(); err != nil {
				return err
			}
			target, err = pools.target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
			if err != nil {
				return err
			}
			record.Result.Status = "ready"
			if err := record.lockEmptyTarget(ctx, target); err != nil {
				return err
			}
		}
	}
	targetRelation := databaseSyncQualified(result.TargetEngine, result.Target)
	columns := make([]string, len(result.Columns))
	for i, column := range result.Columns {
		columns[i] = quoteDatabaseIdentifier(result.TargetEngine, column.Target)
	}
	list := strings.Join(columns, ", ")
	write, err := target.ExecContext(ctx, "INSERT INTO "+targetRelation+" ("+list+") SELECT "+list+" FROM "+stageName)
	if err := databaseSyncAffected(write, err, int64(result.Rows)); err != nil {
		return fmt.Errorf("发布到目标表失败: %w", err)
	}
	digest, rows, err := scanDatabaseCross(ctx, target, result, result.TargetEngine, true, types, nil)
	if err != nil {
		return err
	}
	if digest != record.DataDigest || rows != result.Rows {
		return errors.New("目标回读的行数或摘要与源表不一致")
	}
	if err := record.syncIdentity(ctx, target, isNew); err != nil {
		return err
	}
	return record.commitTarget(service, target)
}

func (record *databaseCrossRecord) checkTarget(ctx context.Context, target *sql.Tx, isNew bool) error {
	result := &record.Result
	exists, err := databaseCrossTableExists(ctx, target, result.TargetEngine, result.Target)
	if err != nil {
		return err
	}
	if isNew == exists {
		return errors.New("目标表自预览后已创建、删除或替换")
	}
	if isNew {
		return nil
	}
	if err := record.lockEmptyTarget(ctx, target); err != nil {
		return err
	}
	layout, err := readComparisonLayout(ctx, target, result.TargetEngine, &result.Target)
	if err != nil {
		return err
	}
	identity, err := databaseSyncTableIdentity(ctx, target, result.TargetEngine, result.Target)
	if err != nil {
		return err
	}
	if layout.bestEffort || identity != record.TargetIdentity ||
		databaseSyncLayoutSignature(layout, databaseCompareLayout{}) != record.TargetLayout {
		return errors.New("目标表已变化，请重新预览")
	}
	return nil
}

func (record *databaseCrossRecord) lockEmptyTarget(ctx context.Context, target *sql.Tx) error {
	result := &record.Result
	relation := databaseSyncQualified(result.TargetEngine, result.Target)
	if result.TargetEngine == DatabasePostgres {
		if _, err := target.ExecContext(ctx, "LOCK TABLE "+relation+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	dialect := databaseSyncDialect{engine: result.TargetEngine, relation: relation}
	empty, err := dialect.empty(ctx, target, true)
	if err != nil {
		return err
	}
	if !empty {
		return errors.New("目标表已有数据，请重新预览")
	}
	return nil
}

func (record *databaseCrossRecord) stageData(ctx context.Context, source, target *sql.Tx, stage DatabaseCompareEndpoint, types []crossType) error {
	result := &record.Result
	dialect := databaseSyncDialect{
		engine: result.TargetEngine, relation: databaseSyncQualified(result.TargetEngine, stage),
		types: make(map[string]string, len(result.Columns)),
	}
	for _, column := range result.Columns {
		dialect.columns = append(dialect.columns, column.Target)
		dialect.types[column.Target] = strings.ToLower(column.TargetType)
	}
	if result.TargetEngine == DatabasePostgres {
		for name, columnType := range dialect.types {
			dialect.types[name], _, _ = strings.Cut(columnType, " collate ")
		}
	}
	var args []any
	batch, total := 0, 0
	flush := func() error {
		if batch == 0 {
			return nil
		}
		writes, err := target.ExecContext(ctx, dialect.insert(batch), args...)
		if err := databaseSyncAffected(writes, err, int64(batch)); err != nil {
			return fmt.Errorf("目标暂存写入失败，检查主键冲突或目标字段约束: %w", err)
		}
		args, batch, total = nil, 0, 0
		return nil
	}
	digest, rows, err := scanDatabaseCross(ctx, source, result, result.SourceEngine, false, types, func(values []any) error {
		size := 0
		for _, value := range values {
			switch typed := value.(type) {
			case string:
				size += len(typed)
			case []byte:
				size += len(typed)
			}
		}
		if batch > 0 && (batch == 100 || len(args)+len(values) > 30000 || total+size > 4<<20) {
			if err := flush(); err != nil {
				return err
			}
		}
		args = append(args, values...)
		batch++
		total += size
		return nil
	})
	if err != nil {
		return err
	}
	if digest != record.DataDigest || rows != result.Rows {
		return errors.New("源数据自预览后已变化，请重新预览")
	}
	if err := flush(); err != nil {
		return err
	}
	stageResult := *result
	stageResult.Target = stage
	digest, rows, err = scanDatabaseCross(ctx, target, &stageResult, result.TargetEngine, true, types, nil)
	if err != nil {
		return err
	}
	if digest != record.DataDigest || rows != result.Rows {
		return errors.New("暂存表读取的行数或摘要与预览不一致")
	}
	return nil
}

func (record *databaseCrossRecord) createTarget(ctx context.Context, service *Service, target *sql.Tx) error {
	if record.Result.TargetEngine == DatabaseMySQL {
		if err := record.markUnknown(service); err != nil {
			return err
		}
	}
	if _, err := target.ExecContext(ctx, record.Result.DDL); err != nil {
		return fmt.Errorf("目标建表失败: %w", err)
	}
	return nil
}

func (record *databaseCrossRecord) commitTarget(service *Service, target *sql.Tx) error {
	if err := record.markUnknown(service); err != nil {
		return err
	}
	if err := target.Commit(); err != nil {
		return fmt.Errorf("提交回执状态未知，请检查目标表: %w", err)
	}
	record.Result.Status = "applied"
	return nil
}

func (record *databaseCrossRecord) markUnknown(service *Service) error {
	record.Result.Status = "unknown"
	record.Result.Error = "写入提交状态待确认，请核对目标表"
	return service.saveDatabaseCross(*record)
}

func (record *databaseCrossRecord) syncIdentity(ctx context.Context, target *sql.Tx, isNew bool) error {
	result := &record.Result
	if result.TargetEngine != DatabasePostgres || result.Rows == 0 {
		return nil
	}
	relation := databaseSyncQualified(result.TargetEngine, result.Target)
	for _, column := range result.Columns {
		if !column.Identity {
			continue
		}
		query := "SELECT pg_catalog.setval(seq, GREATEST(COALESCE((SELECT MAX(" +
			quoteDatabaseIdentifier(result.TargetEngine, column.Target) + ") FROM " + relation + "), 1), " +
			"COALESCE((SELECT last_value FROM pg_catalog.pg_sequences WHERE pg_catalog.to_regclass(pg_catalog.format('%I.%I', schemaname, sequencename)) = seq), 1), 1), true) " +
			"FROM (SELECT pg_catalog.pg_get_serial_sequence($1,$2)::regclass AS seq) AS identity_sequence WHERE seq IS NOT NULL"
		if _, err := target.ExecContext(ctx, query, relation, column.Target); err != nil {
			return err
		}
	}
	return nil
}
