//go:build cgo && ((darwin && (amd64 || arm64)) || (linux && (amd64 || arm64)) || (windows && amd64))

package service

import (
	"database/sql"
	"fmt"
	"os"
	"strings"

	_ "github.com/duckdb/duckdb-go/v2"
)

func openDuckDBDatabase(path string) (*sql.DB, error) {
	if strings.ContainsAny(path, "?\x00") {
		return nil, fmt.Errorf("DuckDB 文件路径包含不受支持的字符")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("请选择存在的 DuckDB 数据库文件")
	}
	db, err := sql.Open("duckdb", path+"?access_mode=READ_ONLY&enable_external_access=false")
	if err != nil {
		return nil, fmt.Errorf("无法打开 DuckDB 文件: %w", err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
