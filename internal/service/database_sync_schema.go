package service

import (
	"context"
	"database/sql"
	"strings"
)

func databaseSyncTableIdentity(ctx context.Context, tx *sql.Tx, engine string, endpoint DatabaseCompareEndpoint) (string, error) {
	query := `SELECT pg_catalog.concat_ws(':',d.oid,c.oid,pg_catalog.pg_postmaster_start_time()::text)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_catalog.pg_database d ON d.datname=pg_catalog.current_database()
		WHERE n.nspname=$1 AND c.relname=$2`
	if engine == DatabaseMySQL {
		query = `SELECT CONCAT(@@server_uuid, ':', HEX(TABLE_SCHEMA), ':', HEX(TABLE_NAME), ':created=', COALESCE(UNIX_TIMESTAMP(CREATE_TIME),0))
			FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=?`
	}
	var identity string
	err := tx.QueryRowContext(ctx, query, endpoint.Schema, endpoint.Table).Scan(&identity)
	return identity, err
}

func databaseSyncPreviewDDL(engine string, endpoint DatabaseCompareEndpoint, source, target databaseCompareLayout) []string {
	changes := databaseSyncColumnChanges(engine, endpoint, source, target)
	commands := make([]string, 0, len(changes))
	for _, change := range changes {
		commands = append(commands, change.SQL)
	}
	return commands
}

func databaseSyncAddColumnType(engine string, metadata databaseCompareColumnMeta) bool {
	if metadata.generated {
		return false
	}
	if engine == DatabasePostgres {
		if metadata.collation != "" && metadata.collation != "pg_catalog.default" {
			return false
		}
		switch metadata.dataType {
		case "bool", "int2", "int4", "int8", "float4", "float8", "numeric", "varchar", "bpchar",
			"text", "bytea", "uuid", "json", "jsonb", "date", "time", "timetz", "timestamp", "timestamptz":
			return true
		}
		return false
	}
	switch strings.ToLower(metadata.dataType) {
	case "tinyint", "smallint", "mediumint", "int", "bigint", "float", "double", "decimal",
		"char", "varchar", "text", "tinytext", "mediumtext", "longtext", "binary", "varbinary",
		"blob", "tinyblob", "mediumblob", "longblob", "date", "time", "datetime", "timestamp", "json":
		return true
	}
	return false
}
