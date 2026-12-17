package service

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

type DatabaseCreateColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Primary  bool   `json:"primary"`
}
type DatabaseCreateTableInput struct {
	DatabaseTableInput
	Columns []DatabaseCreateColumn `json:"columns"`
	Token   string                 `json:"token"`
}
type DatabaseCreateTablePlan struct {
	SQL    string `json:"sql"`
	Token  string `json:"token"`
	Schema string `json:"schema"`
}

func databaseCreateSQL(engine string, input DatabaseCreateTableInput) (string, error) {
	if engine != DatabaseMySQL && engine != DatabasePostgres {
		return "", fmt.Errorf("新建表仅支持 MySQL 和 PostgreSQL")
	}
	valid := func(s string) bool {
		if strings.TrimSpace(s) != s || s == "" || strings.ContainsAny(s, "\x00\r\n") || !utf8.ValidString(s) {
			return false
		}
		if engine == DatabaseMySQL {
			return utf8.RuneCountInString(s) <= 64
		}
		return len(s) <= 63
	}
	if !valid(input.Table) || !valid(input.Schema) || len(input.Columns) == 0 || len(input.Columns) > 256 {
		return "", fmt.Errorf("请检查表名、Schema 和字段数量")
	}
	if engine == DatabaseMySQL && input.Schema != input.Database {
		return "", fmt.Errorf("新建表的目标库与当前库不一致")
	}
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	seen := map[string]bool{}
	var columns, primary []string
	for _, c := range input.Columns {
		key := c.Name
		if engine == DatabaseMySQL {
			key = strings.ToLower(key)
		}
		if !valid(c.Name) || seen[key] {
			return "", fmt.Errorf("字段名称无效或重复：%s", c.Name)
		}
		seen[key] = true
		typ := strings.ToLower(strings.TrimSpace(c.Type))
		if !designTypes.MatchString(typ) || engine == DatabasePostgres && (typ == "datetime" || typ == "blob" || typ == "double") || engine == DatabaseMySQL && (typ == "uuid" || typ == "jsonb" || typ == "bytea") {
			return "", fmt.Errorf("字段 %s 的类型不受支持", c.Name)
		}
		if c.Primary {
			primary = append(primary, quote(c.Name))
		}
		columns = append(columns, quote(c.Name)+" "+designColumnDefinition(DatabaseDesignChange{Type: typ, Nullable: c.Nullable && !c.Primary}))
	}
	if len(primary) > 0 {
		columns = append(columns, "PRIMARY KEY ("+strings.Join(primary, ", ")+")")
	}
	statement := "CREATE TABLE " + quote(input.Schema) + "." + quote(input.Table) + " (\n  " + strings.Join(columns, ",\n  ") + "\n)"
	if engine == DatabaseMySQL {
		statement += " ENGINE=InnoDB"
	}
	return statement + ";", nil
}

func (s *Service) CreateDatabaseTable(ctx context.Context, workspaceID string, input DatabaseCreateTableInput, apply bool) (DatabaseCreateTablePlan, error) {
	var plan DatabaseCreateTablePlan
	db, life, engine, err := s.databaseTargetSession(workspaceID, input.ConnectionID, input.Database, apply)
	if err != nil {
		return plan, err
	}
	if engine != DatabasePostgres && engine != DatabaseMySQL {
		return plan, fmt.Errorf("新建表仅支持 MySQL 和 PostgreSQL")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(life, cancel)
	defer stop()
	if life.Err() != nil {
		return plan, context.Canceled
	}
	input.Schema, err = databaseTableSchema(ctx, db, engine, input.DatabaseTableInput)
	if err != nil {
		return plan, err
	}
	plan.Schema = input.Schema
	plan.SQL, err = databaseCreateSQL(engine, input)
	if err != nil {
		return plan, err
	}
	plan.Token = designHash(workspaceID, fmt.Sprintf("%p", db), engine, input.DatabaseTableInput, plan.SQL)
	if !apply {
		return plan, nil
	}
	if input.Token != plan.Token {
		return plan, fmt.Errorf("建表内容或目标连接已变化，请重新预览")
	}
	// No IF NOT EXISTS: a concurrent creator must surface as a conflict.
	_, err = db.ExecContext(ctx, plan.SQL)
	return plan, err
}
