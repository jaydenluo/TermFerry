// Package store 提供基于 SQLite 的本地持久化。
//
// 使用 modernc.org/sqlite（纯 Go 实现），无需 CGO，便于跨平台打包。
package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// DB 包装 *sql.DB 并提供各实体的仓储。
type DB struct {
	sql *sql.DB
}

// Open 打开（或创建）数据库文件，并执行建表迁移。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建数据目录失败: %w", err)
		}
	}
	db, err := openDatabase(path, "rwc")
	if err != nil {
		return nil, err
	}
	if err := db.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	return db, nil
}

// OpenExisting is for the inspection worker. Only the desktop creates or migrates a store.
func OpenExisting(path string) (*DB, error) {
	return openDatabase(path, "rw")
}

func openDatabase(path, mode string) (*DB, error) {
	// _time_format 保证时间以 RFC3339 字符串存储，便于跨时区排查
	dsn := fmt.Sprintf("file:%s?mode=%s&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=secure_delete(ON)&_time_format=sqlite", path, mode)
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// SQLite 单写者模型，限制连接数可避免写冲突
	sdb.SetMaxOpenConns(1)
	if err := sdb.Ping(); err != nil {
		_ = sdb.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	return &DB{sql: sdb}, nil
}

// Close 关闭数据库连接。
func (d *DB) Close() error { return d.sql.Close() }

// SQL 暴露底层句柄，供需要自定义查询的场景使用。
func (d *DB) SQL() *sql.DB { return d.sql }

const schema = `
CREATE TABLE IF NOT EXISTS agent_tasks (
    id TEXT PRIMARY KEY,
    version INTEGER NOT NULL,
    snapshot BLOB NOT NULL,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS agent_tasks_updated_at ON agent_tasks(updated_at);

CREATE TABLE IF NOT EXISTS keys (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    algorithm        TEXT NOT NULL,
    private_key_path TEXT NOT NULL DEFAULT '',
    public_key       TEXT NOT NULL DEFAULT '',
    fingerprint      TEXT NOT NULL DEFAULT '',
    has_passphrase   INTEGER NOT NULL DEFAULT 0,
    options          TEXT NOT NULL DEFAULT '',
    managed          INTEGER NOT NULL DEFAULT 1,
    note             TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS servers (
    id                    TEXT PRIMARY KEY,
    alias                 TEXT NOT NULL UNIQUE,
    host                  TEXT NOT NULL,
    port                  INTEGER NOT NULL DEFAULT 22,
    "user"                TEXT NOT NULL,
    grp                   TEXT NOT NULL DEFAULT '',
    password_login_disabled INTEGER NOT NULL DEFAULT 0,
    password_auth_state   TEXT NOT NULL DEFAULT 'unknown',
    last_verified_at      TEXT,
    last_check_at         TEXT,
    last_check_status     TEXT NOT NULL DEFAULT 'unknown',
    last_check_message    TEXT NOT NULL DEFAULT '',
    host_key_fingerprint  TEXT NOT NULL DEFAULT '',
    note                  TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL,
    connection            TEXT NOT NULL DEFAULT '{}',
    expiry_date           TEXT NOT NULL DEFAULT '',
    updated_at            TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS ai_local_projects (
    server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    project TEXT NOT NULL,
    PRIMARY KEY(server_id, project)
);

CREATE TABLE IF NOT EXISTS server_groups (
    name TEXT PRIMARY KEY NOT NULL CHECK (name <> '')
);

CREATE TABLE IF NOT EXISTS database_profiles (
    id        TEXT PRIMARY KEY,
    server_id TEXT REFERENCES servers(id) ON DELETE CASCADE,
    profile   TEXT NOT NULL,
    password  TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_database_profiles_server ON database_profiles(server_id);

CREATE TABLE IF NOT EXISTS database_sql_library (
    id TEXT PRIMARY KEY,
    profile_id TEXT NOT NULL REFERENCES database_profiles(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK(kind IN ('history', 'favorite')),
    database_name TEXT NOT NULL,
    schema_name TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    sql_text TEXT NOT NULL,
    created_ms INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT '',
    explain INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_database_sql_library_profile
    ON database_sql_library(profile_id, kind, created_ms DESC);


CREATE TABLE IF NOT EXISTS bindings (
    id           TEXT PRIMARY KEY,
    server_id    TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    key_id       TEXT NOT NULL REFERENCES keys(id) ON DELETE CASCADE,
    is_primary   INTEGER NOT NULL DEFAULT 0,
    installed_at TEXT NOT NULL,
    verified_at  TEXT,
    note         TEXT NOT NULL DEFAULT '',
    UNIQUE(server_id, key_id)
);

-- 保证每台服务器至多一把主密钥
CREATE UNIQUE INDEX IF NOT EXISTS idx_bindings_one_primary
    ON bindings(server_id) WHERE is_primary = 1;

CREATE INDEX IF NOT EXISTS idx_bindings_key ON bindings(key_id);

CREATE TABLE IF NOT EXISTS server_users (
    server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    username TEXT NOT NULL,
    role TEXT NOT NULL,
    default_key_id TEXT,
    PRIMARY KEY (server_id, username)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_server_users_default
    ON server_users(server_id) WHERE default_key_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS server_user_keys (
    server_id TEXT NOT NULL,
    username TEXT NOT NULL,
    key_id TEXT NOT NULL REFERENCES keys(id),
    authorized_line TEXT NOT NULL,
    verified INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (server_id, username, key_id),
    FOREIGN KEY (server_id, username) REFERENCES server_users(server_id, username) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_server_user_keys_key ON server_user_keys(key_id);

CREATE TABLE IF NOT EXISTS audit_logs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          TEXT NOT NULL,
    server_id   TEXT NOT NULL DEFAULT '',
    server_name TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL,
    result      TEXT NOT NULL,
    message     TEXT NOT NULL DEFAULT '',
    detail      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_logs(ts DESC);

CREATE TABLE IF NOT EXISTS log_entries (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    ts        TEXT NOT NULL,
    task_id   TEXT NOT NULL DEFAULT '',
    server_id TEXT NOT NULL DEFAULT '',
    server    TEXT NOT NULL DEFAULT '',
    level     TEXT NOT NULL DEFAULT 'info',
    message   TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_log_ts ON log_entries(ts DESC);

CREATE TABLE IF NOT EXISTS ai_usage (
    id INTEGER PRIMARY KEY,
    day TEXT NOT NULL,
    task TEXT NOT NULL,
    model TEXT NOT NULL,
    fallback TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('reserved','measured','estimated','rejected')),
    input INTEGER NOT NULL CHECK(input >= 0),
    output INTEGER NOT NULL CHECK(output >= 0),
    micros INTEGER NOT NULL CHECK(micros >= 0)
);
CREATE INDEX IF NOT EXISTS ai_usage_day ON ai_usage(day);
CREATE INDEX IF NOT EXISTS ai_usage_task ON ai_usage(task);

CREATE TABLE IF NOT EXISTS settings (
    k TEXT PRIMARY KEY,
    v TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS container_samples (
    source       TEXT NOT NULL,
    container_id TEXT NOT NULL,
    ts           INTEGER NOT NULL,
    name         TEXT NOT NULL,
    started      TEXT NOT NULL,
    cpu          REAL NOT NULL,
    memory       INTEGER NOT NULL,
    memory_limit INTEGER NOT NULL,
    net_rx       INTEGER NOT NULL,
    net_tx       INTEGER NOT NULL,
    disk_read    INTEGER NOT NULL,
    disk_write   INTEGER NOT NULL,
    PRIMARY KEY (source, container_id, ts)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS container_samples_retention ON container_samples(ts);

CREATE TABLE IF NOT EXISTS container_sources (
    id       TEXT PRIMARY KEY,
    endpoint TEXT NOT NULL,
    updated  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS container_sources_endpoint ON container_sources(endpoint, updated DESC);
`

func (d *DB) migrate() error {
	if _, err := d.sql.Exec(schema + opsMemorySchema); err != nil {
		return err
	}
	// 兼容旧库：后续新增的列在这里补齐
	if err := d.ensureColumn("keys", "options", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumn("servers", "connection", "TEXT NOT NULL DEFAULT '{}'"); err != nil {
		return err
	}
	if err := d.ensureColumn("servers", "expiry_date", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumn("database_profiles", "password", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	var required int
	if err := d.sql.QueryRow(`SELECT "notnull" FROM pragma_table_info('database_profiles') WHERE name='server_id'`).Scan(&required); err != nil || required == 0 {
		return err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`CREATE TABLE database_profiles_v2 (
			id TEXT PRIMARY KEY,
			server_id TEXT REFERENCES servers(id) ON DELETE CASCADE,
			profile TEXT NOT NULL,
			password TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO database_profiles_v2 SELECT id, server_id, profile, password FROM database_profiles`,
		`DROP TABLE database_profiles`,
		`ALTER TABLE database_profiles_v2 RENAME TO database_profiles`,
		`CREATE INDEX idx_database_profiles_server ON database_profiles(server_id)`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ensureColumn 检查列是否存在，不存在则补上（SQLite 不支持 IF NOT EXISTS 加列）。
func (d *DB) ensureColumn(table, column, ddl string) error {
	rows, err := d.sql.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	_, err = d.sql.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, ddl))
	return err
}

// TimePtr 把可空时间列转成 *time.Time。
func timePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	return &t
}

// timeStr 把时间序列化为 RFC3339Nano 字符串。
func timeStr(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// timeStrPtr 把可空时间序列化为字符串指针。
func timeStrPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return timeStr(*t)
}
