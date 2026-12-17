package service

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"modernc.org/sqlite"
)

func isMySQLDatabase(engine string) bool {
	return engine == DatabaseMySQL || engine == DatabaseMariaDB
}

func sqliteDatabaseURI(path, mode string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)"}).String()
}

func openSQLiteDatabase(path string) (*sql.DB, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("请选择存在的 SQLite 数据库文件")
	}
	pool, err := sql.Open("sqlite", sqliteDatabaseURI(path, "ro"))
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(4)
	pool.SetMaxIdleConns(1)
	return pool, nil
}

func authorizeSQLiteQueryConnection(conn *sql.Conn) error {
	return conn.Raw(func(raw any) error {
		register, ok := raw.(sqlite.AuthorizerRegisterer)
		if !ok {
			return fmt.Errorf("SQLite 无法建立只读查询")
		}
		return register.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, _, function, _, _ string) sqlite.AuthorizerReturnCode {
			switch action {
			case sqlite.AuthFunction:
				if strings.EqualFold(function, "load_extension") {
					return sqlite.AuthorizerDeny
				}
				return sqlite.AuthorizerOK
			case sqlite.AuthSelect, sqlite.AuthRead, sqlite.AuthTransaction, sqlite.AuthRecursive:
				return sqlite.AuthorizerOK
			default:
				return sqlite.AuthorizerDeny
			}
		})
	})
}

type sqlServerSSHDialer func(context.Context, string, string) (net.Conn, error)

func (dial sqlServerSSHDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return dial(ctx, network, address)
}

func (sqlServerSSHDialer) HostName() string { return "termferry.invalid" }

func openSQLServerDatabase(profile DatabaseProfile, password string, tlsConfig *tls.Config, dial sqlServerSSHDialer) *sql.DB {
	encryption := msdsn.Encryption(msdsn.EncryptionRequired)
	if tlsConfig == nil {
		encryption = msdsn.EncryptionDisabled
	}
	params := msdsn.Config{
		Host: "termferry.invalid", Port: uint64(profile.Port), Protocols: []string{"tcp"},
		User: profile.Username, Password: password, Database: profile.Database,
		Encryption: encryption, TLSConfig: tlsConfig, HostInCertificateProvided: profile.TLSServerName != "",
		AppName: "TermFerry", DialTimeout: databaseConnectTimeout, ReadOnlyIntent: true,
	}
	connector := mssql.NewConnectorConfig(params)
	connector.Dialer = dial
	return sql.OpenDB(connector)
}
