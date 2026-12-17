package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
)

type DatabaseCrossInput struct {
	MappingStamp   string                   `json:"mappingStamp,omitempty"`
	Source         DatabaseCompareEndpoint  `json:"source"`
	Target         DatabaseCompareEndpoint  `json:"target"`
	ColumnMappings []DatabaseCompareMapping `json:"columnMappings"`
	SkipColumns    []string                 `json:"skipColumns"`
	StructureOnly  bool                     `json:"structureOnly"`
	CreateTarget   bool                     `json:"createTarget"`
	Timezone       string                   `json:"timezone"`
}

type DatabaseCrossRunInput struct {
	ID string `json:"id"`
}

type DatabaseCrossColumn struct {
	Source     string `json:"source"`
	Target     string `json:"target"`
	SourceType string `json:"sourceType"`
	TargetType string `json:"targetType"`
	Nullable   bool   `json:"nullable"`
	Conversion string `json:"conversion"`
	Identity   bool   `json:"identity"`
}

type DatabaseCrossIssue struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

type DatabaseCrossResult struct {
	ID           string                  `json:"id"`
	Source       DatabaseCompareEndpoint `json:"source"`
	Target       DatabaseCompareEndpoint `json:"target"`
	SourceEngine string                  `json:"sourceEngine"`
	TargetEngine string                  `json:"targetEngine"`
	Columns      []DatabaseCrossColumn   `json:"columns"`
	Keys         []string                `json:"keys"`
	DDL          string                  `json:"ddl"`
	Issues       []DatabaseCrossIssue    `json:"issues"`
	Rows         int                     `json:"rows"`
	Status       string                  `json:"status"`
	Error        string                  `json:"error"`
}

type databaseCrossRecord struct {
	Result                           DatabaseCrossResult
	Input                            DatabaseCrossInput
	SourceSignature, TargetSignature [32]byte
	SourceIdentity, TargetIdentity   string
	SourceLayout, TargetLayout       [32]byte
	DataDigest                       [32]byte
}

var databaseCrossRunning sync.Map

func (s *Service) PreviewDatabaseCross(ctx context.Context, input DatabaseCrossInput) (DatabaseCrossResult, error) {
	result := DatabaseCrossResult{
		ID: uuid.NewString(), Source: input.Source, Target: input.Target, Columns: []DatabaseCrossColumn{},
		Keys: []string{}, Issues: []DatabaseCrossIssue{}, Status: "ready",
	}
	if input.Source.Table == "" || input.Target.Table == "" {
		return result, errors.New("请选择源表和目标表")
	}
	if err := s.checkDatabaseMappingStamp(ctx, input.Source, input.Target, "cross", input.CreateTarget, input.MappingStamp); err != nil {
		return result, err
	}
	if input.Timezone != "" && input.Timezone != "UTC" {
		return result, errors.New("跨引擎迁移使用 UTC 传输有时区的值")
	}
	record := databaseCrossRecord{Input: input, Result: result}
	pools, err := s.databaseCrossOpen(ctx, &record, true)
	if err != nil {
		return record.Result, err
	}
	defer pools.Close()
	if err := record.preview(ctx, pools); err != nil {
		return record.Result, err
	}
	if record.Result.Status == "ready" {
		err = s.saveDatabaseCross(record)
	}
	return record.Result, err
}

func (s *Service) RunDatabaseCross(ctx context.Context, input DatabaseCrossRunInput) (DatabaseCrossResult, error) {
	lockKey := s.dataDir + ":" + input.ID
	if _, exists := databaseCrossRunning.LoadOrStore(lockKey, struct{}{}); exists {
		return DatabaseCrossResult{}, errors.New("跨引擎迁移任务正在运行")
	}
	defer databaseCrossRunning.Delete(lockKey)
	record, err := s.loadDatabaseCross(input.ID)
	if err != nil {
		return record.Result, err
	}
	if record.Result.Status == "applied" || record.Result.Status == "unknown" {
		return record.Result, nil
	}
	pools, err := s.databaseCrossOpen(ctx, &record, false)
	if err != nil {
		return record.Result, err
	}
	defer pools.Close()
	record.Result.Status = "ready"
	record.Result.Error = ""
	err = record.run(ctx, s, pools)
	if err != nil {
		if record.Result.Status != "unknown" {
			record.Result.Status = "failed"
		}
		record.Result.Error = err.Error()
	}
	return record.Result, s.saveDatabaseCross(record)
}

func (s *Service) saveDatabaseCross(record databaseCrossRecord) error {
	if _, err := s.db.SQL().Exec("CREATE TABLE IF NOT EXISTS database_cross_jobs (id TEXT PRIMARY KEY, payload BLOB NOT NULL)"); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = s.db.SQL().Exec("INSERT INTO database_cross_jobs (id,payload) VALUES (?,?) ON CONFLICT (id) DO UPDATE SET payload=excluded.payload", record.Result.ID, data)
	return err
}

func (s *Service) loadDatabaseCross(id string) (databaseCrossRecord, error) {
	var record databaseCrossRecord
	if _, err := uuid.Parse(id); err != nil {
		return record, errors.New("填写有效迁移任务 ID")
	}
	var payload []byte
	if err := s.db.SQL().QueryRow("SELECT payload FROM database_cross_jobs WHERE id=?", id).Scan(&payload); err != nil {
		return record, err
	}
	return record, json.Unmarshal(payload, &record)
}

func databaseCrossPreviewColumns(ctx context.Context, source *sql.Tx, record *databaseCrossRecord, layout databaseCompareLayout) ([]crossType, error) {
	result := &record.Result
	input := record.Input
	from := comparisonColumnMap(layout.structure.Columns)
	identity, err := databaseCrossIdentities(ctx, source, result.SourceEngine, result.Source)
	if err != nil {
		return nil, err
	}
	skipped := map[string]bool{}
	for _, name := range input.SkipColumns {
		if _, exists := from[name]; !exists {
			return nil, fmt.Errorf("找不到要跳过的源列 %q", name)
		}
		skipped[name] = true
	}
	mappings := input.ColumnMappings
	if len(mappings) == 0 {
		for _, column := range layout.structure.Columns {
			mappings = append(mappings, DatabaseCompareMapping{Source: column.Name, Target: column.Name})
		}
	}
	seenFrom, seenTo := map[string]bool{}, map[string]bool{}
	types := []crossType{}
	mapped := map[string]string{}
	for _, mapping := range mappings {
		column, exists := from[mapping.Source]
		if !exists || seenFrom[mapping.Source] || seenTo[strings.ToLower(mapping.Target)] {
			return nil, fmt.Errorf("源列不存在或列映射冲突 %q → %q", mapping.Source, mapping.Target)
		}
		if err := validateDatabaseCrossName(result.TargetEngine, mapping.Target); err != nil {
			return nil, err
		}
		seenFrom[mapping.Source] = true
		seenTo[strings.ToLower(mapping.Target)] = true
		if skipped[column.Name] {
			result.issue("skipped", column.Name, "已跳过源列")
			continue
		}
		kind, err := databaseCrossType(result.SourceEngine, column, layout.metadata[column.Name])
		if err != nil {
			result.issue("unsupported", column.Name, err.Error())
			continue
		}
		identityMode := identity[column.Name]
		if identityMode == "generated" {
			result.issue("unsupported", column.Name, "生成表达式需在目标端重新定义，迁移时可跳过该列")
			continue
		}
		supportsIdentity := kind.conversion == "integer" && slices.Contains([]string{"SMALLINT", "INT", "INTEGER", "BIGINT"}, kind.ddl)
		isIdentity := identityMode == "identity" && supportsIdentity
		if identityMode == "identity" && !isIdentity {
			result.issue("identity", column.Name, "目标保留现有数值，自增定义需单独建立")
		}
		if column.Default != nil && !isIdentity {
			result.issue("default", column.Name, "默认表达式继续由目标端指定")
		}
		result.Columns = append(result.Columns, DatabaseCrossColumn{
			Source: column.Name, Target: mapping.Target, SourceType: column.Type, TargetType: kind.ddl,
			Nullable: column.Nullable, Conversion: kind.conversion, Identity: isIdentity,
		})
		mapped[column.Name] = mapping.Target
		types = append(types, kind)
	}
	for _, column := range layout.structure.Columns {
		if !seenFrom[column.Name] {
			result.issue("skipped", column.Name, "源列未加入映射")
		}
	}
	for _, index := range layout.structure.Indexes {
		if index.Primary {
			for _, name := range index.Columns {
				if mapped[name] != "" {
					result.Keys = append(result.Keys, mapped[name])
				}
			}
			if len(result.Keys) != len(index.Columns) {
				result.issue("primaryKey", index.Name, "主键列需全部参与迁移")
				result.Keys = nil
			}
		} else {
			result.issue("index", index.Name, "请按目标数据库的语法创建所需索引")
		}
	}
	constraints, err := databaseConstraints(ctx, source, result.SourceEngine, result.Source.Schema, result.Source.Table)
	if err != nil {
		return nil, err
	}
	for _, constraint := range constraints {
		if constraint.Kind != "PRIMARY KEY" {
			result.issue("constraint", constraint.Name, constraint.Kind+" 定义需在目标处理")
		}
	}
	if len(types) == 0 {
		return nil, errors.New("没有可迁移的列")
	}
	for _, column := range result.Columns {
		if column.Identity && result.TargetEngine == DatabaseMySQL && !slices.Contains(result.Keys, column.Target) {
			result.issue("unsupported", column.Source, "MySQL 自增列需要作为主键的一部分")
		}
		if result.TargetEngine == DatabaseMySQL && strings.HasPrefix(column.TargetType, "LONGTEXT") && slices.Contains(result.Keys, column.Target) {
			result.issue("unsupported", column.Source, "MySQL 主键需要显式长度，请先建立兼容的源列")
		}
	}
	return types, nil
}

func validateDatabaseCrossName(engine, value string) error {
	maxLength := 64
	if engine == DatabasePostgres {
		maxLength = 63
	}
	if value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || len(value) > maxLength {
		return fmt.Errorf("目标标识符 %q 超出目标数据库支持范围", value)
	}
	return nil
}

func (result *DatabaseCrossResult) issue(kind, name, message string) {
	result.Issues = append(result.Issues, DatabaseCrossIssue{Kind: kind, Name: name, Message: message})
	if kind == "unsupported" {
		result.Status = "blocked"
	}
}

func databaseCrossIdentities(ctx context.Context, tx *sql.Tx, engine string, endpoint DatabaseCompareEndpoint) (map[string]string, error) {
	query := `SELECT a.attname,CASE WHEN a.attgenerated<>'' THEN 'generated'
		WHEN a.attidentity<>'' OR pg_catalog.pg_get_serial_sequence(pg_catalog.format('%I.%I',n.nspname,c.relname),a.attname) IS NOT NULL THEN 'identity' ELSE '' END
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid=a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=$1 AND c.relname=$2 AND a.attnum>0 AND NOT a.attisdropped`
	if engine == DatabaseMySQL {
		query = `SELECT COLUMN_NAME,CASE WHEN EXTRA LIKE '%auto_increment%' THEN 'identity'
			WHEN GENERATION_EXPRESSION<>'' THEN 'generated' ELSE '' END
			FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=?`
	}
	rows, err := tx.QueryContext(ctx, query, endpoint.Schema, endpoint.Table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, err
		}
		result[name] = kind
	}
	return result, rows.Err()
}

func databaseCrossCreateDDL(engine, relation string, columns []DatabaseCrossColumn, keys []string) string {
	definitions := make([]string, 0, len(columns)+1)
	for _, column := range columns {
		spec := quoteDatabaseIdentifier(engine, column.Target) + " " + column.TargetType
		if column.Identity {
			if engine == DatabasePostgres {
				spec += " GENERATED BY DEFAULT AS IDENTITY"
			} else {
				spec += " AUTO_INCREMENT"
			}
		}
		if !column.Nullable {
			spec += " NOT NULL"
		}
		definitions = append(definitions, spec)
	}
	if len(keys) > 0 {
		quoted := make([]string, len(keys))
		for i, key := range keys {
			quoted[i] = quoteDatabaseIdentifier(engine, key)
		}
		definitions = append(definitions, "PRIMARY KEY ("+strings.Join(quoted, ", ")+")")
	}
	statement := "CREATE TABLE " + relation + " (" + strings.Join(definitions, ", ") + ")"
	if engine == DatabaseMySQL {
		statement += " ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin"
	}
	return statement
}
