package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type DatabaseCompareEndpoint struct {
	WorkspaceID  string `json:"workspaceId"`
	ConnectionID string `json:"connectionId"`
	Database     string `json:"database"`
	Schema       string `json:"schema"`
	Table        string `json:"table"`
}

type DatabaseCompareMapping struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type DatabaseStructureCompareInput struct {
	Source        DatabaseCompareEndpoint  `json:"source"`
	Target        DatabaseCompareEndpoint  `json:"target"`
	TableMappings []DatabaseCompareMapping `json:"tableMappings"`
}

type DatabaseStructureCompareResult struct {
	Engine string                    `json:"engine"`
	Source DatabaseCompareEndpoint   `json:"source"`
	Target DatabaseCompareEndpoint   `json:"target"`
	Tables []DatabaseTableDifference `json:"tables"`
}

type DatabaseTableDifference struct {
	Source  string                    `json:"source"`
	Target  string                    `json:"target"`
	Kind    string                    `json:"kind"`
	Changes []DatabaseStructureChange `json:"changes"`
}

type DatabaseStructureChange struct {
	Kind   string `json:"kind"`
	Object string `json:"object"`
	Name   string `json:"name"`
	Source string `json:"source"`
	Target string `json:"target"`
	SQL    string `json:"sql,omitempty"`
}

func (s *Service) CompareDatabaseStructure(ctx context.Context, input DatabaseStructureCompareInput) (DatabaseStructureCompareResult, error) {
	var result DatabaseStructureCompareResult
	err := s.withDatabaseComparison(ctx, input.Source, input.Target, func(ctx context.Context, source, target *sql.Tx, engine string) error {
		sourceCatalog, err := comparisonCatalog(ctx, source, engine, input.Source)
		if err != nil {
			return fmt.Errorf("读取源端元数据: %w", err)
		}
		targetCatalog, err := comparisonCatalog(ctx, target, engine, input.Target)
		if err != nil {
			return fmt.Errorf("读取目标端元数据: %w", err)
		}
		result = DatabaseStructureCompareResult{
			Engine: engine, Source: input.Source, Target: input.Target, Tables: []DatabaseTableDifference{},
		}
		result.Source.Database, result.Source.Schema = sourceCatalog.Database, sourceCatalog.Schema
		result.Target.Database, result.Target.Schema = targetCatalog.Database, targetCatalog.Schema
		pairs, err := comparisonTablePairs(sourceCatalog.Tables, targetCatalog.Tables, input)
		if err != nil {
			return err
		}
		sourceKinds, targetKinds := comparisonTableKinds(sourceCatalog.Tables), comparisonTableKinds(targetCatalog.Tables)
		for _, pair := range pairs {
			diff := DatabaseTableDifference{Source: pair.Source, Target: pair.Target, Kind: "equal", Changes: []DatabaseStructureChange{}}
			sourceKind, targetKind := sourceKinds[pair.Source], targetKinds[pair.Target]
			fromDefinition, toDefinition := sourceKind, targetKind
			for _, side := range []struct {
				tx                  *sql.Tx
				schema, table, kind string
				definition          *string
			}{
				{source, result.Source.Schema, pair.Source, sourceKind, &fromDefinition},
				{target, result.Target.Schema, pair.Target, targetKind, &toDefinition},
			} {
				if engine != DatabasePostgres || !strings.Contains(side.kind, "VIEW") {
					continue
				}
				view, err := databaseComparePostgresView(ctx, side.tx, side.schema, side.table)
				if err != nil {
					return err
				}
				*side.definition = view
			}
			if sourceKind == "" || targetKind == "" || sourceKind != targetKind || fromDefinition != toDefinition {
				name := pair.Source
				if name == "" {
					name = pair.Target
				}
				diff.Changes = append(diff.Changes, DatabaseStructureChange{
					Kind: differenceKind(sourceKind != "", targetKind != ""), Object: "table", Name: name,
					Source: fromDefinition, Target: toDefinition,
				})
			}
			if err := compareTableStructures(ctx, source, target, engine, result.Source.Schema, result.Target.Schema, pair, sourceKind, targetKind, &diff); err != nil {
				return err
			}
			if sourceKind == "" || targetKind == "" {
				diff.Kind = diff.Changes[0].Kind
			} else if len(diff.Changes) > 0 {
				diff.Kind = "changed"
			}
			result.Tables = append(result.Tables, diff)
		}
		return nil
	})
	return result, err
}

func databaseComparePostgresView(ctx context.Context, tx *sql.Tx, schema, table string) (string, error) {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT pg_catalog.pg_get_viewdef(c.oid, true)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=$1 AND c.relname=$2`, schema, table).Scan(&definition)
	return definition, err
}

func (s *Service) withDatabaseComparison(ctx context.Context, source, target DatabaseCompareEndpoint, run func(context.Context, *sql.Tx, *sql.Tx, string) error) error {
	sourcePool, sourceLifetime, sourceEngine, err := s.DatabaseSession(source.WorkspaceID, source.ConnectionID, source.Database)
	if err != nil {
		return fmt.Errorf("打开源端连接: %w", err)
	}
	targetPool, targetLifetime, targetEngine, err := s.DatabaseSession(target.WorkspaceID, target.ConnectionID, target.Database)
	if err != nil {
		return fmt.Errorf("打开目标端连接: %w", err)
	}
	if sourceEngine != targetEngine {
		return errors.New("请选择相同数据库引擎的连接")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopSource := context.AfterFunc(sourceLifetime, cancel)
	defer stopSource()
	stopTarget := context.AfterFunc(targetLifetime, cancel)
	defer stopTarget()
	options := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	if sourceLifetime.Err() != nil || targetLifetime.Err() != nil {
		return context.Canceled
	}
	sourceTx, err := sourcePool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("建立源端只读快照: %w", err)
	}
	defer sourceTx.Rollback()
	targetTx, err := targetPool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("建立目标端只读快照: %w", err)
	}
	defer targetTx.Rollback()
	if sourceEngine == DatabasePostgres {
		for _, tx := range []*sql.Tx{sourceTx, targetTx} {
			if _, err := tx.ExecContext(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "SET LOCAL DateStyle = 'ISO, YMD'"); err != nil {
				return err
			}
		}
	}
	err = run(ctx, sourceTx, targetTx, sourceEngine)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func comparisonCatalog(ctx context.Context, tx *sql.Tx, engine string, endpoint DatabaseCompareEndpoint) (DatabaseCatalog, error) {
	return listDatabaseCatalog(ctx, tx, engine, DatabaseCatalogInput{Database: endpoint.Database, Schema: endpoint.Schema})
}

func comparisonTableKinds(tables []DatabaseCatalogTable) map[string]string {
	kinds := make(map[string]string, len(tables))
	for _, table := range tables {
		kinds[table.Name] = table.Kind
	}
	return kinds
}

func comparisonTablePairs(source, target []DatabaseCatalogTable, input DatabaseStructureCompareInput) ([]DatabaseCompareMapping, error) {
	if len(input.TableMappings) != 0 && (input.Source.Table != "" || input.Target.Table != "") {
		return nil, errors.New("指定表和表映射只能选择一种")
	}
	if input.Source.Table != "" || input.Target.Table != "" {
		pair := DatabaseCompareMapping{Source: input.Source.Table, Target: input.Target.Table}
		if pair.Source == "" {
			pair.Source = pair.Target
		}
		if pair.Target == "" {
			pair.Target = pair.Source
		}
		if comparisonTableKinds(source)[pair.Source] == "" && comparisonTableKinds(target)[pair.Target] == "" {
			return nil, errors.New("找不到指定的源表和目标表")
		}
		return []DatabaseCompareMapping{pair}, nil
	}
	sourceKinds, targetKinds := comparisonTableKinds(source), comparisonTableKinds(target)
	pairs := append([]DatabaseCompareMapping{}, input.TableMappings...)
	seenSource, seenTarget := map[string]bool{}, map[string]bool{}
	for _, pair := range pairs {
		if pair.Source == "" || pair.Target == "" || seenSource[pair.Source] || seenTarget[pair.Target] {
			return nil, errors.New("表映射需包含不重复的源表和目标表")
		}
		if sourceKinds[pair.Source] == "" && targetKinds[pair.Target] == "" {
			return nil, fmt.Errorf("找不到映射的表 %q 和 %q", pair.Source, pair.Target)
		}
		seenSource[pair.Source], seenTarget[pair.Target] = true, true
	}
	for _, table := range source {
		if seenSource[table.Name] {
			continue
		}
		pair := DatabaseCompareMapping{Source: table.Name}
		if !seenTarget[table.Name] && targetKinds[table.Name] != "" {
			pair.Target = table.Name
			seenTarget[table.Name] = true
		}
		pairs = append(pairs, pair)
	}
	for _, table := range target {
		if !seenTarget[table.Name] {
			pairs = append(pairs, DatabaseCompareMapping{Target: table.Name})
		}
	}
	return pairs, nil
}

func compareTableStructures(ctx context.Context, source, target *sql.Tx, engine, sourceSchema, targetSchema string, pair DatabaseCompareMapping, sourceKind, targetKind string, result *DatabaseTableDifference) error {
	var from, to DatabaseTableStructure
	var sourceMeta, targetMeta map[string]databaseCompareColumnMeta
	var err error
	if sourceKind != "" {
		from, sourceMeta, err = comparisonStructure(ctx, source, engine, sourceSchema, pair.Source)
		if err != nil {
			return fmt.Errorf("读取源表 %q: %w", pair.Source, err)
		}
	}
	if targetKind != "" {
		to, targetMeta, err = comparisonStructure(ctx, target, engine, targetSchema, pair.Target)
		if err != nil {
			return fmt.Errorf("读取目标表 %q: %w", pair.Target, err)
		}
	}
	result.Changes = append(result.Changes, compareStructureObjects("column", comparisonColumns(from.Columns, sourceMeta), comparisonColumns(to.Columns, targetMeta))...)
	indexes := compareStructureObjects("index", comparisonIndexes(from.Indexes, engine), comparisonIndexes(to.Indexes, engine))
	if engine == DatabasePostgres {
		fromSQL, toSQL := databaseCompareIndexDDL(from.Indexes), databaseCompareIndexDDL(to.Indexes)
		for i := range indexes {
			index := &indexes[i]
			index.Source, index.Target = fromSQL[index.Name], toSQL[index.Name]
		}
	}
	result.Changes = append(result.Changes, indexes...)
	result.Changes = append(result.Changes, compareStructureObjects("constraint", comparisonConstraints(from.Constraints), comparisonConstraints(to.Constraints))...)
	if sourceKind == "BASE TABLE" && targetKind == "BASE TABLE" && (engine == DatabasePostgres || engine == DatabaseMySQL) {
		endpoint := DatabaseCompareEndpoint{Schema: targetSchema, Table: pair.Target}
		commands := make(map[string]string)
		for _, change := range databaseSyncColumnChanges(engine, endpoint,
			databaseCompareLayout{structure: from, metadata: sourceMeta}, databaseCompareLayout{structure: to, metadata: targetMeta}) {
			commands[change.Name] = change.SQL
		}
		for i := range result.Changes {
			change := &result.Changes[i]
			if change.Object == "column" && change.Kind == "sourceOnly" {
				change.SQL = commands[change.Name]
			}
		}
	}

	return nil
}

func databaseCompareIndexDDL(indexes []DatabaseIndex) map[string]string {
	result := make(map[string]string, len(indexes))
	for _, index := range indexes {
		result[index.Name] = index.Definition
	}
	return result
}

func comparisonStructure(ctx context.Context, tx *sql.Tx, engine, schema, table string) (DatabaseTableStructure, map[string]databaseCompareColumnMeta, error) {
	structure, err := readDatabaseTableStructure(ctx, tx, engine, DatabaseTableInput{Schema: schema, Table: table})
	if err != nil {
		return structure, nil, err
	}
	metadata, err := comparisonColumnMetadata(ctx, tx, engine, schema, table)
	return structure, metadata, err
}

func comparisonColumns(columns []DatabaseColumn, meta map[string]databaseCompareColumnMeta) map[string]string {
	result := make(map[string]string, len(columns))
	for _, column := range columns {
		definition := column.Type
		if collation := meta[column.Name].collation; collation != "" {
			definition += " COLLATE " + collation
		}
		if !column.Nullable {
			definition += " NOT NULL"
		}
		if column.Default != nil {
			definition += " DEFAULT " + *column.Default
		}
		result[column.Name] = definition
	}
	return result
}

func comparisonIndexes(indexes []DatabaseIndex, engine string) map[string]string {
	result := make(map[string]string, len(indexes))
	for _, index := range indexes {
		definition := index.Definition
		if engine == DatabasePostgres {
			definition = databaseIndexDefinitionOptions(definition)
		}
		switch {
		case index.Primary:
			definition += " PRIMARY KEY"
		case index.Unique:
			definition += " UNIQUE"
		}
		result[index.Name] = definition
	}
	return result
}

func databaseIndexDefinitionOptions(definition string) string {
	for position := 0; position < len(definition); position++ {
		if definition[position] == '"' {
			end := endDatabaseSQLQuote(definition, position, '"', false)
			if end < 0 {
				return definition
			}
			position = end - 1
			continue
		}
		if strings.HasPrefix(definition[position:], " USING ") {
			return definition[position+1:]
		}
	}
	return definition
}

func comparisonConstraints(constraints []DatabaseConstraint) map[string]string {
	result := make(map[string]string, len(constraints))
	for _, constraint := range constraints {
		result[constraint.Kind+" "+constraint.Name] = constraint.Definition
	}
	return result
}

func compareStructureObjects(object string, source, target map[string]string) []DatabaseStructureChange {
	names := maps.Clone(source)
	maps.Copy(names, target)
	result := make([]DatabaseStructureChange, 0)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		from, sourceExists := source[name]
		to, targetExists := target[name]
		if sourceExists && targetExists && from == to {
			continue
		}
		result = append(result, DatabaseStructureChange{
			Kind: differenceKind(sourceExists, targetExists), Object: object, Name: name, Source: from, Target: to,
		})
	}
	return result
}

func differenceKind(source, target bool) string {
	switch {
	case !target:
		return "sourceOnly"
	case !source:
		return "targetOnly"
	default:
		return "changed"
	}
}
