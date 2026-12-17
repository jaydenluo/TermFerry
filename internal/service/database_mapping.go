package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type DatabaseMappingInput struct {
	Source       DatabaseCompareEndpoint `json:"source"`
	Target       DatabaseCompareEndpoint `json:"target"`
	Mode         string                  `json:"mode"`
	Action       string                  `json:"action"`
	CreateTarget bool                    `json:"createTarget"`
	Rules        []DatabaseMappingRule   `json:"rules"`
}

type DatabaseMappingRule struct {
	Source string                   `json:"source"`
	Target string                   `json:"target"`
	Keys   []DatabaseCompareMapping `json:"keys"`
	Fields []DatabaseCompareMapping `json:"fields"`
	Skip   []string                 `json:"skip"`
	Stamp  string                   `json:"stamp"`
	Notes  []string                 `json:"notes"`
}

type DatabaseMappingResult struct {
	Rules []DatabaseMappingRule `json:"rules"`
	Notes []string              `json:"notes"`
}

const staleDatabaseMapping = "映射规则的连接、表身份或结构已变化，请重新选择并保存映射"

type databaseMappingSide struct {
	stop      func() bool
	pool      *sql.DB
	endpoint  DatabaseCompareEndpoint
	engine    string
	signature [32]byte
	tables    []DatabaseCatalogTable
}

type databaseMappingTable struct {
	layout     databaseCompareLayout
	identity   string
	definition string
	exists     bool
}

func (s *Service) ConfigureDatabaseMapping(ctx context.Context, input DatabaseMappingInput) (DatabaseMappingResult, error) {
	var result DatabaseMappingResult
	scoped, stop := context.WithCancel(ctx)
	defer stop()
	source, err := s.openDatabaseMappingSide(scoped, stop, input.Source)
	if err != nil {
		return result, err
	}
	defer source.stop()
	target, err := s.openDatabaseMappingSide(scoped, stop, input.Target)
	if err != nil {
		return result, err
	}
	defer target.stop()
	if !validDatabaseMappingDirection(input.Mode, source.engine, target.engine) {
		return result, errors.New("请选择受支持的映射方向")
	}
	from, to := source.endpoint, target.endpoint
	from.WorkspaceID, to.WorkspaceID = "", ""
	from.Table, to.Table = "", ""
	key := fmt.Sprintf("%x", databaseSyncFingerprint([]any{input.Mode, from, to}))

	switch input.Action {
	case "suggest":
		result.Rules, result.Notes = suggestDatabaseMappingTables(source, target, input)
	case "save", "load":
		if _, err := s.db.SQL().ExecContext(scoped, "CREATE TABLE IF NOT EXISTS database_mapping_rules (scope TEXT PRIMARY KEY, rules BLOB NOT NULL)"); err != nil {
			return result, err
		}
		if input.Action == "load" {
			var raw []byte
			err := s.db.SQL().QueryRowContext(scoped, "SELECT rules FROM database_mapping_rules WHERE scope=?", key).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return result, errors.New("当前连接及数据库范围没有保存的映射")
			}
			if err != nil {
				return result, err
			}
			if err := json.Unmarshal(raw, &input.Rules); err != nil {
				return result, err
			}
		}
		result.Rules = input.Rules
	default:
		return result, errors.New("未知映射操作")
	}
	if (input.Mode == "cross" || input.Mode == "doris") && len(result.Rules) > 1 {
		if input.Action != "suggest" {
			return DatabaseMappingResult{}, errors.New("请选择一对源表和目标表")
		}
		for _, row := range result.Rules {
			result.Notes = append(result.Notes, row.Source+" → "+row.Target)
		}
		result.Notes = append([]string{"存在多对候选，请手工指定一张源表或目标表"}, result.Notes...)
		result.Rules = nil
	}
	if len(result.Rules) > 50 || (input.Action != "suggest" && len(result.Rules) == 0) {
		return DatabaseMappingResult{}, errors.New("每次请选择 1 至 50 张表")
	}
	used := map[string]bool{}
	for i := range result.Rules {
		rule := &result.Rules[i]
		if rule.Source == "" || rule.Target == "" || used[rule.Target] || (source.signature == target.signature && from == to && rule.Source == rule.Target) {
			return DatabaseMappingResult{}, errors.New("请选择不同的源表和目标表，每张目标表只能出现一次")
		}
		used[rule.Target] = true
		left, right, stamp, err := readDatabaseMappingPair(scoped, source, target, *rule, input.Mode, input.CreateTarget)
		if err != nil {
			if input.Action == "load" {
				return DatabaseMappingResult{}, fmt.Errorf("%s：%w", staleDatabaseMapping, err)
			}
			return DatabaseMappingResult{}, err
		}
		if input.Action != "load" && left.identity != "" && left.identity == right.identity &&
			source.engine != DatabaseDoris && source.engine == target.engine && source.endpoint.Database == target.endpoint.Database &&
			source.endpoint.Schema == target.endpoint.Schema && rule.Source == rule.Target {
			return DatabaseMappingResult{}, errors.New("请选择不同的源表和目标表")
		}
		if (input.Action == "load" || rule.Stamp != "") && rule.Stamp != stamp {
			return DatabaseMappingResult{}, errors.New(staleDatabaseMapping)
		}
		rule.Stamp = stamp
		rule.Notes = nil
		if input.Action == "suggest" {
			suggestDatabaseMappingFields(rule, source.engine, input.Mode, left, right)
		} else if err := validateDatabaseMappingRule(*rule, input.Mode, source.engine, target.engine, left, right); err != nil {
			return DatabaseMappingResult{}, err
		}
	}
	if input.Action == "save" {
		raw, err := json.Marshal(result.Rules)
		if err != nil {
			return DatabaseMappingResult{}, err
		}
		_, err = s.db.SQL().ExecContext(scoped, "INSERT INTO database_mapping_rules (scope,rules) VALUES (?,?) ON CONFLICT(scope) DO UPDATE SET rules=excluded.rules", key, raw)
		return result, err
	}
	return result, scoped.Err()
}

func validDatabaseMappingDirection(mode, source, target string) bool {
	sqlEngine := func(engine string) bool { return engine == DatabaseMySQL || engine == DatabasePostgres }
	switch mode {
	case "difference", "schema", "full":
		return source == target && sqlEngine(source)
	case "cross":
		return source != target && sqlEngine(source) && sqlEngine(target)
	case "doris":
		return target == DatabaseDoris && (sqlEngine(source) || source == DatabaseDoris)
	}
	return false
}

func (s *Service) openDatabaseMappingSide(ctx context.Context, cancel context.CancelFunc, endpoint DatabaseCompareEndpoint) (databaseMappingSide, error) {
	var side databaseMappingSide
	endpoint.Database, endpoint.Schema, endpoint.Table = strings.TrimSpace(endpoint.Database), strings.TrimSpace(endpoint.Schema), strings.TrimSpace(endpoint.Table)
	pool, lifetime, engine, err := s.DatabaseSession(endpoint.WorkspaceID, endpoint.ConnectionID, endpoint.Database)
	if err != nil {
		return side, err
	}
	catalogCtx, stop := withDatabaseLifetime(ctx, lifetime)
	defer stop()
	if lifetime.Err() != nil {
		cancel()
		return side, lifetime.Err()
	}
	signature, err := s.databaseSyncSignature(endpoint)
	if err != nil {
		return side, err
	}
	target, err := s.databaseBackupTarget(endpoint.WorkspaceID, endpoint.ConnectionID)
	if err != nil {
		return side, err
	}
	signature = databaseSyncFingerprint([]any{signature, dorisServerIdentity(target)})
	if !slices.Contains([]string{DatabaseMySQL, DatabasePostgres, DatabaseDoris}, engine) {
		return side, errors.New("请选择受支持的映射数据库")
	}
	// Use the same default Schema as the existing data operations.
	if engine == DatabasePostgres && endpoint.Schema == "" {
		endpoint.Schema = "public"
		if defaultSchema, err := databaseTableSchema(catalogCtx, pool, engine, DatabaseTableInput{}); err != nil {
			return side, err
		} else if defaultSchema != "" {
			endpoint.Schema = defaultSchema
		}
	}
	catalog, err := readDatabaseMappingCatalog(catalogCtx, pool, engine, endpoint)
	if err != nil {
		return side, err
	}
	endpoint.Database, endpoint.Schema = catalog.Database, catalog.Schema
	if engine == DatabaseDoris {
		endpoint.Schema = endpoint.Database
	}
	return databaseMappingSide{stop: context.AfterFunc(lifetime, cancel), pool: pool, endpoint: endpoint, engine: engine, signature: signature, tables: catalog.Tables}, nil
}

func readDatabaseMappingCatalog(ctx context.Context, pool *sql.DB, engine string, endpoint DatabaseCompareEndpoint) (DatabaseCatalog, error) {
	if engine != DatabaseDoris {
		return listDatabaseRelations(ctx, pool, engine, DatabaseCatalogInput{Database: endpoint.Database, Schema: endpoint.Schema})
	}
	database := endpoint.Database
	if database == "" {
		if err := pool.QueryRowContext(ctx, "SELECT COALESCE(DATABASE(),'')").Scan(&database); err != nil {
			return DatabaseCatalog{}, err
		}
	}
	tables, err := databaseTables(ctx, pool, "SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME", database)
	return DatabaseCatalog{Database: database, Schema: database, Tables: tables}, err
}

func (side databaseMappingSide) readTable(ctx context.Context, name string) (databaseMappingTable, error) {
	if !slices.ContainsFunc(side.tables, func(table DatabaseCatalogTable) bool { return table.Name == name }) {
		return databaseMappingTable{}, nil
	}
	endpoint := side.endpoint
	endpoint.Table = name
	table := databaseMappingTable{exists: true}
	if side.engine == DatabaseDoris {
		meta, err := readDorisTable(ctx, side.pool, endpoint.Database, name)
		if err != nil {
			return table, err
		}
		table.definition = meta.DDL
		err = side.pool.QueryRowContext(ctx, "SELECT COALESCE(CAST(CREATE_TIME AS CHAR), '') FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=?", endpoint.Database, name).Scan(&table.identity)
		for _, column := range meta.Columns {
			table.layout.structure.Columns = append(table.layout.structure.Columns, DatabaseColumn{Name: column.Name, Type: column.Type, Nullable: column.Nullable})
		}
		if meta.Model == "unique" {
			table.layout.structure.Indexes = []DatabaseIndex{{Name: "UNIQUE KEY", Unique: true, Primary: true, Columns: meta.Keys, orderable: true}}
		}
		return table, err
	}
	tx, err := side.pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return table, err
	}
	defer tx.Rollback()
	table.layout, err = readComparisonLayout(ctx, tx, side.engine, &endpoint)
	if err == nil {
		table.identity, err = databaseSyncTableIdentity(ctx, tx, side.engine, endpoint)
	}
	return table, err
}

func readDatabaseMappingPair(ctx context.Context, source, target databaseMappingSide, rule DatabaseMappingRule, mode string, create bool) (databaseMappingTable, databaseMappingTable, string, error) {
	left, err := source.readTable(ctx, rule.Source)
	if err != nil {
		return left, databaseMappingTable{}, "", err
	}
	right, err := target.readTable(ctx, rule.Target)
	if err != nil {
		return left, right, "", err
	}
	if !left.exists || (!right.exists && (mode != "cross" || !create)) {
		return left, right, "", fmt.Errorf("源表或目标表不存在：%s → %s", rule.Source, rule.Target)
	}
	stamp := databaseSyncFingerprint([]any{
		mode, source.signature, target.signature, source.endpoint.Database, source.endpoint.Schema, target.endpoint.Database, target.endpoint.Schema,
		rule.Source, rule.Target, left.identity, right.identity, left.definition, right.definition, right.exists,
		databaseSyncLayoutSignature(left.layout, right.layout),
	})
	return left, right, fmt.Sprintf("%x", stamp), nil
}

func (s *Service) checkDatabaseMappingStamp(ctx context.Context, source, target DatabaseCompareEndpoint, mode string, create bool, stamp string) error {
	if stamp == "" {
		return nil
	}
	scoped, stop := context.WithCancel(ctx)
	defer stop()
	left, err := s.openDatabaseMappingSide(scoped, stop, source)
	if err != nil {
		return err
	}
	defer left.stop()
	right, err := s.openDatabaseMappingSide(scoped, stop, target)
	if err != nil {
		return err
	}
	defer right.stop()
	_, _, current, err := readDatabaseMappingPair(scoped, left, right, DatabaseMappingRule{Source: source.Table, Target: target.Table}, mode, create)
	if err != nil {
		return fmt.Errorf("%s：%w", staleDatabaseMapping, err)
	}
	if stamp != current {
		return errors.New(staleDatabaseMapping)
	}
	return nil
}
