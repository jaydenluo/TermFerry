package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type DorisTransferInput struct {
	RetryOf       string                  `json:"retryOf,omitempty"`
	PreflightOnly bool                    `json:"preflightOnly,omitempty"`
	PreviewToken  string                  `json:"previewToken,omitempty"`
	MappingStamp  string                  `json:"mappingStamp,omitempty"`
	Source        DatabaseCompareEndpoint `json:"source"`
	Database      string                  `json:"database"`
	Table         string                  `json:"table"`
	BatchID       string                  `json:"batchId"`
	ColumnMap     map[string]string       `json:"columnMap"`
	VerifyOnly    bool                    `json:"verifyOnly"`
}

// TransferDorisTable streams one ordered query into bounded, labelled loads.
func (s *Service) TransferDorisTable(ctx context.Context, targetWorkspaceID, targetProfileID string, input DorisTransferInput) (DorisStreamLoadResult, error) {
	session, err := s.databaseBackupTarget(targetWorkspaceID, targetProfileID)
	if err != nil {
		return DorisStreamLoadResult{}, err
	}
	if session.profile.ReadOnly && !input.VerifyOnly && !input.PreflightOnly {
		return DorisStreamLoadResult{}, errDatabaseProfileReadOnly
	}
	ctx, end := withDatabaseLifetime(ctx, session.lifetime)
	defer end()
	target := DatabaseCompareEndpoint{WorkspaceID: targetWorkspaceID, ConnectionID: targetProfileID, Database: input.Database, Table: input.Table}
	if err := s.checkDatabaseMappingStamp(ctx, input.Source, target, "doris", false, input.MappingStamp); err != nil {
		return DorisStreamLoadResult{}, err
	}
	meta, err := s.GetDorisTable(ctx, targetWorkspaceID, targetProfileID, input.Database, input.Table)
	if err != nil {
		return DorisStreamLoadResult{}, err
	}
	if input.Source.WorkspaceID == targetWorkspaceID && input.Source.ConnectionID == targetProfileID &&
		input.Source.Database == input.Database && input.Source.Table == input.Table {
		return DorisStreamLoadResult{}, fmt.Errorf("请选择不同的 Doris 源表和目标表")
	}
	source, lifetime, engine, err := s.DatabaseSession(input.Source.WorkspaceID, input.Source.ConnectionID, input.Source.Database)
	if err != nil {
		return DorisStreamLoadResult{}, err
	}
	if engine != DatabaseMySQL && engine != DatabaseDoris && engine != DatabasePostgres {
		return DorisStreamLoadResult{}, fmt.Errorf("此导入方向需要 MySQL、PostgreSQL 或 Doris 源连接")
	}
	ctx, stop := withDatabaseLifetime(ctx, lifetime)
	defer stop()
	if !dorisObjectName(input.Source.Database) || !dorisObjectName(input.Source.Table) {
		return DorisStreamLoadResult{}, fmt.Errorf("源库或源表名无效")
	}
	if input.MappingStamp != "" {
		for _, column := range meta.Columns {
			if input.ColumnMap[column.Name] == "" {
				return DorisStreamLoadResult{}, fmt.Errorf("Doris 导入需要明确映射目标列 %q", column.Name)
			}
		}
		if len(input.ColumnMap) != len(meta.Columns) {
			return DorisStreamLoadResult{}, fmt.Errorf("目标字段映射不存在或重复")
		}
	}
	for name, from := range input.ColumnMap {
		found := false
		for _, c := range meta.Columns {
			if c.Name == name {
				found = true
				break
			}
		}
		if !found || from == "" {
			return DorisStreamLoadResult{}, fmt.Errorf("目标字段 %s 映射无效，请检查键、分桶字段和源列", name)
		}
	}
	columns := make([]string, len(meta.Columns))
	sourceNames := make([]string, len(meta.Columns))
	sourceColumns := make([]string, len(meta.Columns))
	order := make([]string, len(meta.Columns))
	schema, quoteEngine := input.Source.Database, DatabaseMySQL
	if engine == DatabasePostgres {
		quoteEngine = engine
		schema = input.Source.Schema
		if schema == "" {
			schema = "public"
		}
		if !dorisObjectName(schema) {
			return DorisStreamLoadResult{}, fmt.Errorf("源 Schema 名无效")
		}
	}
	for i, column := range meta.Columns {
		from := input.ColumnMap[column.Name]
		if from == "" {
			from = column.Name
		}
		if !dorisObjectName(from) {
			return DorisStreamLoadResult{}, fmt.Errorf("源列名无效")
		}
		columns[i] = column.Name
		sourceNames[i] = from
		sourceColumns[i] = quoteDatabaseIdentifier(quoteEngine, from)
		order[i] = sourceColumns[i]
		if engine == DatabasePostgres {
			order[i] = "CAST(" + sourceColumns[i] + " AS TEXT) COLLATE \"C\""
		}
	}
	if len(columns) == 0 {
		return DorisStreamLoadResult{}, fmt.Errorf("目标没有可导入的列")
	}
	targetName := quoteDatabaseIdentifier(quoteEngine, schema) + "." + quoteDatabaseIdentifier(quoteEngine, input.Source.Table)
	statement := "SELECT " + strings.Join(sourceColumns, ",") + " FROM " + targetName
	// Sorting all selected columns yields a stable order for duplicate keys,
	// aggregate inputs, and retries of the same table snapshot.
	// MySQL collations can compare distinct text values as equal.
	if engine == DatabaseMySQL {
		for _, column := range sourceColumns {
			order = append(order, "SHA2(CAST("+column+" AS BINARY),256)")
		}
	}
	statement += " ORDER BY " + strings.Join(order, ",")
	scan := func(visit func(map[string]any) error) error {
		if err := scanDorisRows(ctx, source, statement, columns, sourceNames, meta.Columns, visit); err != nil {
			return fmt.Errorf("读取源表失败，请检查键、分桶字段及源列映射: %w", err)
		}
		return s.checkDatabaseMappingStamp(ctx, input.Source, target, "doris", false, input.MappingStamp)
	}
	var mapping []string
	for i, c := range meta.Columns {
		mapping = append(mapping, sourceNames[i]+" → "+c.Name+" ("+c.Type+")")
	}
	return s.ApplyDorisStreamLoad(ctx, targetWorkspaceID, targetProfileID, DorisStreamLoadInput{
		Database: input.Database, Table: input.Table, BatchID: input.BatchID, Columns: columns, scan: scan, transfer: &input, RetryOf: input.RetryOf, mapping: mapping, ddl: meta.DDL, VerifyOnly: input.VerifyOnly,
	})
}

func scanDorisRows(ctx context.Context, pool *sql.DB, statement string, columns, sourceNames []string, target []DorisColumn, visit func(map[string]any) error, args ...any) error {
	stream, err := pool.QueryContext(ctx, statement, args...)
	if err != nil {
		return err
	}
	defer stream.Close()
	types, err := stream.ColumnTypes()
	if err != nil {
		return err
	}
	values := make([]any, len(columns))
	addresses := make([]any, len(columns))
	for i := range values {
		addresses[i] = &values[i]
	}
	for stream.Next() {
		if err := stream.Scan(addresses...); err != nil {
			return err
		}
		row := make(map[string]any, len(columns))
		for i, value := range values {
			value, err = dorisTransferValue(value, types[i].DatabaseTypeName(), target[i].Type)
			if err != nil {
				return fmt.Errorf("源列 %s 转换失败: %w", sourceNames[i], err)
			}
			row[columns[i]] = value
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return stream.Err()
}

func dorisTransferValue(value any, sourceType, targetType string) (any, error) {
	switch typed := value.(type) {
	case []byte:
		if !utf8.Valid(typed) || strings.Contains(sourceType, "BINARY") || strings.Contains(sourceType, "BLOB") || sourceType == "BIT" || sourceType == "BYTEA" {
			return nil, fmt.Errorf("当前路径无法无损导入二进制值")
		}
		return decodeDorisTransferText(string(typed), targetType)
	case string:
		return decodeDorisTransferText(typed, targetType)
	case time.Time:
		if sourceType == "TIMESTAMPTZ" {
			typed = typed.UTC()
		}
		if sourceType == "DATE" {
			return typed.Format("2006-01-02"), nil
		}
		return typed.Format("2006-01-02 15:04:05.999999"), nil
	default:
		return value, nil
	}
}

func decodeDorisTransferText(value, targetType string) (any, error) {
	kind := strings.ToUpper(targetType)
	if strings.HasPrefix(kind, "ARRAY") || strings.HasPrefix(kind, "MAP") || strings.HasPrefix(kind, "STRUCT") || kind == "JSON" || kind == "JSONB" {
		if !json.Valid([]byte(value)) {
			return nil, fmt.Errorf("值无法编码为目标 JSON 或复合类型")
		}
		return json.RawMessage(value), nil
	}
	return value, nil
}
