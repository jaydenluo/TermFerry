package service

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type DorisTable struct {
	Database     string           `json:"database"`
	Name         string           `json:"name"`
	Version      string           `json:"version"`
	Model        string           `json:"model"`
	Keys         []string         `json:"keys"`
	DDL          string           `json:"ddl"`
	Columns      []DorisColumn    `json:"columns"`
	Partitions   []map[string]any `json:"partitions"`
	Distribution string           `json:"distribution"`
}

type DorisColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	IsKey    bool   `json:"isKey"`
	Nullable bool   `json:"nullable"`
	Extra    string `json:"extra"`
}

var (
	dorisModelPattern        = regexp.MustCompile("(?mi)^\\s*(UNIQUE|DUPLICATE|AGGREGATE)\\s+KEY\\s*\\(((?:\\s*\x60(?:[^\x60]|\x60\x60)+\x60\\s*,?)+)\\)")
	dorisKeyNamePattern      = regexp.MustCompile("\x60((?:[^\x60]|\x60\x60)+)\x60")
	dorisDistributionPattern = regexp.MustCompile(`(?mi)^\s*DISTRIBUTED BY\s+[^\r\n]+`)
)

func dorisObjectName(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 128 &&
		!strings.ContainsAny(value, "\x00\r\n/\\") && value != "." && value != ".."
}

func (s *Service) GetDorisTable(ctx context.Context, workspaceID, profileID, database, table string) (DorisTable, error) {
	if !dorisObjectName(database) || !dorisObjectName(table) {
		return DorisTable{}, fmt.Errorf("Doris 数据库或表名无效")
	}
	db, lifetime, engine, err := s.DatabaseSession(workspaceID, profileID, database)
	if err != nil {
		return DorisTable{}, err
	}
	if engine != DatabaseDoris {
		return DorisTable{}, fmt.Errorf("请选择 Doris 连接")
	}
	ctx, stop := withDatabaseLifetime(ctx, lifetime)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return readDorisTable(ctx, db, database, table)
}

func readDorisTable(ctx context.Context, db *sql.DB, database, table string) (DorisTable, error) {
	result := DorisTable{Database: database, Name: table, Columns: []DorisColumn{}, Keys: []string{}, Partitions: []map[string]any{}}
	if err := db.QueryRowContext(ctx, "SELECT @@version_comment").Scan(&result.Version); err != nil {
		return result, fmt.Errorf("Doris SQL 版本查询失败: %w", err)
	}
	target := quoteDatabaseIdentifier(DatabaseMySQL, database) + "." + quoteDatabaseIdentifier(DatabaseMySQL, table)
	var tableName string
	if err := db.QueryRowContext(ctx, "SHOW CREATE TABLE "+target).Scan(&tableName, &result.DDL); err != nil {
		return result, fmt.Errorf("Doris 建表定义查询失败: %w", err)
	}
	match := dorisModelPattern.FindStringSubmatch(result.DDL)
	if len(match) != 3 {
		return result, fmt.Errorf("目标表不使用已支持的 Doris OLAP 表模型")
	}
	result.Model = strings.ToLower(match[1])
	for _, key := range dorisKeyNamePattern.FindAllStringSubmatch(match[2], -1) {
		result.Keys = append(result.Keys, strings.ReplaceAll(key[1], "``", "`"))
	}
	result.Distribution = strings.TrimSpace(dorisDistributionPattern.FindString(result.DDL))
	rows, err := dorisMetadataRows(ctx, db, `SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, EXTRA
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=? ORDER BY ORDINAL_POSITION`, database, table)
	if err != nil {
		return result, fmt.Errorf("Doris 列定义查询失败: %w", err)
	}
	for _, row := range rows {
		column := DorisColumn{
			Name: dorisRowText(row, "COLUMN_NAME"), Type: dorisRowText(row, "COLUMN_TYPE"),
			Nullable: strings.EqualFold(dorisRowText(row, "IS_NULLABLE"), "YES"),
			Extra:    dorisRowText(row, "EXTRA"),
		}
		column.IsKey = slices.Contains(result.Keys, column.Name)
		if column.Name == "" || column.Type == "" {
			return result, fmt.Errorf("Doris 列格式不受支持")
		}
		result.Columns = append(result.Columns, column)
	}
	result.Partitions, err = dorisMetadataRows(ctx, db, "SHOW PARTITIONS FROM "+target)
	if err != nil {
		return result, fmt.Errorf("Doris 分区查询失败: %w", err)
	}
	return result, err
}

func dorisMetadataRows(ctx context.Context, db *sql.DB, statement string, args ...any) ([]map[string]any, error) {
	rows, err := db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := []map[string]any{}
	for rows.Next() {
		if len(result) >= 10000 {
			return nil, fmt.Errorf("Doris 元数据行数超出限制")
		}
		values := make([]any, len(names))
		dest := make([]any, len(names))
		for i := range names {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		entry := make(map[string]any, len(names))
		for i, name := range names {
			item := values[i]
			if data, ok := item.([]byte); ok {
				item = string(data)
			}
			entry[name] = item
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

func dorisRowText(row map[string]any, name string) string {
	for key, value := range row {
		if strings.EqualFold(key, name) && value != nil {
			return fmt.Sprint(value)
		}
	}
	return ""
}

func validateDorisLoadColumns(table DorisTable, columns []string) error {
	if len(columns) != len(table.Columns) {
		return fmt.Errorf("Doris 导入需要明确映射目标表的全部列")
	}
	defined := make([]string, 0, len(table.Columns))
	for _, column := range table.Columns {
		defined = append(defined, column.Name)
	}
	used := map[string]bool{}
	for _, column := range columns {
		if !slices.Contains(defined, column) || used[column] {
			return fmt.Errorf("Doris 导入列不存在或重复")
		}
		used[column] = true
	}
	return nil
}
