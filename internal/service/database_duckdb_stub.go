//go:build !cgo || (!darwin && !linux && !windows) || (!amd64 && !arm64) || (windows && arm64)

package service

import (
	"database/sql"
	"fmt"
)

func openDuckDBDatabase(string) (*sql.DB, error) {
	return nil, fmt.Errorf("当前构建未包含 DuckDB 原生库")
}
