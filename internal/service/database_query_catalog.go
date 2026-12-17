package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func listDatabaseCatalog(ctx context.Context, tx databaseReader, engine string, input DatabaseCatalogInput) (DatabaseCatalog, error) {
	catalog, err := listDatabaseRelations(ctx, tx, engine, input)
	if err != nil || !input.IncludeRoutines || catalog.Schema == "" {
		return catalog, err
	}
	// Keep routines separate from relations used by preview, comparison and backup.
	var query string
	switch {
	case isMySQLDatabase(engine):
		query = `SELECT ROUTINE_SCHEMA, ROUTINE_NAME, ROUTINE_TYPE FROM information_schema.ROUTINES
            WHERE ROUTINE_SCHEMA = ? ORDER BY ROUTINE_NAME`
	case engine == DatabaseOracle:
		query = `SELECT owner, object_name, object_type FROM all_objects
            WHERE owner=:1 AND object_type IN ('FUNCTION','PROCEDURE') ORDER BY object_name`
	case engine == DatabaseSQLServer:
		query = `SELECT ROUTINE_SCHEMA, ROUTINE_NAME, ROUTINE_TYPE FROM INFORMATION_SCHEMA.ROUTINES
            WHERE ROUTINE_SCHEMA = @p1 ORDER BY ROUTINE_NAME`
	case engine == DatabasePostgres:
		query = `SELECT n.nspname, p.proname || '(' || pg_catalog.pg_get_function_identity_arguments(p.oid) || ')',
            CASE p.prokind WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END
            FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace
            WHERE n.nspname=$1 AND p.prokind IN ('p','f','w') AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')
            ORDER BY 2`
	default:
		return catalog, nil
	}
	catalog.Routines, err = databaseTables(ctx, tx, query, catalog.Schema)
	return catalog, err
}

func listDatabaseRelations(ctx context.Context, tx databaseReader, engine string, input DatabaseCatalogInput) (DatabaseCatalog, error) {
	if databaseAnalyticsEngine(engine) {
		return listAnalyticsCatalog(ctx, tx, engine, input)
	}
	if engine == DatabaseSQLite || engine == DatabaseSQLServer {
		return listExtendedDatabaseCatalog(ctx, tx, engine, input)
	}
	result := DatabaseCatalog{Schemas: []string{}, Tables: []DatabaseCatalogTable{}}
	if isMySQLDatabase(engine) {
		databases, err := databaseNames(ctx, tx, "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME")
		if err != nil {
			return result, err
		}
		result.Databases = databases
		result.Database, err = databaseTableSchema(ctx, tx, engine, DatabaseTableInput{Database: input.Database, Schema: input.Schema})
		if err != nil || result.Database == "" {
			return result, err
		}
		result.Schema = result.Database
		result.Tables, err = databaseTables(ctx, tx, `SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME`, result.Schema)
		return result, err
	}

	var err error
	result.Databases, err = databaseNames(ctx, tx, `SELECT datname FROM pg_catalog.pg_database
		WHERE datallowconn AND NOT datistemplate AND pg_catalog.has_database_privilege(oid, 'CONNECT') ORDER BY datname`)
	if err != nil {
		return result, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT pg_catalog.current_database()").Scan(&result.Database); err != nil {
		return result, err
	}
	result.Schemas, err = databaseNames(ctx, tx, `SELECT nspname FROM pg_catalog.pg_namespace
		WHERE nspname NOT IN ('pg_catalog', 'information_schema') AND left(nspname, 3) <> 'pg_'
		  AND pg_catalog.has_schema_privilege(oid, 'USAGE') ORDER BY nspname`)
	if err != nil || len(result.Schemas) == 0 {
		return result, err
	}
	result.Schema = input.Schema
	if result.Schema == "" {
		result.Schema = result.Schemas[0]
		if slices.Contains(result.Schemas, "public") {
			result.Schema = "public"
		}
	}
	schemaFilter := "n.nspname = $1"
	schemaArgument := any(result.Schema)
	if input.AllSchemas {
		schemaFilter = "n.nspname = ANY($1::text[])"
		schemaArgument = result.Schemas
	}
	result.Tables, err = databaseTables(ctx, tx, `SELECT n.nspname, c.relname,
		CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'f' THEN 'FOREIGN TABLE' ELSE 'BASE TABLE' END
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE `+schemaFilter+` AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
		  AND (pg_catalog.has_table_privilege(c.oid, 'SELECT') OR pg_catalog.has_any_column_privilege(c.oid, 'SELECT'))
		ORDER BY c.relname, n.nspname`, schemaArgument)
	return result, err
}

func databaseNames(ctx context.Context, tx databaseReader, statement string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, statement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func databaseTables(ctx context.Context, tx databaseReader, statement string, args ...any) ([]DatabaseCatalogTable, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := []DatabaseCatalogTable{}
	for rows.Next() {
		var table DatabaseCatalogTable
		if err := rows.Scan(&table.Schema, &table.Name, &table.Kind); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func databaseTableSchema(ctx context.Context, tx databaseReader, engine string, input DatabaseTableInput) (string, error) {
	if input.Schema != "" {
		return input.Schema, nil
	}
	if engine == DatabaseSQLite {
		return "main", nil
	}
	if engine == DatabaseSQLServer {
		return "dbo", nil
	}
	statement := "SELECT pg_catalog.current_schema()"
	if isMySQLDatabase(engine) {
		if input.Database != "" {
			return input.Database, nil
		}
		statement = "SELECT DATABASE()"
	}
	var schema sql.NullString
	err := tx.QueryRowContext(ctx, statement).Scan(&schema)
	return schema.String, err
}

func readDatabaseTableStructure(ctx context.Context, tx databaseReader, engine string, input DatabaseTableInput) (DatabaseTableStructure, error) {
	result, schema, err := readDatabaseTableLayout(ctx, tx, engine, input)
	if err != nil {
		return result, err
	}
	if databaseAnalyticsEngine(engine) {
		return result, nil
	}
	result.Constraints, err = databaseConstraints(ctx, tx, engine, schema, input.Table)
	return result, err
}

func readDatabaseTableLayout(ctx context.Context, tx databaseReader, engine string, input DatabaseTableInput) (DatabaseTableStructure, string, error) {
	if databaseAnalyticsEngine(engine) {
		return readAnalyticsTableLayout(ctx, tx, engine, input)
	}
	result := DatabaseTableStructure{Columns: []DatabaseColumn{}, Indexes: []DatabaseIndex{}, Constraints: []DatabaseConstraint{}}
	if strings.TrimSpace(input.Table) == "" {
		return result, "", errors.New("请选择表或视图")
	}
	schema, err := databaseTableSchema(ctx, tx, engine, input)
	if err != nil {
		return result, "", err
	}
	if schema == "" {
		return result, "", errors.New("请选择数据库或 Schema")
	}
	if engine == DatabaseSQLite || engine == DatabaseSQLServer {
		result.Columns, result.Indexes, err = extendedDatabaseLayout(ctx, tx, engine, schema, input.Table)
		return result, schema, err
	}
	result.Columns, err = databaseColumns(ctx, tx, engine, schema, input.Table)
	if err != nil {
		return result, "", err
	}
	if len(result.Columns) == 0 {
		return result, "", errors.New("找不到表、视图或其列")
	}
	result.Indexes, err = databaseIndexes(ctx, tx, engine, schema, input.Table)
	return result, schema, err
}

func databaseColumns(ctx context.Context, tx databaseReader, engine, schema, table string) ([]DatabaseColumn, error) {
	statement := `SELECT a.attname, pg_catalog.format_type(a.atttypid, a.atttypmod), NOT a.attnotnull,
		pg_catalog.pg_get_expr(d.adbin, d.adrelid),
		(a.attidentity <> '' OR pg_catalog.pg_get_serial_sequence(quote_ident(n.nspname) || '.' || quote_ident(c.relname), a.attname) IS NOT NULL),
		COALESCE(to_jsonb(a)->>'attgenerated', '') <> ''
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND a.attnum > 0 AND NOT a.attisdropped
		  AND pg_catalog.has_schema_privilege(n.oid, 'USAGE') AND pg_catalog.has_column_privilege(c.oid, a.attnum, 'SELECT')
		ORDER BY a.attnum`
	if isMySQLDatabase(engine) {
		statement = `SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE = 'YES', COLUMN_DEFAULT,
			EXTRA LIKE '%auto_increment%', GENERATION_EXPRESSION IS NOT NULL AND GENERATION_EXPRESSION <> ''
			FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`
	}
	rows, err := tx.QueryContext(ctx, statement, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := []DatabaseColumn{}
	for rows.Next() {
		var column DatabaseColumn
		if err := rows.Scan(&column.Name, &column.Type, &column.Nullable, &column.Default, &column.AutoIncrement, &column.Generated); err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	return columns, rows.Err()
}

func databaseIndexes(ctx context.Context, tx databaseReader, engine, schema, table string) ([]DatabaseIndex, error) {
	statement := `SELECT index_table.relname, idx.indisunique, idx.indisprimary, pg_catalog.pg_get_indexdef(idx.indexrelid),
		COALESCE(a.attname, pg_catalog.pg_get_indexdef(idx.indexrelid, idx_column.ord::int, true)),
		a.attname IS NOT NULL AND idx.indpred IS NULL AND idx.indisvalid AND idx.indimmediate AND idx_column.ord <= idx.indnkeyatts,
		idx_column.ord <= idx.indnkeyatts, '', 0, ''
		FROM pg_catalog.pg_index idx JOIN pg_catalog.pg_class c ON c.oid = idx.indrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_class index_table ON index_table.oid = idx.indexrelid
		CROSS JOIN LATERAL unnest(idx.indkey) WITH ORDINALITY AS idx_column(attnum, ord)
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum = idx_column.attnum
		WHERE n.nspname = $1 AND c.relname = $2 ORDER BY index_table.relname, idx_column.ord`
	if isMySQLDatabase(engine) {
		statement = `SELECT INDEX_NAME, NON_UNIQUE = 0, INDEX_NAME = 'PRIMARY', INDEX_TYPE,
			COALESCE(COLUMN_NAME, EXPRESSION), COLUMN_NAME IS NOT NULL AND SUB_PART IS NULL, true,
			COALESCE(COLLATION,''), COALESCE(SUB_PART,0), IS_VISIBLE
			FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY INDEX_NAME, SEQ_IN_INDEX`
		if engine == DatabaseMariaDB {
			statement = `SELECT INDEX_NAME, NON_UNIQUE = 0, INDEX_NAME = 'PRIMARY', INDEX_TYPE,
				COALESCE(COLUMN_NAME,''), COLUMN_NAME IS NOT NULL AND SUB_PART IS NULL, true,
				COALESCE(COLLATION,''), COALESCE(SUB_PART,0), CASE WHEN IGNORED='YES' THEN 'NO' ELSE 'YES' END
				FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY INDEX_NAME, SEQ_IN_INDEX`
		}
	}
	rows, err := tx.QueryContext(ctx, statement, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	indexes := []DatabaseIndex{}
	var parts []string
	for rows.Next() {
		var index DatabaseIndex
		var column, direction, visible string
		var prefixLength int
		var keyColumn bool
		if err := rows.Scan(&index.Name, &index.Unique, &index.Primary, &index.Definition, &column, &index.orderable, &keyColumn, &direction, &prefixLength, &visible); err != nil {
			return nil, err
		}
		if len(indexes) == 0 || indexes[len(indexes)-1].Name != index.Name {
			if len(parts) > 0 {
				indexes[len(indexes)-1].Definition += " (" + strings.Join(parts, ", ") + ")"
			}
			parts = parts[:0]
			index.Columns = []string{}
			if visible == "NO" {
				index.Definition += " INVISIBLE"
			}
			indexes = append(indexes, index)
		}
		if keyColumn {
			last := &indexes[len(indexes)-1]
			last.Columns = append(last.Columns, column)
			last.orderable = last.orderable && index.orderable
		}
		if isMySQLDatabase(engine) {
			part := column
			if prefixLength > 0 {
				part = fmt.Sprintf("%s(%d)", part, prefixLength)
			}
			if direction == "D" {
				part += " DESC"
			}
			parts = append(parts, part)
		}
	}
	if len(parts) > 0 {
		indexes[len(indexes)-1].Definition += " (" + strings.Join(parts, ", ") + ")"
	}
	return indexes, rows.Err()
}

func databaseConstraints(ctx context.Context, tx databaseReader, engine, schema, table string) ([]DatabaseConstraint, error) {
	statement := `SELECT con.conname, CASE con.contype WHEN 'p' THEN 'PRIMARY KEY' WHEN 'u' THEN 'UNIQUE'
			WHEN 'f' THEN 'FOREIGN KEY' WHEN 'c' THEN 'CHECK' WHEN 'x' THEN 'EXCLUSION' ELSE con.contype::text END,
		pg_catalog.pg_get_constraintdef(con.oid, true)
		FROM pg_catalog.pg_constraint con JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2 AND con.contype IN ('p', 'u', 'f', 'c', 'x')
		ORDER BY con.conname`
	if isMySQLDatabase(engine) {
		return mySQLDatabaseConstraints(ctx, tx, schema, table)
	}
	if engine == DatabaseSQLite || engine == DatabaseSQLServer {
		return extendedDatabaseConstraints(ctx, tx, engine, schema, table)
	}
	rows, err := tx.QueryContext(ctx, statement, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	constraints := []DatabaseConstraint{}
	for rows.Next() {
		var constraint DatabaseConstraint
		if err := rows.Scan(&constraint.Name, &constraint.Kind, &constraint.Definition); err != nil {
			return nil, err
		}
		constraints = append(constraints, constraint)
	}
	return constraints, rows.Err()
}

func mySQLDatabaseConstraints(ctx context.Context, tx databaseReader, schema, table string) ([]DatabaseConstraint, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.CONSTRAINT_NAME, c.CONSTRAINT_TYPE, k.COLUMN_NAME,
		k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, cc.CHECK_CLAUSE, rc.UPDATE_RULE, rc.DELETE_RULE
		FROM information_schema.TABLE_CONSTRAINTS c
		LEFT JOIN information_schema.KEY_COLUMN_USAGE k ON k.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		  AND k.TABLE_SCHEMA = c.TABLE_SCHEMA AND k.TABLE_NAME = c.TABLE_NAME AND c.CONSTRAINT_TYPE <> 'CHECK'
		LEFT JOIN information_schema.CHECK_CONSTRAINTS cc ON cc.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA AND cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		  AND c.CONSTRAINT_TYPE = 'CHECK'
		LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc ON rc.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA AND rc.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		  AND rc.TABLE_NAME = c.TABLE_NAME AND c.CONSTRAINT_TYPE = 'FOREIGN KEY'
		WHERE c.TABLE_SCHEMA = ? AND c.TABLE_NAME = ? ORDER BY c.CONSTRAINT_NAME, c.CONSTRAINT_TYPE, k.ORDINAL_POSITION`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type constraintDetails struct {
		constraint                 DatabaseConstraint
		columns, referencedColumns []string
		referencedTable            string
		updateRule, deleteRule     string
	}
	var details []constraintDetails
	quote := func(identifier string) string { return quoteDatabaseIdentifier("mysql", identifier) }
	for rows.Next() {
		var name, kind string
		var column, refSchema, refTable, refColumn, clause, updateRule, deleteRule sql.NullString
		if err := rows.Scan(&name, &kind, &column, &refSchema, &refTable, &refColumn, &clause, &updateRule, &deleteRule); err != nil {
			return nil, err
		}
		if len(details) == 0 || details[len(details)-1].constraint.Name != name || details[len(details)-1].constraint.Kind != kind {
			details = append(details, constraintDetails{
				constraint: DatabaseConstraint{Name: name, Kind: kind, Definition: clause.String},
				updateRule: updateRule.String, deleteRule: deleteRule.String,
			})
		}
		current := &details[len(details)-1]
		if column.Valid {
			current.columns = append(current.columns, quote(column.String))
		}
		if refColumn.Valid {
			current.referencedColumns = append(current.referencedColumns, quote(refColumn.String))
			current.referencedTable = quote(refSchema.String) + "." + quote(refTable.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	constraints := make([]DatabaseConstraint, 0, len(details))
	for _, detail := range details {
		constraint := detail.constraint
		switch constraint.Kind {
		case "CHECK":
			constraint.Definition = "CHECK (" + constraint.Definition + ")"
		case "FOREIGN KEY":
			constraint.Definition = "FOREIGN KEY (" + strings.Join(detail.columns, ", ") + ") REFERENCES " +
				detail.referencedTable + " (" + strings.Join(detail.referencedColumns, ", ") + ")"
			if detail.deleteRule != "" {
				constraint.Definition += " ON DELETE " + detail.deleteRule
			}
			if detail.updateRule != "" {
				constraint.Definition += " ON UPDATE " + detail.updateRule
			}
		default:
			constraint.Definition = constraint.Kind + " (" + strings.Join(detail.columns, ", ") + ")"
		}
		constraints = append(constraints, constraint)
	}
	return constraints, nil
}
