package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (record *databaseSyncRecord) previewWholeTable(ctx context.Context, source, target *sql.Tx, result *DatabaseDataCompareResult) error {
	from, to, err := databaseSyncReadLayouts(ctx, source, target, result.Engine, &result.Source, &result.Target)
	if err != nil {
		return err
	}
	record.LayoutSignature = databaseSyncLayoutSignature(from, to)
	record.SourceIdentity, err = databaseSyncTableIdentity(ctx, source, result.Engine, result.Source)
	if err != nil {
		return err
	}
	record.TargetIdentity, err = databaseSyncTableIdentity(ctx, target, result.Engine, result.Target)
	if err != nil {
		return err
	}
	if record.SourceIdentity == record.TargetIdentity {
		return errors.New("两个连接指向同一个数据库表")
	}

	if record.Job.Mode == "schema" {
		changes := databaseSyncColumnChanges(result.Engine, result.Target, from, to)
		for _, change := range changes {
			record.SchemaColumns = append(record.SchemaColumns, change.Name)
			record.Job.DDL = append(record.Job.DDL, change.SQL)
			record.Job.Batches = append(record.Job.Batches, DatabaseSyncBatch{
				Number: len(record.Job.Batches) + 1, Status: "pending", DatabaseSyncCounts: DatabaseSyncCounts{DDL: 1},
			})
		}
		record.Job.Planned.DDL = len(changes)
		record.Job.Warnings = append(record.Job.Warnings, "本次结构同步添加可为空的兼容缺失列，其他结构差异可在结构比较中查看")
		return nil
	}

	if record.Input.Comparison.Filter != nil {
		return errors.New("全量迁移需要整张源表")
	}
	if err := databaseSyncFullMappings(record.Input.Comparison, from, to, result); err != nil {
		return err
	}
	sourceDialect := newDatabaseSyncDialect(result.Engine, result.Source, nil, reverseDatabaseMappings(result.ColumnMappings), from.structure)
	targetDialect := newDatabaseSyncDialect(result.Engine, result.Target, nil, result.ColumnMappings, to.structure)
	empty, err := targetDialect.empty(ctx, target, false)
	if err != nil {
		return err
	}
	if !empty {
		return errors.New("全量暂存迁移需要空目标表")
	}
	count, digest, err := sourceDialect.readAll(ctx, source, nil)
	if err != nil {
		return err
	}
	record.FullDigest = digest
	record.Job.Planned.Inserts = count
	result.Summary.SourceOnly = int64(count)
	record.Job.Statements = append(record.Job.Statements, targetDialect.insert(1))
	record.Job.Batches = append(record.Job.Batches, DatabaseSyncBatch{
		Number: 1, Status: "pending", DatabaseSyncCounts: DatabaseSyncCounts{Inserts: count},
	})
	record.Job.Warnings = append(record.Job.Warnings, "在目标数据库创建会话级暂存表，校验通过后一次发布到空目标表")
	return nil
}

func databaseSyncFullMappings(input DatabaseDataCompareInput, from, to databaseCompareLayout, result *DatabaseDataCompareResult) error {
	fromColumns, toColumns := comparisonColumnMap(from.structure.Columns), comparisonColumnMap(to.structure.Columns)
	mappings := input.ColumnMappings
	if len(mappings) == 0 {
		for _, column := range from.structure.Columns {
			if _, exists := toColumns[column.Name]; exists {
				mappings = append(mappings, DatabaseCompareMapping{Source: column.Name, Target: column.Name})
			}
		}
	}
	if err := checkDatabaseCompareMappings(mappings, fromColumns, toColumns, true); err != nil {
		return err
	}
	if len(mappings) == 0 || len(input.IgnoreColumns) != 0 {
		return errors.New("请选择完整的目标列映射")
	}
	for _, mapping := range mappings {
		left, right := from.metadata[mapping.Source], to.metadata[mapping.Target]
		if left.collation != right.collation || left.charset != right.charset {
			return fmt.Errorf("迁移列 %q 与 %q 的字符集或排序规则不同", mapping.Source, mapping.Target)
		}
	}
	if len(mappings) != len(toColumns) {
		return errors.New("全量迁移需要映射目标表的所有列")
	}
	result.ColumnMappings = mappings
	return nil
}

func databaseSyncReadLayouts(ctx context.Context, source, target *sql.Tx, engine string, from, to *DatabaseCompareEndpoint) (databaseCompareLayout, databaseCompareLayout, error) {
	fromLayout, err := readComparisonLayout(ctx, source, engine, from)
	if err != nil {
		return fromLayout, databaseCompareLayout{}, err
	}
	toLayout, err := readComparisonLayout(ctx, target, engine, to)
	if err != nil {
		return fromLayout, toLayout, err
	}
	if fromLayout.bestEffort || toLayout.bestEffort {
		return fromLayout, toLayout, errors.New("同步需要支持一致性读取和事务写入的表")
	}
	return fromLayout, toLayout, nil
}

type databaseSyncSchemaChange struct {
	Name string
	SQL  string
}

func databaseSyncColumnChanges(engine string, endpoint DatabaseCompareEndpoint, source, target databaseCompareLayout) []databaseSyncSchemaChange {
	targetColumns := comparisonColumnMap(target.structure.Columns)
	var commands []databaseSyncSchemaChange
	for _, column := range source.structure.Columns {
		if _, exists := targetColumns[column.Name]; exists || !column.Nullable || column.Default != nil {
			continue
		}
		metadata := source.metadata[column.Name]
		if !databaseSyncAddColumnType(engine, metadata) {
			continue
		}
		spec := column.Type
		if engine == DatabaseMySQL && metadata.charset != "" {
			spec += " CHARACTER SET " + quoteDatabaseIdentifier(engine, metadata.charset)
			spec += " COLLATE " + quoteDatabaseIdentifier(engine, metadata.collation)
		}
		commands = append(commands, databaseSyncSchemaChange{
			Name: column.Name,
			SQL:  "ALTER TABLE " + databaseSyncQualified(engine, endpoint) + " ADD COLUMN " + quoteDatabaseIdentifier(engine, column.Name) + " " + spec + " NULL",
		})
	}
	return commands
}

func databaseSyncSchemaState(ctx context.Context, source, target *sql.Tx, record *databaseSyncRecord) (map[string]bool, error) {
	from, to := record.Job.Source, record.Job.Target
	fromLayout, toLayout, err := databaseSyncReadLayouts(ctx, source, target, record.Job.Engine, &from, &to)
	if err != nil {
		return nil, err
	}
	sourceID, err := databaseSyncTableIdentity(ctx, source, record.Job.Engine, from)
	if err != nil {
		return nil, err
	}
	targetID, err := databaseSyncTableIdentity(ctx, target, record.Job.Engine, to)
	if err != nil {
		return nil, err
	}
	expectedTargetID := record.TargetIdentity
	if record.Job.Engine == DatabaseMySQL {
		targetID, _, _ = strings.Cut(targetID, ":created=")
		expectedTargetID, _, _ = strings.Cut(expectedTargetID, ":created=")
	}
	if sourceID != record.SourceIdentity || targetID != expectedTargetID {
		return nil, errDatabaseSyncConflict
	}
	sourceColumns := comparisonColumnMap(fromLayout.structure.Columns)
	state := make(map[string]bool, len(record.SchemaColumns))
	toLayout.structure.Columns = slices.DeleteFunc(toLayout.structure.Columns, func(column DatabaseColumn) bool {
		if !slices.Contains(record.SchemaColumns, column.Name) {
			return false
		}
		expected := sourceColumns[column.Name]
		if expected.Type == column.Type && column.Nullable && column.Default == nil &&
			fromLayout.metadata[column.Name] == toLayout.metadata[column.Name] {
			state[column.Name] = true
			return true
		}
		return false
	})
	if databaseSyncLayoutSignature(fromLayout, toLayout) != record.LayoutSignature {
		return nil, errDatabaseSyncConflict
	}
	return state, nil
}
