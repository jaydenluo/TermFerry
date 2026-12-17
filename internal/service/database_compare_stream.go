package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"strings"
)

func startDatabaseCompareStream(ctx context.Context, tx *sql.Tx, endpoint DatabaseCompareEndpoint, engine string, keys, columns []DatabaseCompareMapping, metadata map[string]databaseCompareColumnMeta, filter *DatabaseCompareFilter, target bool) (*databaseCompareStream, error) {
	statement, args := databaseCompareScanSQL(endpoint, engine, keys, columns, metadata, filter, target)
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		_ = rows.Close()
		return nil, err
	}
	stream := &databaseCompareStream{
		rows: rows, keyCount: len(keys), valueCount: len(columns),
		values: make([]sql.RawBytes, len(types)), slots: make([]any, len(types)), types: make([]string, len(types)),
		collated: make([]bool, len(keys)),
	}
	for i, key := range keys {
		name := key.Source
		if target {
			name = key.Target
		}
		stream.collated[i] = engine == DatabaseMySQL && metadata[name].collation != ""
	}
	for i, columnType := range types {
		stream.slots[i] = &stream.values[i]
		stream.types[i] = strings.ToUpper(columnType.DatabaseTypeName())
	}
	return stream, nil
}

func databaseCompareScanSQL(endpoint DatabaseCompareEndpoint, engine string, keys, columns []DatabaseCompareMapping, metadata map[string]databaseCompareColumnMeta, filter *DatabaseCompareFilter, target bool) (string, []any) {
	quote := func(value string) string { return quoteDatabaseIdentifier(engine, value) }
	columnName := func(mapping DatabaseCompareMapping) string {
		if target {
			return mapping.Target
		}
		return mapping.Source
	}
	order := make([]string, len(keys))
	project := make([]string, 0, 2*len(keys)+len(columns))
	for i, key := range keys {
		name := columnName(key)
		order[i] = databaseCompareKeyOrder(engine, quote(name), metadata[name])
		project = append(project, order[i])
	}
	for _, key := range keys {
		project = append(project, quote(columnName(key)))
	}
	for _, column := range columns {
		if name := columnName(column); name != "" {
			project = append(project, quote(name))
		}
	}
	statement := "SELECT " + strings.Join(project, ", ") + " FROM " + quote(endpoint.Schema) + "." + quote(endpoint.Table)
	var args []any
	if filter != nil {
		name := columnName(DatabaseCompareMapping{Source: filter.Source, Target: filter.Target})
		if filter.IsNull {
			statement += " WHERE " + quote(name) + " IS NULL"
		} else {
			conversion := "TEXT"
			if engine == DatabaseMySQL {
				conversion = "CHAR"
			}
			statement += " WHERE CAST(" + quote(name) + " AS " + conversion + ") = " + dbPlaceholder(engine, 1)
			args = []any{filter.Value}
		}
	}
	for i := range order {
		if engine == DatabasePostgres {
			order[i] += " NULLS FIRST"
		}
	}
	return statement + " ORDER BY " + strings.Join(order, ", "), args
}

func databaseCompareKeyOrder(engine, column string, metadata databaseCompareColumnMeta) string {
	if engine == DatabaseMySQL {
		value := "CAST(" + column + " AS BINARY)"
		if metadata.collation != "" {
			if metadata.padSpace {
				column = "RTRIM(" + column + ")"
			}
			value = "WEIGHT_STRING(" + column + ")"
		}
		return "CAST(CONCAT('1', HEX(" + value + ")) AS BINARY)"
	}
	if metadata.dataType == "numeric" {
		column = "pg_catalog.trim_scale(" + column + ")"
	}
	return "('1' || pg_catalog.encode(pg_catalog.convert_to(CAST(" + column + " AS TEXT), 'UTF8'), 'hex')) COLLATE \"C\""
}

func databaseCompareValueHash(value []byte) [32]byte {
	return sha256.Sum256(value)
}
