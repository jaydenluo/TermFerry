//go:build component_duckdb

package main

import (
	"database/sql"

	_ "github.com/duckdb/duckdb-go/v2"
	"termferry/internal/dbcomponent"
)

func openDatabase(config dbcomponent.Config) (*sql.DB, error) {
	db, err := sql.Open("duckdb", config.Path+"?access_mode=READ_ONLY&enable_external_access=false&autoload_known_extensions=false&autoinstall_known_extensions=false")
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}
