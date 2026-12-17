package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type databaseCrossPools struct {
	ctx            context.Context
	source, target *sql.Conn
	close          func()
}

func (p databaseCrossPools) Close() { p.close() }

func (s *Service) databaseCrossOpen(ctx context.Context, record *databaseCrossRecord, preview bool) (databaseCrossPools, error) {
	result := &record.Result
	from, fromLifetime, fromEngine, err := s.DatabaseSession(result.Source.WorkspaceID, result.Source.ConnectionID, result.Source.Database)
	if err != nil {
		return databaseCrossPools{}, err
	}
	to, toLifetime, toEngine, err := s.databaseTargetSession(result.Target.WorkspaceID, result.Target.ConnectionID, result.Target.Database, !preview)
	if err != nil {
		return databaseCrossPools{}, err
	}
	if fromEngine == toEngine || !slices.Contains([]string{DatabaseMySQL, DatabasePostgres}, fromEngine) ||
		!slices.Contains([]string{DatabaseMySQL, DatabasePostgres}, toEngine) {
		return databaseCrossPools{}, errors.New("请选择 MySQL 和 PostgreSQL 之间的迁移方向")
	}
	sourceSignature, err := s.databaseSyncSignature(result.Source)
	if err != nil {
		return databaseCrossPools{}, err
	}
	targetSignature, err := s.databaseSyncSignature(result.Target)
	if err != nil {
		return databaseCrossPools{}, err
	}
	if preview {
		record.SourceSignature, record.TargetSignature = sourceSignature, targetSignature
		result.SourceEngine, result.TargetEngine = fromEngine, toEngine
	} else if record.SourceSignature != sourceSignature || record.TargetSignature != targetSignature ||
		result.SourceEngine != fromEngine || result.TargetEngine != toEngine {
		return databaseCrossPools{}, errors.New("连接自预览后已变化")
	}
	ctx, stopSource := withDatabaseLifetime(ctx, fromLifetime)
	ctx, stopTarget := withDatabaseLifetime(ctx, toLifetime)
	var source, target *sql.Conn
	close := func() {
		stopTarget()
		stopSource()
		for _, conn := range []*sql.Conn{source, target} {
			if conn == nil {
				continue
			}
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
		}
	}
	source, err = from.Conn(ctx)
	if err != nil {
		close()
		return databaseCrossPools{}, err
	}
	target, err = to.Conn(ctx)
	if err != nil {
		close()
		return databaseCrossPools{}, err
	}
	mysql := target
	if fromEngine == DatabaseMySQL {
		mysql = source
	}
	if _, err := mysql.ExecContext(ctx, "SET SESSION time_zone = '+00:00'"); err != nil {
		close()
		return databaseCrossPools{}, err
	}
	if _, err := mysql.ExecContext(ctx, "SET SESSION sql_mode = CONCAT_WS(',',NULLIF(@@SESSION.sql_mode,''),'STRICT_ALL_TABLES','NO_AUTO_VALUE_ON_ZERO')"); err != nil {
		close()
		return databaseCrossPools{}, err
	}
	return databaseCrossPools{ctx: ctx, source: source, target: target, close: close}, nil
}

func (record *databaseCrossRecord) preview(_ context.Context, p databaseCrossPools) error {
	ctx := p.ctx
	result := &record.Result
	source, err := p.source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer source.Rollback()
	target, err := p.target.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer target.Rollback()
	if err := databaseSyncSetUTC(ctx, source, result.SourceEngine); err != nil {
		return err
	}
	if err := databaseSyncSetUTC(ctx, target, result.TargetEngine); err != nil {
		return err
	}
	layout, err := readComparisonLayout(ctx, source, result.SourceEngine, &result.Source)
	if err != nil {
		return err
	}
	if layout.bestEffort {
		return errors.New("请选择支持事务的一致性源表")
	}
	record.SourceIdentity, err = databaseSyncTableIdentity(ctx, source, result.SourceEngine, result.Source)
	if err != nil {
		return err
	}
	record.SourceLayout = databaseSyncLayoutSignature(layout, databaseCompareLayout{})
	types, err := databaseCrossPreviewColumns(ctx, source, record, layout)
	if err != nil {
		return err
	}
	if err := databaseCrossResolveTarget(ctx, target, result); err != nil {
		return err
	}
	result.DDL = databaseCrossCreateDDL(result.TargetEngine, databaseSyncQualified(result.TargetEngine, result.Target), result.Columns, result.Keys)
	if result.Status == "blocked" {
		return nil
	}

	exists, err := databaseCrossTableExists(ctx, target, result.TargetEngine, result.Target)
	if err != nil {
		return err
	}
	if exists {
		if record.Input.StructureOnly {
			return errors.New("结构迁移需要尚未创建的目标表")
		}
		targetLayout, err := readComparisonLayout(ctx, target, result.TargetEngine, &result.Target)
		if err != nil {
			return err
		}
		if err := databaseCrossCheckTarget(result, targetLayout); err != nil {
			return err
		}
		record.TargetLayout = databaseSyncLayoutSignature(targetLayout, databaseCompareLayout{})
		record.TargetIdentity, err = databaseSyncTableIdentity(ctx, target, result.TargetEngine, result.Target)
		if err != nil {
			return err
		}
		empty, err := databaseCrossTargetDialect(result, targetLayout).empty(ctx, target, false)
		if err != nil {
			return err
		}
		if !empty {
			return errors.New("请选择空目标表")
		}
	} else if !record.Input.CreateTarget {
		return errors.New("目标表不存在，请选择创建目标表")
	}
	if record.Input.StructureOnly {
		return nil
	}
	digest, rows, err := scanDatabaseCross(ctx, source, result, result.SourceEngine, false, types, nil)
	if err != nil {
		var converted *databaseCrossConversionError
		if errors.As(err, &converted) {
			result.issue("unsupported", converted.column, converted.Error())
			return nil
		}
		return err
	}
	record.DataDigest, result.Rows = digest, rows
	return nil
}

func databaseCrossResolveTarget(ctx context.Context, tx *sql.Tx, result *DatabaseCrossResult) error {
	target := &result.Target
	schema, err := databaseTableSchema(ctx, tx, result.TargetEngine, DatabaseTableInput{Database: target.Database, Schema: target.Schema})
	if err != nil {
		return err
	}
	if err := validateDatabaseCrossName(result.TargetEngine, schema); err != nil {
		return err
	}
	if err := validateDatabaseCrossName(result.TargetEngine, target.Table); err != nil {
		return err
	}
	target.Schema = schema
	if target.Database == "" {
		projection := "pg_catalog.current_database()"
		if result.TargetEngine == DatabaseMySQL {
			projection = "DATABASE()"
		}
		if err := tx.QueryRowContext(ctx, "SELECT "+projection).Scan(&target.Database); err != nil {
			return err
		}
	}
	return nil
}

func databaseCrossTableExists(ctx context.Context, tx *sql.Tx, engine string, endpoint DatabaseCompareEndpoint) (bool, error) {
	query := "SELECT EXISTS (SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2)"
	if engine == DatabaseMySQL {
		query = "SELECT EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=?)"
	}
	var found bool
	err := tx.QueryRowContext(ctx, query, endpoint.Schema, endpoint.Table).Scan(&found)
	return found, err
}

func databaseCrossCheckTarget(result *DatabaseCrossResult, layout databaseCompareLayout) error {
	if layout.bestEffort {
		return errors.New("目标表需要支持事务")
	}
	columns := comparisonColumnMap(layout.structure.Columns)
	if len(columns) != len(result.Columns) {
		return errors.New("目标表字段数量与迁移计划不同")
	}
	for _, column := range result.Columns {
		actual, exists := columns[column.Target]
		if !exists || databaseCrossDDLType(actual.Type) != databaseCrossDDLType(column.TargetType) || (!actual.Nullable && column.Nullable) {
			return fmt.Errorf("目标列 %q 需要兼容的 %s 定义", column.Target, column.TargetType)
		}
	}
	if len(result.Keys) > 0 && !slices.Equal(result.Keys, databasePageKey(layout.structure)) {
		return errors.New("目标主键与迁移计划不同")
	}
	return nil
}

func databaseCrossDDLType(name string) string {
	value, _, _ := strings.Cut(strings.ToLower(name), " collate ")
	value = strings.ReplaceAll(value, "character varying", "varchar")
	value = strings.ReplaceAll(value, "character(", "char(")
	value = strings.ReplaceAll(value, "timestamp without time zone", "timestamp(6) without time zone")
	value = strings.ReplaceAll(value, "timestamp with time zone", "timestamp(6) with time zone")
	value = strings.ReplaceAll(value, "tinyint(1)", "boolean")
	return strings.ReplaceAll(value, " ", "")
}

func databaseCrossTargetDialect(result *DatabaseCrossResult, layout databaseCompareLayout) databaseSyncDialect {
	mappings := make([]DatabaseCompareMapping, len(result.Columns))
	for i, column := range result.Columns {
		mappings[i] = DatabaseCompareMapping{Source: column.Source, Target: column.Target}
	}
	return newDatabaseSyncDialect(result.TargetEngine, result.Target, nil, mappings, layout.structure)
}

type databaseCrossConversionError struct {
	column string
	row    int
	cause  error
}

func (err *databaseCrossConversionError) Error() string {
	return fmt.Sprintf("第 %d 行，列 %s：%v", err.row, err.column, err.cause)
}

func scanDatabaseCross(ctx context.Context, tx *sql.Tx, result *DatabaseCrossResult, engine string, target bool, types []crossType, consume func([]any) error) ([32]byte, int, error) {
	endpoint := result.Source
	if target {
		endpoint = result.Target
	}
	columns := make([]string, len(types))
	for i, column := range result.Columns {
		name := column.Source
		if target {
			name = column.Target
		}
		columns[i] = quoteDatabaseIdentifier(engine, name)
		if !target && types[i].conversion == "arrayJSON" {
			columns[i] = "pg_catalog.array_to_json(" + columns[i] + ")"
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := tx.QueryContext(ctx, "SELECT "+strings.Join(columns, ", ")+" FROM "+databaseSyncQualified(engine, endpoint))
	if err != nil {
		return [32]byte{}, 0, err
	}
	defer stream.Close()
	var digest [32]byte
	keyColumns := make([]int, 0, len(result.Keys))
	for i, column := range result.Columns {
		if slices.Contains(result.Keys, column.Target) {
			keyColumns = append(keyColumns, i)
		}
	}
	count := 0
	for stream.Next() {
		raw := make([]sql.RawBytes, len(columns))
		slots := make([]any, len(columns))
		for i := range raw {
			slots[i] = &raw[i]
		}
		if err := stream.Scan(slots...); err != nil {
			cancel()
			return digest, count, err
		}
		values := make([]any, len(columns))
		rowDigest := sha256.New()
		size := 0
		for i, value := range raw {
			size += len(value)
			if size > 16<<20 {
				cancel()
				return digest, count, errors.New("单行迁移数据超过 16 MiB")
			}
			value = append(sql.RawBytes(nil), value...)
			if raw[i] != nil && value == nil {
				value = sql.RawBytes{}
			}
			bound, canonical, err := convertDatabaseCrossValue(value, types[i], result.TargetEngine, target)
			if err != nil {
				cancel()
				return digest, count, &databaseCrossConversionError{column: result.Columns[i].Source, row: count + 1, cause: err}
			}
			if canonical == nil && slices.Contains(keyColumns, i) {
				cancel()
				return digest, count, &databaseCrossConversionError{column: result.Columns[i].Source, row: count + 1, cause: errors.New("主键包含 NULL")}
			}
			values[i] = bound
			writeDatabaseSyncDigest(rowDigest, canonical)
		}
		addDatabaseCrossDigest(&digest, [32]byte(rowDigest.Sum(nil)))
		count++
		if consume != nil {
			if err := consume(values); err != nil {
				cancel()
				return digest, count, err
			}
		}
	}
	return digest, count, stream.Err()
}

func addDatabaseCrossDigest(sum *[32]byte, part [32]byte) {
	var carry uint16
	for i := len(sum) - 1; i >= 0; i-- {
		carry += uint16(sum[i]) + uint16(part[i])
		sum[i] = byte(carry)
		carry >>= 8
	}
}
