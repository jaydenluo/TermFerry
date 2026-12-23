package service

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

func listMySQLViews(ctx context.Context, tx databaseReader, engine string, input DatabaseViewInput) ([]DatabaseView, error) {
	if input.Schema != input.Database {
		return nil, errors.New("请选择当前数据库中的视图")
	}
	rows, err := tx.QueryContext(ctx, `SELECT TABLE_SCHEMA,TABLE_NAME,DEFINER,SECURITY_TYPE
		FROM information_schema.VIEWS WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME`, input.Schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DatabaseView{}
	for rows.Next() {
		v := DatabaseView{Kind: ordinaryView, Populated: true}
		if err := rows.Scan(&v.Schema, &v.Name, &v.Owner, &v.Security); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func mysqlViewName(engine string, t DatabaseViewInput) string {
	return quoteDatabaseIdentifier(engine, t.Schema) + "." + quoteDatabaseIdentifier(engine, t.Name)
}

func readMySQLView(ctx context.Context, tx databaseReader, engine string, input DatabaseViewInput) (DatabaseViewDetail, error) {
	var d DatabaseViewDetail
	if input.Schema != input.Database {
		return d, errors.New("请选择当前数据库中的视图")
	}
	var name, charset, collation string
	if err := tx.QueryRowContext(ctx, "SHOW CREATE VIEW "+mysqlViewName(engine, input)).Scan(&name, &d.DDL, &charset, &collation); err != nil {
		return d, err
	}
	d.View = &DatabaseView{Schema: input.Schema, Name: name, Kind: ordinaryView, Populated: true}
	err := tx.QueryRowContext(ctx, `SELECT VIEW_DEFINITION,CHECK_OPTION,DEFINER,SECURITY_TYPE FROM information_schema.VIEWS
		WHERE TABLE_SCHEMA=? AND TABLE_NAME=?`, input.Schema, name).Scan(&d.Definition, &d.CheckOption, &d.View.Owner, &d.View.Security)
	if err != nil {
		return DatabaseViewDetail{}, err
	}
	if d.CheckOption == "NONE" {
		d.CheckOption = ""
	}
	d.Rules = []string{}
	d.Version = designHash(input, d.DDL, d.Definition, d.CheckOption, charset, collation)
	return d, nil
}

// Only reuse server-rendered options, never the view name or SELECT body.
// Quoted accounts can contain escaped identifiers and even the @ character.
const mysqlViewAccount = "(?:`(?:[^`]|``)*`|\"(?:[^\"]|\"\")*\")"

var mysqlViewOptions = regexp.MustCompile("(?i)^CREATE (ALGORITHM=(?:UNDEFINED|MERGE|TEMPTABLE) DEFINER=" + mysqlViewAccount + "@" + mysqlViewAccount + " SQL SECURITY (?:DEFINER|INVOKER)) VIEW ")

func changeMySQLView(ctx context.Context, conn *sql.Conn, engine string, input DatabaseViewChange, apply bool, scope string) (DatabaseViewPlan, error) {
	var plan DatabaseViewPlan
	t := input.Target
	if t.Schema != t.Database {
		return plan, errors.New("请选择当前数据库中的视图")
	}
	if input.Comment != "" || input.SecurityBarrier || input.Fillfactor != "" || input.Concurrent {
		return plan, errors.New("此连接不支持该视图选项")
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
		return plan, err
	}
	var d DatabaseViewDetail
	if input.Action != "create" {
		var err error
		d, err = readMySQLView(ctx, conn, engine, t)
		if err != nil {
			return plan, err
		}
		if d.Version != input.Version {
			return plan, errors.New("视图已变化，请刷新后重新预览")
		}
	}
	name := mysqlViewName(engine, t)
	switch input.Action {
	case "create", "edit":
		query, err := databaseViewQuery(input.Definition, engine, mode, false)
		if err != nil {
			return plan, err
		}
		if err := validateDatabaseReadSQL(query, engine, mode); err != nil {
			return plan, err
		}
		prefix := "CREATE"
		if input.Action == "edit" {
			options := mysqlViewOptions.FindStringSubmatch(d.DDL)
			if options == nil {
				return plan, errors.New("无法保留原视图的算法和定义者，已停止修改")
			}
			prefix = "ALTER " + options[1]
		}
		plan.SQL = prefix + " VIEW " + name + " AS\n" + query + "\n"
		switch input.CheckOption {
		case "", "NONE":
		case "LOCAL", "CASCADED":
			plan.SQL += "WITH " + input.CheckOption + " CHECK OPTION"
		default:
			return DatabaseViewPlan{}, errors.New("视图检查选项无效")
		}
	case "drop":
		plan.SQL = "DROP VIEW " + name
	default:
		return plan, errors.New("未知视图操作")
	}
	plan.SQL += ";"
	token := input.Token
	input.Token = ""
	plan.Token = designHash(scope, mode, input, plan.SQL)
	if !apply {
		return plan, nil
	}
	if token != plan.Token {
		return DatabaseViewPlan{}, errors.New("目标或视图操作已变化，请重新预览")
	}
	// MySQL 5.7 and 8.0 reject ALTER VIEW in the prepared statement protocol.
	// The application connection also disables CLIENT_MULTI_STATEMENTS.
	_, err := conn.ExecContext(ctx, plan.SQL)
	return plan, err
}
