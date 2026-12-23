package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const postgresViewColumns = `SELECT c.oid::text, c.relname, pg_catalog.pg_get_userbyid(c.relowner),
 COALESCE(sp.spcname,''), COALESCE(o.fillfactor,''), COALESCE(c.relacl::text,''),
 COALESCE(pg_catalog.obj_description(c.oid,'pg_class'),''), c.relispopulated,
 CASE WHEN o.invoker THEN 'INVOKER' ELSE 'DEFINER' END`

const postgresViewRelations = ` FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 LEFT JOIN pg_catalog.pg_tablespace sp ON sp.oid=c.reltablespace
 LEFT JOIN LATERAL (
  SELECT max(option_value) FILTER (WHERE option_name='fillfactor') AS fillfactor,
   bool_or(option_value::boolean) FILTER (WHERE option_name='security_invoker') AS invoker,
   bool_or(option_value::boolean) FILTER (WHERE option_name='security_barrier') AS barrier,
   max(option_value) FILTER (WHERE option_name='check_option') AS check_option,
   string_agg(pg_catalog.format('%I=%L',option_name,option_value),', ' ORDER BY option_name) AS options
  FROM pg_catalog.pg_options_to_table(c.reloptions)
 ) o ON true
 WHERE n.nspname=$1 AND c.relkind=CASE WHEN $2::text='VIEW' THEN 'v'::"char" ELSE 'm'::"char" END
 AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
 AND (pg_catalog.has_table_privilege(c.oid,'SELECT') OR pg_catalog.has_any_column_privilege(c.oid,'SELECT'))`

func postgresViewFields(view *DatabaseView) []any {
	return []any{&view.OID, &view.Name, &view.Owner, &view.Tablespace, &view.Fillfactor, &view.ACL, &view.Comment, &view.Populated, &view.Security}
}

func listPostgresViews(ctx context.Context, tx databaseReader, target DatabaseViewInput) ([]DatabaseView, error) {
	rows, err := tx.QueryContext(ctx, postgresViewColumns+postgresViewRelations+" ORDER BY c.relname", target.Schema, target.Kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := []DatabaseView{}
	for rows.Next() {
		v := DatabaseView{Kind: target.Kind, Schema: target.Schema}
		if err = rows.Scan(postgresViewFields(&v)...); err != nil {
			return nil, err
		}
		if target.Kind == materializedView {
			v.Security = ""
		}
		views = append(views, v)
	}
	return views, rows.Err()
}

type postgresViewState struct {
	view   DatabaseView
	detail DatabaseViewDetail
}

func postgresViewName(target DatabaseViewInput) string {
	return quoteDatabaseIdentifier(DatabasePostgres, target.Schema) + "." + quoteDatabaseIdentifier(DatabasePostgres, target.Name)
}

func readPostgresView(ctx context.Context, tx databaseReader, target DatabaseViewInput) (postgresViewState, error) {
	state := postgresViewState{view: DatabaseView{Kind: target.Kind, Schema: target.Schema}}
	v, d := &state.view, &state.detail
	var options, version string
	fields := append(postgresViewFields(v), &version, &d.Definition, &d.Extension, &d.Concurrent, &d.SecurityBarrier, &d.CheckOption, &options)
	err := tx.QueryRowContext(ctx, postgresViewColumns+`,
  c.xmin::text, pg_catalog.pg_get_viewdef(c.oid,false),
  COALESCE((SELECT e.extname FROM pg_catalog.pg_depend dep JOIN pg_catalog.pg_extension e ON e.oid=dep.refobjid
    WHERE dep.classid='pg_catalog.pg_class'::regclass AND dep.objid=c.oid AND dep.refclassid='pg_catalog.pg_extension'::regclass AND dep.deptype='e'),''),
  c.relkind='m' AND c.relispopulated AND EXISTS (
   SELECT 1 FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class idx ON idx.oid=i.indexrelid
   JOIN pg_catalog.pg_am am ON am.oid=idx.relam
   WHERE i.indrelid=c.oid AND am.amname='btree' AND i.indisunique AND i.indimmediate AND i.indisvalid
    AND i.indpred IS NULL AND i.indexprs IS NULL AND i.indnatts>0 AND 0 < ALL(i.indkey)),
  COALESCE(o.barrier,false), upper(COALESCE(o.check_option,'')), COALESCE(o.options,'')
 `+postgresViewRelations+" AND c.relname=$3", target.Schema, target.Kind, target.Name).Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) {
		return state, errors.New("视图不存在或无权访问，请刷新列表")
	}
	if err != nil {
		return state, err
	}
	d.Rules = []string{}
	if target.Kind == ordinaryView {
		rows, err := tx.QueryContext(ctx, `SELECT pg_catalog.pg_get_ruledef(oid,false) FROM pg_catalog.pg_rewrite
   WHERE ev_class=$1::text::oid AND rulename<>'_RETURN' ORDER BY rulename`, v.OID)
		if err != nil {
			return state, err
		}
		defer rows.Close()
		for rows.Next() {
			var rule string
			if err = rows.Scan(&rule); err != nil {
				return state, err
			}
			d.Rules = append(d.Rules, rule)
		}
		if err = rows.Err(); err != nil {
			return state, err
		}
	}
	d.Definition = strings.TrimSuffix(strings.TrimSpace(d.Definition), ";")
	name := postgresViewName(target)
	d.DDL = "CREATE " + target.Kind + " " + name
	if options != "" {
		d.DDL += " WITH (" + options + ")"
	}
	if v.Tablespace != "" {
		d.DDL += " TABLESPACE " + quoteDatabaseIdentifier(DatabasePostgres, v.Tablespace)
	}
	d.DDL += " AS\n" + d.Definition
	if target.Kind == materializedView {
		d.DDL += postgresWithData(v.Populated)
	}
	d.DDL += ";"
	if v.Comment != "" {
		d.DDL += "\n" + postgresViewComment(target, v.Comment) + ";"
	}
	if target.Kind == materializedView {
		v.Security = ""
	}
	d.View = v
	d.Version = designHash(version, *d)
	return state, nil
}

func postgresWithData(populated bool) string {
	if populated {
		return "\nWITH DATA"
	}
	return "\nWITH NO DATA"
}

func postgresViewComment(target DatabaseViewInput, value string) string {
	literal := "NULL"
	if value != "" {
		literal = "E'" + strings.NewReplacer("\\", "\\\\", "'", "''").Replace(value) + "'"
	}
	return "COMMENT ON " + target.Kind + " " + postgresViewName(target) + " IS " + literal
}

func postgresViewStatements(input DatabaseViewChange, state postgresViewState, backslash bool) ([]string, error) {
	t, v, d := input.Target, state.view, state.detail
	name := postgresViewName(t)
	mat := t.Kind == materializedView
	switch input.Action {
	case "refresh":
		if !mat {
			return nil, errors.New("仅物化视图支持刷新数据")
		}
		prefix := "REFRESH MATERIALIZED VIEW "
		if input.Concurrent {
			if !input.WithData || !d.Concurrent {
				return nil, errors.New("并发刷新需要已填充数据和不含条件或表达式的唯一索引")
			}
			prefix += "CONCURRENTLY "
		}
		return []string{prefix + name + postgresWithData(input.WithData)}, nil
	case "drop":
		return []string{"DROP " + t.Kind + " " + name + " RESTRICT"}, nil
	case "comment":
		return []string{postgresViewComment(t, input.Comment)}, nil
	case "create", "edit":
	default:
		return nil, errors.New("未知视图操作")
	}
	if mat && input.Fillfactor != "" {
		value, err := strconv.Atoi(input.Fillfactor)
		if err != nil || value < 10 || value > 100 || strconv.Itoa(value) != input.Fillfactor {
			return nil, errors.New("填充因子必须是 10 到 100 的整数")
		}
	}
	statements := []string{}
	if mat && input.Action == "edit" {
		if input.Definition != "" && input.Definition != d.Definition {
			return nil, errors.New("不能直接替换物化视图查询，请另建物化视图")
		}
		if input.Fillfactor != v.Fillfactor {
			clause := "RESET (fillfactor)"
			if input.Fillfactor != "" {
				clause = "SET (fillfactor=" + input.Fillfactor + ")"
			}
			statements = append(statements, "ALTER MATERIALIZED VIEW "+name+" "+clause)
		}
	} else {
		definition, err := databaseViewQuery(input.Definition, DatabasePostgres, "", backslash)
		if err != nil {
			return nil, err
		}
		prefix := "CREATE "
		if input.Action == "edit" {
			prefix += "OR REPLACE "
		}
		prefix += t.Kind + " " + name
		var options []string
		if mat {
			if input.Fillfactor != "" {
				options = append(options, "fillfactor="+input.Fillfactor)
			}
		} else {
			if input.SecurityBarrier {
				options = append(options, "security_barrier=true")
			}
			if v.Security == "INVOKER" {
				options = append(options, "security_invoker=true")
			}
			switch input.CheckOption {
			case "", "NONE":
			case "LOCAL", "CASCADED":
				options = append(options, "check_option="+strings.ToLower(input.CheckOption))
			default:
				return nil, errors.New("视图检查选项无效")
			}
		}
		if len(options) > 0 {
			prefix += " WITH (" + strings.Join(options, ", ") + ")"
		}
		// Parenthesize the query so a trailing line comment cannot swallow the
		// closing delimiter or the materialization mode.
		stmt := prefix + " AS (\n" + definition + "\n)"
		if mat {
			stmt += postgresWithData(input.WithData)
		}
		statements = append(statements, stmt)
	}
	if input.Comment != v.Comment {
		statements = append(statements, postgresViewComment(t, input.Comment))
	}
	if len(statements) == 0 {
		return nil, errors.New("没有需要保存的修改")
	}
	return statements, nil
}

func changePostgresView(ctx context.Context, conn *sql.Conn, input DatabaseViewChange, apply bool, scope string) (DatabaseViewPlan, error) {
	var plan DatabaseViewPlan
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: !apply})
	if err != nil {
		return plan, err
	}
	defer tx.Rollback()
	t := input.Target
	var state postgresViewState
	var mode, namespace string
	if err = tx.QueryRowContext(ctx, `SELECT current_setting('standard_conforming_strings'),oid::text
  FROM pg_catalog.pg_namespace WHERE nspname=$1`, t.Schema).Scan(&mode, &namespace); err != nil {
		return plan, err
	}
	if input.Action != "create" {
		if apply {
			// Parse without reading rows. PostgreSQL retains the relation lock until
			// commit, even for unpopulated materialized views.
			pin, err := tx.PrepareContext(ctx, "SELECT 1 FROM "+postgresViewName(t)+" LIMIT 0")
			if err != nil {
				return plan, err
			}
			defer pin.Close()
		}
		state, err = readPostgresView(ctx, tx, t)
		if err != nil {
			return plan, err
		}
		if state.detail.Version != input.Version {
			return plan, errors.New("视图已变化，请刷新后重新预览")
		}
		if state.detail.Extension != "" && input.Action != "refresh" {
			return plan, errors.New("扩展管理的视图不能单独修改或删除")
		}
	}
	statements, err := postgresViewStatements(input, state, mode == "off")
	if err != nil {
		return plan, err
	}
	plan.SQL = strings.Join(statements, ";\n") + ";"
	provided := input.Token
	input.Token = ""
	plan.Token = designHash(scope, namespace, mode, input, plan.SQL)
	if apply && provided != plan.Token {
		return DatabaseViewPlan{}, errors.New("目标或视图操作已变化，请重新预览")
	}
	for _, statement := range statements {
		// Always ask the server's single-statement parser, even during preview.
		prepared, err := tx.PrepareContext(ctx, statement)
		if err != nil {
			return DatabaseViewPlan{}, err
		}
		defer prepared.Close()
		if apply {
			if _, err = prepared.ExecContext(ctx); err != nil {
				return DatabaseViewPlan{}, err
			}
		}
	}
	if apply {
		if err = tx.Commit(); err != nil {
			return DatabaseViewPlan{}, fmt.Errorf("提交失败，请核对执行状态后再重试：%w", err)
		}
	}
	return plan, nil
}
