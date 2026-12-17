package service

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func listExtendedDatabaseCatalog(ctx context.Context, tx databaseReader, engine string, input DatabaseCatalogInput) (DatabaseCatalog, error) {
	result := DatabaseCatalog{Databases: []string{}, Schemas: []string{}, Tables: []DatabaseCatalogTable{}}
	if engine == DatabaseSQLite {
		result.Database, result.Schema = "main", "main"
		result.Databases, result.Schemas = []string{"main"}, []string{"main"}
		tables, err := databaseTables(ctx, tx, `SELECT ?, name, CASE type WHEN 'table' THEN 'BASE TABLE' ELSE 'VIEW' END
			FROM main.sqlite_schema WHERE type IN ('table','view') AND substr(name,1,7) <> 'sqlite_' ORDER BY name`, "main")
		result.Tables = tables
		return result, err
	}
	var err error
	if err := tx.QueryRowContext(ctx, "SELECT DB_NAME()").Scan(&result.Database); err != nil {
		return result, err
	}
	result.Databases, err = databaseNames(ctx, tx, "SELECT name FROM sys.databases WHERE state=0 AND HAS_DBACCESS(name)=1 ORDER BY name")
	if err != nil {
		return result, err
	}
	result.Schemas, err = databaseNames(ctx, tx, "SELECT TABLE_SCHEMA FROM INFORMATION_SCHEMA.TABLES UNION SELECT ROUTINE_SCHEMA FROM INFORMATION_SCHEMA.ROUTINES ORDER BY TABLE_SCHEMA")
	if err != nil {
		return result, err
	}
	result.Schema = input.Schema
	if result.Schema == "" {
		result.Schema = "dbo"
	}
	result.Tables, err = databaseTables(ctx, tx, `SELECT TABLE_SCHEMA,TABLE_NAME,TABLE_TYPE
		FROM INFORMATION_SCHEMA.TABLES WHERE (@p2=1 OR TABLE_SCHEMA=@p1) ORDER BY TABLE_NAME,TABLE_SCHEMA`, result.Schema, input.AllSchemas)
	return result, err
}

func extendedDatabaseLayout(ctx context.Context, tx databaseReader, engine, schema, table string) ([]DatabaseColumn, []DatabaseIndex, error) {
	columnsQuery := `SELECT name,type,"notnull"=0 AND pk=0,dflt_value FROM pragma_table_xinfo(?,?) WHERE hidden<>1 ORDER BY cid`
	columnArgs := []any{table, schema}
	indexQuery := `SELECT l.name,x.name,l."unique",l.origin='pk', l.partial=0 AND x.cid>=0,
		COALESCE((SELECT sql FROM main.sqlite_schema WHERE name=l.name),'') FROM pragma_index_list(?,?) l
		JOIN pragma_index_xinfo(l.name,?) x ON x.key=1 ORDER BY l.name,x.seqno`
	indexArgs := []any{table, schema, schema}
	if engine == DatabaseSQLServer {
		columnsQuery = `SELECT COLUMN_NAME,DATA_TYPE + CASE
			WHEN DATA_TYPE IN ('nvarchar','varchar','nchar','char','varbinary','binary') AND CHARACTER_MAXIMUM_LENGTH = -1 THEN '(max)'
			WHEN DATA_TYPE IN ('nvarchar','varchar','nchar','char','varbinary','binary') THEN '(' + CONVERT(varchar, CHARACTER_MAXIMUM_LENGTH) + ')'
			WHEN DATA_TYPE IN ('decimal','numeric') THEN '(' + CONVERT(varchar, NUMERIC_PRECISION) + ',' + CONVERT(varchar, NUMERIC_SCALE)+')'
			ELSE '' END, CASE IS_NULLABLE WHEN 'YES' THEN 1 ELSE 0 END,COLUMN_DEFAULT
			FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA=@p1 AND TABLE_NAME=@p2 ORDER BY ORDINAL_POSITION`
		columnArgs = []any{schema, table}
		indexQuery = `SELECT i.name,c.name,i.is_unique,i.is_primary_key,
			CASE WHEN i.has_filter=0 AND i.is_disabled=0 THEN 1 ELSE 0 END,i.type_desc
			FROM sys.indexes i JOIN sys.objects o ON o.object_id=i.object_id JOIN sys.schemas s ON s.schema_id=o.schema_id
			JOIN sys.index_columns j ON j.object_id=i.object_id AND j.index_id=i.index_id AND j.key_ordinal>0
			JOIN sys.columns c ON c.object_id=j.object_id AND c.column_id=j.column_id
			WHERE s.name=@p1 AND o.name=@p2 ORDER BY i.name,j.key_ordinal`
		indexArgs = []any{schema, table}
	}
	if engine == DatabaseSQLite && schema != "main" {
		return nil, nil, fmt.Errorf("SQLite 只支持 main Schema")
	}
	rows, err := tx.QueryContext(ctx, columnsQuery, columnArgs...)
	if err != nil {
		return nil, nil, err
	}
	columns := []DatabaseColumn{}
	for rows.Next() {
		var column DatabaseColumn
		if err := rows.Scan(&column.Name, &column.Type, &column.Nullable, &column.Default); err != nil {
			rows.Close()
			return nil, nil, err
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	if len(columns) == 0 {
		return nil, nil, fmt.Errorf("找不到表、视图或其列")
	}
	rows, err = tx.QueryContext(ctx, indexQuery, indexArgs...)
	if err != nil {
		return nil, nil, err
	}
	indexes := []DatabaseIndex{}
	for rows.Next() {
		var index DatabaseIndex
		var column sql.NullString
		if err := rows.Scan(&index.Name, &column, &index.Unique, &index.Primary, &index.orderable, &index.Definition); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if len(indexes) == 0 || indexes[len(indexes)-1].Name != index.Name {
			indexes = append(indexes, index)
		}
		last := &indexes[len(indexes)-1]
		last.orderable = last.orderable && index.orderable && column.Valid
		if column.Valid {
			last.Columns = append(last.Columns, column.String)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	if engine == DatabaseSQLite {
		primary, err := sqliteDatabasePrimary(ctx, tx, table)
		if err != nil {
			return nil, nil, err
		}
		if len(primary) > 0 {
			indexes = append(indexes, DatabaseIndex{Name: "PRIMARY", Columns: primary, Primary: true, Unique: true, orderable: true})
		}
	}
	return columns, indexes, nil
}

func sqliteDatabasePrimary(ctx context.Context, tx databaseReader, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?,'main') WHERE pk>0 ORDER BY pk`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func extendedDatabaseConstraints(ctx context.Context, tx databaseReader, engine, schema, table string) ([]DatabaseConstraint, error) {
	if engine == DatabaseSQLite {
		rows, err := tx.QueryContext(ctx, `SELECT id,"table","from","to",on_update,on_delete FROM pragma_foreign_key_list(?,?) ORDER BY id,seq`, table, schema)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		constraints := []DatabaseConstraint{}
		for rows.Next() {
			var id int
			var target, from, update, deleteRule string
			var to sql.NullString
			if err := rows.Scan(&id, &target, &from, &to, &update, &deleteRule); err != nil {
				return nil, err
			}
			name := fmt.Sprintf("fk_%d", id)
			part := fmt.Sprintf("%s → %s.%s · ON UPDATE %s · ON DELETE %s", from, target, to.String, update, deleteRule)
			if len(constraints) > 0 && constraints[len(constraints)-1].Name == name {
				constraints[len(constraints)-1].Definition += "; " + part
			} else {
				constraints = append(constraints, DatabaseConstraint{Name: name, Kind: "FOREIGN KEY", Definition: part})
			}
		}
		return constraints, rows.Err()
	}
	rows, err := tx.QueryContext(ctx, `SELECT tc.CONSTRAINT_NAME,tc.CONSTRAINT_TYPE,COALESCE(cc.CHECK_CLAUSE,'')
		FROM INFORMATION_SCHEMA.TABLE_CONSTRAINTS tc LEFT JOIN INFORMATION_SCHEMA.CHECK_CONSTRAINTS cc
		ON cc.CONSTRAINT_SCHEMA=tc.CONSTRAINT_SCHEMA AND cc.CONSTRAINT_NAME=tc.CONSTRAINT_NAME
		WHERE tc.TABLE_SCHEMA=@p1 AND tc.TABLE_NAME=@p2 ORDER BY tc.CONSTRAINT_NAME`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	constraints := []DatabaseConstraint{}
	for rows.Next() {
		var item DatabaseConstraint
		if err := rows.Scan(&item.Name, &item.Kind, &item.Definition); err != nil {
			return nil, err
		}
		item.Definition = strings.TrimSpace(item.Definition)
		constraints = append(constraints, item)
	}
	return constraints, rows.Err()
}
