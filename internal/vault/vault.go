// Package vault stores credentials in the application's local data directory.
package vault

import (
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalando/go-keyring"
	_ "modernc.org/sqlite"
)

const (
	Server = "skmanager"
	Model  = "termferry.model-api"
	Codex  = "termferry-codex-api"
	Team   = "termferry.team-identity"
)

type Vault interface {
	Store(account, secret string) error
	Retrieve(account string) (string, error)
	Delete(account string) error
	Has(account string) bool
}

type ErrNotFound struct {
	ServerID string
}

func (e *ErrNotFound) Error() string { return "未找到已保存的本地凭据" }

type Local struct {
	readOnly bool
	db       *sql.DB
	aead     cipher.AEAD
}

// OpenForInspection never creates keys, migrates secrets or queries the system keychain.
func OpenForInspection(dir string) (*Local, error) {
	key, err := os.ReadFile(filepath.Join(dir, "credentials.key"))
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("本地凭据加密密钥无效")
	}
	aead, err := localCipher(key)
	if err != nil {
		return nil, err
	}
	db, err := openCredentialDB(filepath.Join(dir, "credentials.db"), "ro")
	if err != nil {
		return nil, err
	}
	return &Local{db: db, aead: aead, readOnly: true}, nil
}

func openCredentialDB(path, mode string) (*sql.DB, error) {
	// Add a leading slash for Windows drive paths in the SQLite file URI.
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)&_pragma=secure_delete(ON)&_txlock=immediate"}
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(dsn.Path, "/") {
		dsn.Path = "/" + dsn.Path
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func OpenLocal(dir string, existingInstallation bool, database *sql.DB) (*Local, error) {
	path, err := filepath.Abs(filepath.Join(dir, "credentials.db"))
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err = errors.Join(file.Chmod(0o600), file.Close()); err != nil {
		return nil, err
	}
	db, err := openCredentialDB(path, "rwc")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS credentials (
			namespace TEXT NOT NULL, account TEXT NOT NULL, secret TEXT,
			PRIMARY KEY(namespace, account)
		);
		CREATE TABLE IF NOT EXISTS credential_settings (
			id INTEGER PRIMARY KEY CHECK (id = 1), migrate_legacy INTEGER NOT NULL
		);`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec("INSERT OR IGNORE INTO credential_settings VALUES (1, ?)", existingInstallation); err != nil {
		_ = db.Close()
		return nil, err
	}
	aead, err := openEncryption(dir, db, database)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	local := &Local{db: db, aead: aead}
	if err := local.migratePlaintext(db, false); err != nil {
		_ = db.Close()
		return nil, err
	}
	if database != nil {
		if err := local.migratePlaintext(database, true); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return local, nil
}

func (l *Local) Close() error    { return l.db.Close() }
func (l *Local) Available() bool { return l.db.Ping() == nil }

type Credentials struct {
	readOnly  bool
	db        *sql.DB
	namespace string
	aead      cipher.AEAD
}

func (l *Local) Namespace(namespace string) Credentials {
	return Credentials{readOnly: l.readOnly, db: l.db, namespace: namespace, aead: l.aead}
}

func (v Credentials) Store(account, secret string) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("凭据为空，无法保存")
	}
	return v.write(account, seal(v.aead, v.namespace, account, secret))
}

func (v Credentials) write(account string, secret any) error {
	_, err := v.db.Exec(`INSERT INTO credentials(namespace,account,secret) VALUES(?,?,?)
		ON CONFLICT(namespace,account) DO UPDATE SET secret=excluded.secret`, v.namespace, account, secret)
	return err
}

func (v Credentials) Delete(account string) error {
	// Keep a marker so an older copy in the OS store can never be re-imported.
	return v.write(account, nil)
}

func (v Credentials) Has(account string) bool {
	_, err := v.Retrieve(account)
	return err == nil
}

func (v Credentials) Retrieve(account string) (string, error) {
	return v.retrieve(account, account)
}

func (v Credentials) stored(account string) (string, error) {
	var value []byte
	err := v.db.QueryRow("SELECT secret FROM credentials WHERE namespace=? AND account=?", v.namespace, account).Scan(&value)
	if err != nil {
		return "", err
	}
	if value == nil {
		return "", &ErrNotFound{ServerID: account}
	}
	return unseal(v.aead, v.namespace, account, value)
}

func (v Credentials) retrieve(account, legacyAccount string) (string, error) {
	value, err := v.stored(account)
	if v.readOnly && errors.Is(err, sql.ErrNoRows) {
		return "", &ErrNotFound{ServerID: account}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return value, err
	}
	var migrate bool
	if err := v.db.QueryRow("SELECT migrate_legacy FROM credential_settings WHERE id=1").Scan(&migrate); err != nil {
		return "", err
	}
	if !migrate {
		return "", &ErrNotFound{ServerID: account}
	}
	value, err = keyring.Get(v.namespace, legacyAccount)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("读取旧版系统凭据失败: %w", err)
	}
	var secret any
	if err == nil {
		secret = seal(v.aead, v.namespace, account, value)
	}
	// A concurrent save or forget wins over an upgrade read.
	if _, err := v.db.Exec("INSERT OR IGNORE INTO credentials(namespace,account,secret) VALUES(?,?,?)",
		v.namespace, account, secret); err != nil {
		return "", err
	}
	return v.stored(account)
}
