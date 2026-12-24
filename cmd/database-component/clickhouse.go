//go:build component_clickhouse

package main

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"termferry/internal/dbcomponent"
)

func openDatabase(config dbcomponent.Config) (*sql.DB, error) {
	db := clickhouse.OpenDB(&clickhouse.Options{
		Protocol: clickhouse.HTTP, Addr: []string{config.Address},
		Auth:     clickhouse.Auth{Database: config.Database, Username: config.User, Password: config.Password},
		Settings: clickhouse.Settings{"readonly": 1}, DialTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", config.Address)
			if err != nil {
				return nil, err
			}
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.WriteString(conn, config.Token); err != nil {
				_ = conn.Close()
				return nil, err
			}
			_ = conn.SetWriteDeadline(time.Time{})
			return conn, nil
		},
		TransportFunc: func(tr *http.Transport) (http.RoundTripper, error) { tr.Proxy = nil; return tr, nil },
	})
	db.SetMaxOpenConns(1)
	return db, nil
}
