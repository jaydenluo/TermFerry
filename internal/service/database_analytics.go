package service

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	go_ora "github.com/sijms/go-ora/v2"
)

func openClickHouseDatabase(profile DatabaseProfile, password string, tlsConfig *tls.Config, dial sqlServerSSHDialer) *sql.DB {
	return clickhouse.OpenDB(&clickhouse.Options{
		Protocol: clickhouse.HTTP, TLS: tlsConfig, Addr: []string{"termferry.invalid:8123"},
		Auth:        clickhouse.Auth{Database: profile.Database, Username: profile.Username, Password: password},
		DialContext: func(ctx context.Context, address string) (net.Conn, error) { return dial(ctx, "tcp", address) },
		Settings:    clickhouse.Settings{"readonly": 1},
		DialTimeout: databaseConnectTimeout,
		TransportFunc: func(tr *http.Transport) (http.RoundTripper, error) {
			tr.Proxy = nil
			return tr, nil
		},
	})
}

func openOracleDatabase(profile DatabaseProfile, password string, tlsConfig *tls.Config, dial sqlServerSSHDialer) *sql.DB {
	options := map[string]string{"CONNECTION TIMEOUT": "10"}
	if tlsConfig != nil {
		options["SSL"] = "enable"
		if tlsConfig.InsecureSkipVerify {
			options["SSL VERIFY"] = "false"
		}
	}
	dsn := go_ora.BuildUrl("termferry.invalid", profile.Port, profile.Database, profile.Username, password, options)
	connector := go_ora.NewConnector(dsn).(*go_ora.OracleConnector)
	connector.Dialer(dial)
	if tlsConfig != nil {
		connector.WithTLSConfig(tlsConfig)
	}
	return sql.OpenDB(connector)
}

type databaseReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

func databaseAnalyticsEngine(engine string) bool {
	return engine == DatabaseDuckDB || engine == DatabaseClickHouse || engine == DatabaseOracle || engine == DatabaseStarRocks
}

func listAnalyticsCatalog(ctx context.Context, db databaseReader, engine string, input DatabaseCatalogInput) (DatabaseCatalog, error) {
	result := DatabaseCatalog{Databases: []string{}, Schemas: []string{}, Tables: []DatabaseCatalogTable{}}
	var databaseQuery, namesQuery, tableQuery string
	switch engine {
	case DatabaseDuckDB:
		databaseQuery = "SELECT current_database()"
		namesQuery = "SELECT schema_name FROM information_schema.schemata WHERE catalog_name=current_database() ORDER BY schema_name"
		tableQuery = "SELECT table_schema,table_name,table_type FROM information_schema.tables WHERE table_catalog=current_database() AND table_schema=? ORDER BY table_name"
		result.Schema = stringDefault(input.Schema, "main")
	case DatabaseClickHouse:
		databaseQuery = "SELECT currentDatabase()"
		namesQuery = "SELECT name FROM system.databases ORDER BY name"
		tableQuery = "SELECT database,name,if(engine='View','VIEW','BASE TABLE') FROM system.tables WHERE database=? ORDER BY name"
	case DatabaseStarRocks:
		databaseQuery = "SELECT COALESCE(DATABASE(),'')"
		namesQuery = "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME"
		tableQuery = "SELECT TABLE_SCHEMA,TABLE_NAME,TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME"
	case DatabaseOracle:
		databaseQuery = "SELECT SYS_CONTEXT('USERENV','SERVICE_NAME') FROM dual"
		namesQuery = "SELECT DISTINCT owner FROM all_objects WHERE object_type IN ('TABLE','VIEW','FUNCTION','PROCEDURE') ORDER BY 1"
		tableQuery = "SELECT owner,object_name,CASE object_type WHEN 'TABLE' THEN 'BASE TABLE' ELSE 'VIEW' END FROM all_objects WHERE owner=:1 AND object_type IN ('TABLE','VIEW') ORDER BY object_name"
		result.Schema = input.Schema
		if result.Schema == "" {
			if err := db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','CURRENT_SCHEMA') FROM dual").Scan(&result.Schema); err != nil {
				return result, err
			}
		}
	}
	if err := db.QueryRowContext(ctx, databaseQuery).Scan(&result.Database); err != nil {
		return result, err
	}
	names, err := databaseNames(ctx, db, namesQuery)
	if err != nil {
		return result, err
	}
	switch engine {
	case DatabaseOracle, DatabaseDuckDB:
		result.Databases, result.Schemas = []string{result.Database}, names
	default:
		result.Databases = names
		result.Schema = stringDefault(input.Schema, result.Database)
	}
	if result.Schema == "" {
		return result, nil
	}
	result.Tables, err = databaseTables(ctx, db, tableQuery, result.Schema)
	return result, err
}

func stringDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func readAnalyticsTableLayout(ctx context.Context, db databaseReader, engine string, input DatabaseTableInput) (DatabaseTableStructure, string, error) {
	result := DatabaseTableStructure{Columns: []DatabaseColumn{}, Indexes: []DatabaseIndex{}, Constraints: []DatabaseConstraint{}}
	if strings.TrimSpace(input.Table) == "" {
		return result, "", fmt.Errorf("请选择表或视图")
	}
	schema := input.Schema
	if schema == "" {
		statement := ""
		switch engine {
		case DatabaseDuckDB:
			schema = "main"
		case DatabaseStarRocks:
			statement = "SELECT COALESCE(DATABASE(),'')"
		case DatabaseClickHouse:
			statement = "SELECT currentDatabase()"
		case DatabaseOracle:
			statement = "SELECT SYS_CONTEXT('USERENV','CURRENT_SCHEMA') FROM dual"
		}
		if statement != "" {
			if err := db.QueryRowContext(ctx, statement).Scan(&schema); err != nil {
				return result, "", err
			}
		}
	}
	var query string
	switch engine {
	case DatabaseDuckDB:
		query = "SELECT column_name,data_type,is_nullable='YES',column_default FROM information_schema.columns WHERE table_catalog=current_database() AND table_schema=? AND table_name=? ORDER BY ordinal_position"
	case DatabaseStarRocks:
		query = "SELECT COLUMN_NAME,COLUMN_TYPE,IS_NULLABLE='YES',COLUMN_DEFAULT FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=? ORDER BY ORDINAL_POSITION"
	case DatabaseClickHouse:
		query = "SELECT name,type,position(upper(type), 'NULLABLE(')>0,nullIf(default_expression,'') FROM system.columns WHERE database=? AND table=? ORDER BY position"
	case DatabaseOracle:
		query = "SELECT column_name,data_type,CASE nullable WHEN 'Y' THEN 1 ELSE 0 END, data_default FROM all_tab_columns WHERE owner=:1 AND table_name=:2 ORDER BY column_id"
	}
	rows, err := db.QueryContext(ctx, query, schema, input.Table)
	if err != nil {
		return result, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var column DatabaseColumn
		if err := rows.Scan(&column.Name, &column.Type, &column.Nullable, &column.Default); err != nil {
			return result, "", err
		}
		result.Columns = append(result.Columns, column)
	}
	if err := rows.Err(); err != nil {
		return result, "", err
	}
	if len(result.Columns) == 0 {
		return result, "", fmt.Errorf("找不到表、视图或其列")
	}
	return result, schema, nil
}
