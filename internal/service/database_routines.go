package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// DatabaseRoutine holds only list metadata. Source and DDL are read on demand.
type DatabaseRoutine struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	RawName    string `json:"rawName"`
	OID        string `json:"oid"`
	Owner      string `json:"owner"`
	Arguments  string `json:"arguments"`
	ResultType string `json:"resultType"`
	Language   string `json:"language"`
	Volatility string `json:"volatility"`
	Security   string `json:"security"`
}

type DatabaseRoutineInput struct {
	ConnectionID string `json:"connectionId"`
	Database     string `json:"database"`
	Schema       string `json:"schema"`
	Kind         string `json:"kind"`
	RawName      string `json:"rawName"`
	OID          string `json:"oid"`
}

type DatabaseRoutineParameter struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Mode string `json:"mode"`
}

type DatabaseRoutineDetail struct {
	DDL               string                     `json:"ddl"`
	Body              string                     `json:"body"`
	ObjectFile        string                     `json:"objectFile"`
	Comment           string                     `json:"comment"`
	IdentityArguments string                     `json:"identityArguments"`
	Extension         string                     `json:"extension"`
	Cost              string                     `json:"cost"`
	Rows              string                     `json:"rows"`
	Strict            bool                       `json:"strict"`
	ReturnsSet        bool                       `json:"returnsSet"`
	Window            bool                       `json:"window"`
	Parameters        []DatabaseRoutineParameter `json:"parameters"`
}

func (s *Service) GetDatabaseRoutine(ctx context.Context, workspaceID string, input DatabaseRoutineInput) (DatabaseRoutineDetail, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (DatabaseRoutineDetail, error) {
		return readDatabaseRoutine(ctx, tx, engine, input)
	})
}

func listDatabaseRoutines(ctx context.Context, tx databaseReader, engine, schema string) ([]DatabaseRoutine, error) {
	var query string
	switch {
	case engine == DatabasePostgres:
		return listPostgresRoutines(ctx, tx, schema)
	case isMySQLDatabase(engine):
		return listMySQLRoutines(ctx, tx, schema)
	case engine == DatabaseOracle:
		query = `SELECT owner, object_name, object_type FROM all_objects
			WHERE owner=:1 AND object_type IN ('FUNCTION','PROCEDURE') ORDER BY object_name`
	case engine == DatabaseSQLServer:
		query = `SELECT ROUTINE_SCHEMA, ROUTINE_NAME, ROUTINE_TYPE FROM INFORMATION_SCHEMA.ROUTINES
			WHERE ROUTINE_SCHEMA = @p1 ORDER BY ROUTINE_NAME`
	default:
		return nil, nil
	}
	objects, err := databaseTables(ctx, tx, query, schema)
	if err != nil {
		return nil, err
	}
	routines := make([]DatabaseRoutine, len(objects))
	for i, obj := range objects {
		routines[i] = DatabaseRoutine{Schema: obj.Schema, RawName: obj.Name, Name: obj.Name, Kind: obj.Kind}
	}
	return routines, nil
}

func readDatabaseRoutine(ctx context.Context, tx databaseReader, engine string, input DatabaseRoutineInput) (DatabaseRoutineDetail, error) {
	if input.Schema == "" || input.RawName == "" || strings.ContainsRune(input.Schema, 0) || strings.ContainsRune(input.RawName, 0) ||
		(input.Kind != "FUNCTION" && input.Kind != "PROCEDURE") {
		return DatabaseRoutineDetail{}, errors.New("函数或存储过程标识无效")
	}
	var detail DatabaseRoutineDetail
	var err error
	switch {
	case engine == DatabasePostgres:
		detail, err = readPostgresRoutine(ctx, tx, input)
	case isMySQLDatabase(engine):
		if input.Schema != input.Database {
			return DatabaseRoutineDetail{}, errors.New("请选择当前数据库中的函数或存储过程")
		}
		detail, err = readMySQLRoutine(ctx, tx, engine, input)
	default:
		return DatabaseRoutineDetail{}, errors.New("此连接不支持读取函数或存储过程定义")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return DatabaseRoutineDetail{}, errors.New("函数或存储过程不存在，或没有访问权限，请刷新列表")
	}
	return detail, err
}

const postgresRoutineFilter = ` FROM pg_catalog.pg_proc p
	JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
	JOIN pg_catalog.pg_language l ON l.oid=p.prolang
	WHERE n.nspname=$1 AND p.prokind IN ('p','f','w')
	AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
	AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')`

func listPostgresRoutines(ctx context.Context, tx databaseReader, schema string) ([]DatabaseRoutine, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.oid::text, p.proname, CASE p.prokind WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END,
		pg_catalog.pg_get_userbyid(p.proowner), pg_catalog.pg_get_function_identity_arguments(p.oid),
		COALESCE(pg_catalog.pg_get_function_result(p.oid),''), l.lanname,
		CASE p.provolatile WHEN 'i' THEN 'IMMUTABLE' WHEN 's' THEN 'STABLE' ELSE 'VOLATILE' END,
		CASE WHEN p.prosecdef THEN 'DEFINER' ELSE 'INVOKER' END`+postgresRoutineFilter+` ORDER BY 2,5`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var routines []DatabaseRoutine
	for rows.Next() {
		r := DatabaseRoutine{Schema: schema}
		if err := rows.Scan(&r.OID, &r.RawName, &r.Kind, &r.Owner, &r.Arguments, &r.ResultType, &r.Language, &r.Volatility, &r.Security); err != nil {
			return nil, err
		}
		r.Name = r.RawName + "(" + r.Arguments + ")"
		routines = append(routines, r)
	}
	return routines, rows.Err()
}

func readPostgresRoutine(ctx context.Context, tx databaseReader, input DatabaseRoutineInput) (DatabaseRoutineDetail, error) {
	var d DatabaseRoutineDetail
	oid, err := strconv.ParseUint(input.OID, 10, 32)
	if err != nil || oid == 0 {
		return d, errors.New("函数或存储过程 OID 无效")
	}
	// Deparse DDL and types outside the user's search_path. Qualifying user
	// types keeps overload selection correct when the editor changes schema.
	var path string
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.set_config('search_path', 'pg_catalog', true)").Scan(&path); err != nil {
		return d, err
	}
	var parameters []byte
	err = tx.QueryRowContext(ctx, `SELECT pg_catalog.pg_get_functiondef(p.oid), p.prosrc, COALESCE(p.probin,''),
		COALESCE(pg_catalog.obj_description(p.oid,'pg_proc'),''), pg_catalog.pg_get_function_identity_arguments(p.oid),
		COALESCE((SELECT e.extname FROM pg_catalog.pg_depend dep JOIN pg_catalog.pg_extension e ON e.oid=dep.refobjid
			WHERE dep.classid='pg_proc'::regclass AND dep.objid=p.oid AND dep.refclassid='pg_extension'::regclass AND dep.deptype='e'),''),
		p.procost::text, p.prorows::text, p.proisstrict, p.proretset, p.prokind='w',
		COALESCE((SELECT json_agg(json_build_object('name',COALESCE(p.proargnames[a.i],''),
			'type',format_type(a.typ,NULL),'mode',CASE p.proargmodes[a.i] WHEN 'o' THEN 'OUT' WHEN 'b' THEN 'INOUT'
				WHEN 'v' THEN 'VARIADIC' WHEN 't' THEN 'TABLE' ELSE 'IN' END) ORDER BY a.i)
			FROM unnest(COALESCE(p.proallargtypes,p.proargtypes::oid[])) WITH ORDINALITY AS a(typ,i)), '[]')
		`+postgresRoutineFilter+` AND p.oid=$2 AND p.proname=$3 AND (p.prokind='p')=$4`,
		input.Schema, uint32(oid), input.RawName, input.Kind == "PROCEDURE").Scan(
		&d.DDL, &d.Body, &d.ObjectFile, &d.Comment, &d.IdentityArguments, &d.Extension,
		&d.Cost, &d.Rows, &d.Strict, &d.ReturnsSet, &d.Window, &parameters)
	if err != nil {
		return DatabaseRoutineDetail{}, err
	}
	if err := json.Unmarshal(parameters, &d.Parameters); err != nil {
		return DatabaseRoutineDetail{}, err
	}
	return d, nil
}

// Joining on both name and kind distinguishes a function from a same-named
// procedure. Collect parameters in Go to avoid GROUP_CONCAT truncating signatures.
const mysqlRoutineJoin = ` FROM information_schema.ROUTINES r LEFT JOIN information_schema.PARAMETERS p
	ON p.SPECIFIC_SCHEMA=r.ROUTINE_SCHEMA AND p.SPECIFIC_NAME=r.SPECIFIC_NAME
	AND p.ROUTINE_TYPE=r.ROUTINE_TYPE AND p.ORDINAL_POSITION>0 WHERE r.ROUTINE_SCHEMA=?`

func listMySQLRoutines(ctx context.Context, tx databaseReader, schema string) ([]DatabaseRoutine, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.ROUTINE_NAME, r.ROUTINE_TYPE, r.DEFINER, COALESCE(r.DTD_IDENTIFIER,''),
		r.ROUTINE_BODY, r.SECURITY_TYPE, COALESCE(p.PARAMETER_MODE,'IN'), COALESCE(p.DTD_IDENTIFIER,'')`+
		mysqlRoutineJoin+` ORDER BY r.ROUTINE_NAME,r.ROUTINE_TYPE,p.ORDINAL_POSITION`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var routines []DatabaseRoutine
	for rows.Next() {
		r := DatabaseRoutine{Schema: schema}
		var mode, typ string
		if err := rows.Scan(&r.RawName, &r.Kind, &r.Owner, &r.ResultType, &r.Language, &r.Security, &mode, &typ); err != nil {
			return nil, err
		}
		if len(routines) == 0 || r.RawName != routines[len(routines)-1].RawName || r.Kind != routines[len(routines)-1].Kind {
			routines = append(routines, r)
		}
		if typ != "" {
			last := &routines[len(routines)-1]
			if last.Arguments != "" {
				last.Arguments += ", "
			}
			if mode != "IN" {
				last.Arguments += mode + " "
			}
			last.Arguments += typ
		}
	}
	for i, r := range routines {
		routines[i].Name = r.RawName + "(" + r.Arguments + ")"
	}
	return routines, rows.Err()
}

func readMySQLRoutine(ctx context.Context, tx databaseReader, engine string, input DatabaseRoutineInput) (DatabaseRoutineDetail, error) {
	var d DatabaseRoutineDetail
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(ROUTINE_DEFINITION,''),COALESCE(ROUTINE_COMMENT,'')
		FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA=? AND ROUTINE_NAME=? AND ROUTINE_TYPE=?`,
		input.Schema, input.RawName, input.Kind).Scan(&d.Body, &d.Comment); err != nil {
		return d, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(PARAMETER_NAME,''), DTD_IDENTIFIER, COALESCE(PARAMETER_MODE,'IN')
		FROM information_schema.PARAMETERS WHERE SPECIFIC_SCHEMA=? AND SPECIFIC_NAME=? AND ROUTINE_TYPE=?
		AND ORDINAL_POSITION>0 ORDER BY ORDINAL_POSITION`, input.Schema, input.RawName, input.Kind)
	if err != nil {
		return DatabaseRoutineDetail{}, err
	}
	defer rows.Close()
	d.Parameters = []DatabaseRoutineParameter{}
	for rows.Next() {
		var p DatabaseRoutineParameter
		if err := rows.Scan(&p.Name, &p.Type, &p.Mode); err != nil {
			return DatabaseRoutineDetail{}, err
		}
		d.Parameters = append(d.Parameters, p)
	}
	if err := rows.Err(); err != nil {
		return DatabaseRoutineDetail{}, err
	}
	// Kind is validated before dispatch; identifiers cannot be bound in SHOW.
	qualified := quoteDatabaseIdentifier(engine, input.Schema) + "." + quoteDatabaseIdentifier(engine, input.RawName)
	var ddl sql.NullString
	if err := tx.QueryRowContext(ctx, "SHOW CREATE "+input.Kind+" "+qualified).Scan(new(any), new(any), &ddl, new(any), new(any), new(any)); err != nil {
		return DatabaseRoutineDetail{}, err
	}
	d.DDL = ddl.String
	return d, nil
}
