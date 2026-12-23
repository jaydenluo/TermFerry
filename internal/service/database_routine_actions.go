package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

type DatabaseRoutineAction struct {
	Target      DatabaseRoutineInput `json:"target"`
	Action      string               `json:"action"`
	DDL         string               `json:"ddl"`
	OriginalDDL string               `json:"originalDDL"`
	Values      []*string            `json:"values"`
}

func (s *Service) ExecuteDatabaseRoutine(ctx context.Context, workspaceID string, input DatabaseRoutineAction) (result DatabaseQueryResult, err error) {
	started := time.Now()
	defer func() {
		sanitizeDatabaseQueryResult(&result)
		if err != nil {
			if clean := SanitizeText(err.Error()); clean != err.Error() {
				err = errors.New(clean)
			}
		}
	}()
	target := input.Target
	// Even SELECT can invoke a function that changes the database.
	db, life, engine, err := s.databaseTargetSession(workspaceID, target.ConnectionID, target.Database, true)
	if err != nil {
		return result, err
	}
	if engine != DatabasePostgres && !(isMySQLDatabase(engine) && input.Action == "run" && target.Kind == "FUNCTION") {
		return result, errors.New("此数据库不支持该函数或存储过程操作")
	}
	if target.Database == "" || (target.Kind != "FUNCTION" && target.Kind != "PROCEDURE") {
		return result, errors.New("请选择目标数据库及函数类型")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stop := context.AfterFunc(life, cancel)
	defer stop()
	if life.Err() != nil {
		return result, context.Canceled
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer func() {
		// A routine can set session variables or acquire session-scoped locks.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}()
	var options sql.TxOptions
	if input.Action == "edit" || input.Action == "drop" {
		// A concurrent drop/recreate must not turn a signature match into a
		// change to a new OID. Verify the original row against this snapshot.
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := conn.BeginTx(ctx, &options)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	result, err = executeDatabaseRoutine(ctx, tx, engine, input)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DatabaseQueryResult{}, fmt.Errorf("提交失败，请核对执行状态后再重试：%w", err)
	}
	result.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

func executeDatabaseRoutine(ctx context.Context, tx *sql.Tx, engine string, input DatabaseRoutineAction) (DatabaseQueryResult, error) {
	var empty DatabaseQueryResult
	target := input.Target
	name := quoteDatabaseIdentifier(engine, target.Schema) + "." + quoteDatabaseIdentifier(engine, target.RawName)
	statement := strings.TrimSpace(input.DDL)
	var version string
	if input.Action == "create" {
		// CREATE never replaces an existing overload. Do not allow PostgreSQL
		// to silently truncate the name to a different object.
		if target.OID != "" || target.Schema == "" || target.RawName == "" || len(target.Schema) > 63 || len(target.RawName) > 63 ||
			!strings.HasPrefix(statement, "CREATE "+target.Kind+" "+name+"(") {
			return empty, errors.New("请使用当前目录下的新建模板，检查名称和类型")
		}
	} else {
		var path string
		if engine == DatabasePostgres && input.Action != "drop" {
			if err := tx.QueryRowContext(ctx, "SHOW search_path").Scan(&path); err != nil {
				return empty, err
			}
		}
		d, err := readDatabaseRoutine(ctx, tx, engine, target)
		if err != nil {
			return empty, err
		}
		if (input.Action != "run" || input.OriginalDDL != "") && (d.DDL == "" || d.DDL != input.OriginalDDL) {
			return empty, errors.New("定义已变更，请刷新后重试")
		}
		if input.Action != "run" && d.Extension != "" {
			return empty, errors.New("扩展管理的对象不能单独修改或删除")
		}
		// readDatabaseRoutine qualifies custom types under pg_catalog.
		// Restore the caller's search path for execution and body validation.
		restorePath := func() error {
			if engine != DatabasePostgres {
				return nil
			}
			_, err := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path', $1, true)", path)
			return err
		}
		switch input.Action {
		case "run":
			if err := restorePath(); err != nil {
				return empty, err
			}
			call, args, err := databaseRoutineCall(engine, target.Kind, name, d, input.Values)
			if err != nil {
				return empty, err
			}
			return collectDatabaseRows(ctx, databaseDefaultPageSize, true, tx.QueryContext, call, args...)
		case "drop":
			statement = "DROP " + target.Kind + " " + name + "(" + d.IdentityArguments + ") RESTRICT"
		case "edit":
			// Compare the entire signature, including defaults. Parsing up to
			// the first ')' would misidentify nested expressions or quoted names.
			var signature string
			if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.format('%I.%I(%s)',n.nspname,p.proname,
				pg_catalog.pg_get_function_arguments(p.oid)), p.xmin::text FROM pg_catalog.pg_proc p
				JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE p.oid=$1::text::oid`, target.OID).Scan(&signature, &version); err != nil {
				return empty, err
			}
			header := "CREATE OR REPLACE " + target.Kind + " " + signature
			if !strings.HasPrefix(d.DDL, header) || !strings.HasPrefix(statement, header) {
				return empty, errors.New("编辑时请保留原名称与参数签名，新重载请使用新建")
			}
			if err := restorePath(); err != nil {
				return empty, err
			}
		default:
			return empty, errors.New("未知函数操作")
		}
	}
	if len(statement) > databaseMaxSQLBytes || strings.ContainsRune(statement, 0) {
		return empty, errors.New("定义不能包含空字符或超过 1 MiB")
	}
	// Use PostgreSQL's single-statement parser so semicolons inside the
	// definition are accepted but a second command can never run.
	stmt, err := tx.PrepareContext(ctx, statement)
	if err != nil {
		return empty, err
	}
	defer stmt.Close()
	if _, err := stmt.ExecContext(ctx); err != nil {
		return empty, err
	}
	if input.Action != "create" {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT p.xmin::text FROM pg_catalog.pg_proc p
			WHERE p.oid=$1::text::oid`, target.OID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if input.Action == "edit" && (current == "" || current == version) || input.Action == "drop" && current != "" {
			return empty, errors.New("目标对象已变化，操作已撤销，请刷新后重试")
		}
	}
	return empty, nil
}

func databaseRoutineCall(engine, kind, name string, detail DatabaseRoutineDetail, values []*string) (string, []any, error) {
	if detail.Window {
		return "", nil, errors.New("窗口函数需要使用 OVER 子句")
	}
	var placeholders []string
	var args []any
	size := 0
	for _, p := range detail.Parameters {
		if isMySQLDatabase(engine) && p.Mode != "IN" {
			return "", nil, errors.New("仅支持带 IN 参数的函数")
		}
		switch p.Mode {
		case "TABLE":
			continue
		case "OUT":
			if kind == "PROCEDURE" {
				placeholders = append(placeholders, "NULL::"+p.Type)
			}
			continue
		case "IN", "INOUT", "VARIADIC":
		default:
			return "", nil, errors.New("不支持的参数模式")
		}
		if len(args) >= len(values) {
			return "", nil, errors.New("缺少输入参数")
		}
		value := values[len(args)]
		if value != nil {
			size += len(*value)
			if size > databaseMaxSQLBytes {
				return "", nil, errors.New("输入参数超过 1 MiB")
			}
			args = append(args, *value)
		} else {
			args = append(args, nil)
		}
		placeholder := dbPlaceholder(engine, len(args))
		if engine == DatabasePostgres {
			// Bind text, then cast using only types deparsed by the server.
			// In particular an explicit NULL still selects the chosen overload.
			placeholder += "::pg_catalog.text::" + p.Type
			if p.Mode == "VARIADIC" {
				placeholder = "VARIADIC " + placeholder
			}
		}
		placeholders = append(placeholders, placeholder)
	}
	if len(args) != len(values) {
		return "", nil, errors.New("输入参数数量不匹配")
	}
	call := name + "(" + strings.Join(placeholders, ", ") + ")"
	if kind == "PROCEDURE" {
		return "CALL " + call, args, nil
	}
	if engine == DatabasePostgres {
		return fmt.Sprintf("SELECT * FROM %s LIMIT %d", call, databaseDefaultPageSize+1), args, nil
	}
	return "SELECT " + call, args, nil
}
