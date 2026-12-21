package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"termferry/internal/model"
)

// ErrNotFound 表示记录不存在。
var ErrNotFound = errors.New("记录不存在")

// KeyRepo 是密钥表仓储。
type KeyRepo struct{ db *DB }

// NewKeyRepo 创建密钥仓储。
func NewKeyRepo(db *DB) *KeyRepo { return &KeyRepo{db: db} }

const keyCols = `id, name, algorithm, private_key_path, public_key, fingerprint,
	has_passphrase, options, managed, note, created_at`

func scanKey(row interface{ Scan(...any) error }) (*model.Key, error) {
	var k model.Key
	var hasPass, managed int
	var created string
	if err := row.Scan(&k.ID, &k.Name, &k.Algorithm, &k.PrivateKeyPath, &k.PublicKey,
		&k.Fingerprint, &hasPass, &k.Options, &managed, &k.Note, &created); err != nil {
		return nil, err
	}
	k.HasPassphrase = hasPass == 1
	k.Managed = managed == 1
	k.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return &k, nil
}

// Create 插入一把密钥。
func (r *KeyRepo) Create(k *model.Key) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now()
	}
	_, err := r.db.sql.Exec(`INSERT INTO keys (`+keyCols+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		k.ID, k.Name, string(k.Algorithm), k.PrivateKeyPath, k.PublicKey,
		k.Fingerprint, boolInt(k.HasPassphrase), k.Options, boolInt(k.Managed), k.Note, timeStr(k.CreatedAt))
	if err != nil {
		return fmt.Errorf("保存密钥失败: %w", err)
	}
	return nil
}

// Get 按 ID 取密钥。
func (r *KeyRepo) Get(id string) (*model.Key, error) {
	row := r.db.sql.QueryRow(`SELECT `+keyCols+` FROM keys WHERE id = ?`, id)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return k, err
}

// GetByName 按名称取密钥。
func (r *KeyRepo) GetByName(name string) (*model.Key, error) {
	row := r.db.sql.QueryRow(`SELECT `+keyCols+` FROM keys WHERE name = ?`, name)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return k, err
}

// List 返回全部密钥。
func (r *KeyRepo) List() ([]model.Key, error) {
	rows, err := r.db.sql.Query(`SELECT ` + keyCols + ` FROM keys ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.Key{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// Update 更新密钥元信息（不含私钥内容）。
func (r *KeyRepo) Update(k *model.Key) error {
	_, err := r.db.sql.Exec(`UPDATE keys SET name=?, algorithm=?, private_key_path=?,
		public_key=?, fingerprint=?, has_passphrase=?, options=?, managed=?, note=? WHERE id=?`,
		k.Name, string(k.Algorithm), k.PrivateKeyPath, k.PublicKey, k.Fingerprint,
		boolInt(k.HasPassphrase), k.Options, boolInt(k.Managed), k.Note, k.ID)
	return err
}

// Delete 删除密钥记录。绑定关系由外键级联删除。
func (r *KeyRepo) Delete(id string) error {
	res, err := r.db.sql.Exec(`DELETE FROM keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// NameExists 校验密钥名是否已被占用。
func (r *KeyRepo) NameExists(name string, exceptID string) (bool, error) {
	var count int
	err := r.db.sql.QueryRow(`SELECT COUNT(*) FROM keys WHERE name = ? AND id <> ?`, name, exceptID).Scan(&count)
	return count > 0, err
}

// CountByServer 统计某把密钥仍被多少台服务器使用。
func (r *KeyRepo) CountByServer(keyID string) (int, error) {
	var count int
	err := r.db.sql.QueryRow(`SELECT COUNT(*) FROM (
		SELECT server_id FROM bindings WHERE key_id = ? UNION SELECT server_id FROM server_user_keys WHERE key_id = ?
	)`, keyID, keyID).Scan(&count)
	return count, err
}

// ServersUsingKey 反查某把密钥被哪些服务器使用。
func (r *KeyRepo) ServersUsingKey(keyID string) ([]model.Server, error) {
	rows, err := r.db.sql.Query(`SELECT s.id, s.alias, s.host, s.port, s."user", s.grp,
		s.password_login_disabled, s.password_auth_state, s.last_verified_at, s.last_check_at,
		s.last_check_status, s.last_check_message, s.host_key_fingerprint, s.note, s.created_at, s.updated_at, s.connection, s.expiry_date
		FROM servers s WHERE s.id IN (
			SELECT server_id FROM bindings WHERE key_id = ? UNION SELECT server_id FROM server_user_keys WHERE key_id = ?
		) ORDER BY s.alias`, keyID, keyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.Server{}
	for rows.Next() {
		s, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- 服务器仓储 ---

// ServerRepo 是服务器表仓储。
type ServerRepo struct{ db *DB }

// NewServerRepo 创建服务器仓储。
func NewServerRepo(db *DB) *ServerRepo { return &ServerRepo{db: db} }

// ListGroups 返回显式创建的分组，空分组也会保留。
func (r *ServerRepo) ListGroups() ([]string, error) {
	rows, err := r.db.sql.Query(`SELECT name FROM server_groups ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	groups := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		groups = append(groups, name)
	}
	return groups, rows.Err()
}

// CreateGroup 保存新分组，同时检查历史服务器记录里直接填写的分组名。
func (r *ServerRepo) CreateGroup(name string) error {
	result, err := r.db.sql.Exec(`INSERT INTO server_groups (name)
		SELECT ? WHERE NOT EXISTS (SELECT 1 FROM servers WHERE grp = ?)
		ON CONFLICT(name) DO NOTHING`, name, name)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return fmt.Errorf("分组「%s」已存在", name)
	}
	return err
}

// RenameGroup renames both saved and legacy groups in one transaction.
func (r *ServerRepo) RenameGroup(oldName, newName string) error {
	tx, err := r.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists bool
	err = tx.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM server_groups WHERE name = ?
		UNION ALL SELECT 1 FROM servers WHERE grp = ?
	)`, oldName, oldName).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("分组「%s」不存在", oldName)
	}
	if oldName == newName {
		return nil
	}

	result, err := tx.Exec(`INSERT INTO server_groups (name)
		SELECT ? WHERE NOT EXISTS (SELECT 1 FROM servers WHERE grp = ?)
		ON CONFLICT(name) DO NOTHING`, newName, newName)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("分组「%s」已存在", newName)
	}
	if _, err := tx.Exec(`UPDATE servers SET grp=?, updated_at=? WHERE grp=?`, newName, timeStr(time.Now()), oldName); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM server_groups WHERE name=?`, oldName); err != nil {
		return err
	}
	return tx.Commit()
}

const serverCols = `id, alias, host, port, "user", grp, password_login_disabled,
	password_auth_state, last_verified_at, last_check_at, last_check_status,
	last_check_message, host_key_fingerprint, note, created_at, updated_at, connection, expiry_date`

func scanServer(row interface{ Scan(...any) error }) (*model.Server, error) {
	var s model.Server
	var passDisabled int
	var lastVerified, lastCheck sql.NullString
	var created, updated, connection string
	if err := row.Scan(&s.ID, &s.Alias, &s.Host, &s.Port, &s.User, &s.Group,
		&passDisabled, &s.PasswordAuthState, &lastVerified, &lastCheck, &s.LastCheckStatus,
		&s.LastCheckMessage, &s.HostKeyFingerprint, &s.Note, &created, &updated, &connection, &s.ExpiryDate); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(connection), &s.Connection); err != nil {
		return nil, fmt.Errorf("读取连接设置失败: %w", err)
	}
	s.PasswordLoginDisabled = passDisabled == 1
	s.LastVerifiedAt = timePtr(lastVerified)
	s.LastCheckAt = timePtr(lastCheck)
	s.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	s.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return &s, nil
}

// Create 插入服务器。
func (r *ServerRepo) Create(s *model.Server) error {
	return insertServer(r.db.sql, s)
}

func insertServer(db interface {
	Exec(string, ...any) (sql.Result, error)
}, s *model.Server) error {
	now := time.Now()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	connection, err := json.Marshal(s.Connection)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO servers (`+serverCols+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		s.ID, s.Alias, s.Host, s.Port, s.User, s.Group, boolInt(s.PasswordLoginDisabled),
		s.PasswordAuthState, timeStrPtr(s.LastVerifiedAt), timeStrPtr(s.LastCheckAt),
		s.LastCheckStatus, s.LastCheckMessage, s.HostKeyFingerprint, s.Note,
		timeStr(s.CreatedAt), timeStr(s.UpdatedAt), string(connection), s.ExpiryDate)
	if err != nil {
		return fmt.Errorf("保存服务器失败: %w", err)
	}
	return nil
}

// Get 按 ID 取服务器。
func (r *ServerRepo) Get(id string) (*model.Server, error) {
	row := r.db.sql.QueryRow(`SELECT `+serverCols+` FROM servers WHERE id = ?`, id)
	s, err := scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// GetByAlias 按别名取服务器。
func (r *ServerRepo) GetByAlias(alias string) (*model.Server, error) {
	row := r.db.sql.QueryRow(`SELECT `+serverCols+` FROM servers WHERE alias = ?`, alias)
	s, err := scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// List 返回全部服务器。
func (r *ServerRepo) List() ([]model.Server, error) {
	rows, err := r.db.sql.Query(`SELECT ` + serverCols + ` FROM servers ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.Server{}
	for rows.Next() {
		s, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// Rename 只更新服务器显示名称。
func (r *ServerRepo) Rename(id, alias string) error {
	result, err := r.db.sql.Exec(`UPDATE servers SET alias=?, updated_at=? WHERE id=? AND NOT EXISTS (SELECT 1 FROM servers WHERE alias=? AND id<>?)`, alias, timeStr(time.Now()), id, alias, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return fmt.Errorf("服务器不存在或别名已存在")
	}
	return err
}

// SetDefaultPath 只更新连接配置中的目录，保留同时变更的其他字段。
func (r *ServerRepo) SetDefaultPath(id, directory string) error {
	result, err := r.db.sql.Exec(`UPDATE servers SET connection=json_set(connection, '$.defaultPath', ?), updated_at=? WHERE id=?`, directory, timeStr(time.Now()), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrNotFound
	}
	return err
}

// Update 更新服务器。
func (r *ServerRepo) Update(s *model.Server) error {
	s.UpdatedAt = time.Now()
	connection, err := json.Marshal(s.Connection)
	if err != nil {
		return err
	}
	_, err = r.db.sql.Exec(`UPDATE servers SET alias=?, host=?, port=?, "user"=?, grp=?,
		password_login_disabled=?, password_auth_state=?, last_verified_at=?, last_check_at=?,
		last_check_status=?, last_check_message=?, host_key_fingerprint=?, note=?, updated_at=?, connection=?, expiry_date=?
		WHERE id=?`,
		s.Alias, s.Host, s.Port, s.User, s.Group, boolInt(s.PasswordLoginDisabled),
		s.PasswordAuthState, timeStrPtr(s.LastVerifiedAt), timeStrPtr(s.LastCheckAt),
		s.LastCheckStatus, s.LastCheckMessage, s.HostKeyFingerprint, s.Note,
		timeStr(s.UpdatedAt), string(connection), s.ExpiryDate, s.ID)
	return err
}

// UpdateStatus 更新探测状态，同时保留正在编辑的服务器配置。
func (r *ServerRepo) UpdateStatus(s *model.Server) error {
	return r.UpdateStatusAndConnection(s, nil)
}

// UpdateStatusAndConnection 可在连接配置未被编辑时同时更新认证方式。
func (r *ServerRepo) UpdateStatusAndConnection(s *model.Server, connection *model.ConnectionSettings) error {
	query := `UPDATE servers SET password_login_disabled=?, password_auth_state=?,
		last_verified_at=?, last_check_at=?, last_check_status=?, last_check_message=?,
		host_key_fingerprint=?, updated_at=?`
	args := []any{boolInt(s.PasswordLoginDisabled), s.PasswordAuthState, timeStrPtr(s.LastVerifiedAt),
		timeStrPtr(s.LastCheckAt), s.LastCheckStatus, s.LastCheckMessage, s.HostKeyFingerprint, timeStr(time.Now())}
	if connection != nil {
		oldConfig, err := json.Marshal(s.Connection)
		if err != nil {
			return err
		}
		newConfig, err := json.Marshal(connection)
		if err != nil {
			return err
		}
		query += `, connection=CASE WHEN connection=? THEN ? ELSE connection END`
		args = append(args, string(oldConfig), string(newConfig))
	}
	query += ` WHERE id=? AND host=? AND port=? AND "user"=?`
	args = append(args, s.ID, s.Host, s.Port, s.User)
	_, err := r.db.sql.Exec(query, args...)
	return err
}

// MoveToGroup 修改服务器的分组，并保留由历史服务器记录形成的源分组。
func (r *ServerRepo) MoveToGroup(id, group string) error {
	tx, err := r.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec(`INSERT INTO server_groups (name)
		SELECT grp FROM servers WHERE id=? AND grp<>'' AND grp<>?
		ON CONFLICT(name) DO NOTHING`, id, group)
	if err != nil {
		return err
	}
	result, err := tx.Exec(`UPDATE servers SET grp=?, updated_at=? WHERE id=?`, group, timeStr(time.Now()), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// UpdateProfile 保存用户配置，避免覆盖并发更新的探测结果。
func (r *ServerRepo) UpdateProfile(s *model.Server, expiryDate *string) error {
	connection, err := json.Marshal(s.Connection)
	if err != nil {
		return err
	}
	_, err = r.db.sql.Exec(`UPDATE servers SET alias=?, grp=?, note=?, connection=?, updated_at=?, expiry_date=COALESCE(?, expiry_date),
		host_key_fingerprint=CASE WHEN host=? AND port=? THEN host_key_fingerprint ELSE '' END,
		host=?, port=?, "user"=? WHERE id=?`,
		s.Alias, s.Group, s.Note, string(connection), timeStr(time.Now()), expiryDate, s.Host, s.Port,
		s.Host, s.Port, s.User, s.ID)
	return err
}

// Delete 删除服务器（绑定关系级联删除）。
func (r *ServerRepo) Delete(id string) error {
	res, err := r.db.sql.Exec(`DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AliasExists 校验别名是否已被占用。
func (r *ServerRepo) AliasExists(alias string, exceptID string) (bool, error) {
	var count int
	err := r.db.sql.QueryRow(`SELECT COUNT(*) FROM servers WHERE alias = ? AND id <> ?`, alias, exceptID).Scan(&count)
	return count > 0, err
}

// --- 绑定关系仓储 ---

// BindingRepo 是绑定关系仓储。
type BindingRepo struct{ db *DB }

// NewBindingRepo 创建绑定仓储。
func NewBindingRepo(db *DB) *BindingRepo { return &BindingRepo{db: db} }

const bindingCols = `id, server_id, key_id, is_primary, installed_at, verified_at, note`

func scanBinding(row interface{ Scan(...any) error }) (*model.Binding, error) {
	var b model.Binding
	var primary int
	var installed string
	var verified sql.NullString
	if err := row.Scan(&b.ID, &b.ServerID, &b.KeyID, &primary, &installed, &verified, &b.Note); err != nil {
		return nil, err
	}
	b.Primary = primary == 1
	b.InstalledAt, _ = time.Parse(time.RFC3339Nano, installed)
	b.VerifiedAt = timePtr(verified)
	return &b, nil
}

// Create 建立绑定。
func (r *BindingRepo) Create(b *model.Binding) error {
	if b.InstalledAt.IsZero() {
		b.InstalledAt = time.Now()
	}
	_, err := r.db.sql.Exec(`INSERT INTO bindings (`+bindingCols+`) VALUES (?,?,?,?,?,?,?)`,
		b.ID, b.ServerID, b.KeyID, boolInt(b.Primary), timeStr(b.InstalledAt),
		timeStrPtr(b.VerifiedAt), b.Note)
	return err
}

// ListByServer 返回某台服务器上的全部绑定。
func (r *BindingRepo) ListByServer(serverID string) ([]model.Binding, error) {
	rows, err := r.db.sql.Query(`SELECT `+bindingCols+` FROM bindings WHERE server_id = ? ORDER BY is_primary DESC`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.Binding{}
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ListByKey 返回使用某把密钥的全部绑定。
func (r *BindingRepo) ListByKey(keyID string) ([]model.Binding, error) {
	rows, err := r.db.sql.Query(`SELECT `+bindingCols+` FROM bindings WHERE key_id = ?`, keyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.Binding{}
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// SetPrimary 将某服务器的主密钥切换为指定密钥（同事务内先清除旧主键）。
func (r *BindingRepo) SetPrimary(serverID, keyID string) error {
	tx, err := r.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE bindings SET is_primary = 0 WHERE server_id = ?`, serverID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE bindings SET is_primary = 1 WHERE server_id = ? AND key_id = ?`, serverID, keyID); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkVerified 标记某绑定的验证时间。
func (r *BindingRepo) MarkVerified(serverID, keyID string, at time.Time) error {
	_, err := r.db.sql.Exec(`UPDATE bindings SET verified_at = ? WHERE server_id = ? AND key_id = ?`,
		timeStr(at), serverID, keyID)
	return err
}

// Delete 移除绑定。
func (r *BindingRepo) Delete(serverID, keyID string) error {
	_, err := r.db.sql.Exec(`DELETE FROM bindings WHERE server_id = ? AND key_id = ?`, serverID, keyID)
	return err
}

// PrimaryKeyID 返回某台服务器的主密钥 ID（空串表示无）。
func (r *BindingRepo) PrimaryKeyID(serverID string) (string, error) {
	var id string
	err := r.db.sql.QueryRow(`SELECT key_id FROM bindings WHERE server_id = ? AND is_primary = 1`, serverID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// --- 审计日志 ---

// AuditRepo 是审计日志仓储。
type AuditRepo struct{ db *DB }

// NewAuditRepo 创建审计仓储。
func NewAuditRepo(db *DB) *AuditRepo { return &AuditRepo{db: db} }

// Append 写入一条审计记录。
func (r *AuditRepo) Append(a *model.AuditLog) error {
	if a.Time.IsZero() {
		a.Time = time.Now()
	}
	res, err := r.db.sql.Exec(`INSERT INTO audit_logs (ts, server_id, server_name, action, result, message, detail)
		VALUES (?,?,?,?,?,?,?)`,
		timeStr(a.Time), a.ServerID, a.ServerName, string(a.Action), string(a.Result), a.Message, a.Detail)
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	return nil
}

// List 返回最近的审计记录（limit<=0 时返回全部）。
func (r *AuditRepo) List(limit int) ([]model.AuditLog, error) {
	q := `SELECT id, ts, server_id, server_name, action, result, message, detail FROM audit_logs ORDER BY id DESC`
	var args []any
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.db.sql.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.AuditLog{}
	for rows.Next() {
		var a model.AuditLog
		var ts string
		if err := rows.Scan(&a.ID, &ts, &a.ServerID, &a.ServerName, &a.Action,
			&a.Result, &a.Message, &a.Detail); err != nil {
			return nil, err
		}
		a.Time, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ClearOperationalHistory removes both logs in one transaction.
func (db *DB) ClearOperationalHistory() error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM audit_logs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM log_entries`); err != nil {
		return err
	}
	return tx.Commit()
}

// --- 执行日志流 ---

// LogRepo 是执行日志流仓储。
type LogRepo struct{ db *DB }

// NewLogRepo 创建日志仓储。
func NewLogRepo(db *DB) *LogRepo { return &LogRepo{db: db} }

// Append 写入一条日志。
func (r *LogRepo) Append(l *model.LogEntry) error {
	if l.Time.IsZero() {
		l.Time = time.Now()
	}
	res, err := r.db.sql.Exec(`INSERT INTO log_entries (ts, task_id, server_id, server, level, message)
		VALUES (?,?,?,?,?,?)`,
		timeStr(l.Time), l.TaskID, l.ServerID, l.Server, string(l.Level), l.Message)
	if err != nil {
		return err
	}
	l.ID, _ = res.LastInsertId()
	return nil
}

// Recent 返回最近的日志。
func (r *LogRepo) Recent(limit int) ([]model.LogEntry, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := r.db.sql.Query(`SELECT id, ts, task_id, server_id, server, level, message
		FROM log_entries ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// 用空切片而非 nil：避免 JSON 序列化为 null，前端拿到 null 会渲染崩溃
	out := []model.LogEntry{}
	for rows.Next() {
		var l model.LogEntry
		var ts string
		if err := rows.Scan(&l.ID, &ts, &l.TaskID, &l.ServerID, &l.Server, &l.Level, &l.Message); err != nil {
			return nil, err
		}
		l.Time, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, l)
	}
	return out, rows.Err()
}

// Trim 清理过旧的日志，只保留最近 keep 条。
func (r *LogRepo) Trim(keep int) error {
	_, err := r.db.sql.Exec(`DELETE FROM log_entries WHERE id NOT IN
		(SELECT id FROM log_entries ORDER BY id DESC LIMIT ?)`, keep)
	return err
}

// --- 设置项 ---

// SettingRepo 存取键值型设置。
type SettingRepo struct{ db *DB }

// NewSettingRepo 创建设置仓储。
func NewSettingRepo(db *DB) *SettingRepo { return &SettingRepo{db: db} }

// Get 读取设置，不存在时返回 def。
func (r *SettingRepo) Get(key, def string) string {
	var v string
	if err := r.db.sql.QueryRow(`SELECT v FROM settings WHERE k = ?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

// Set 写入设置。
func (r *SettingRepo) Set(key, val string) error {
	_, err := r.db.sql.Exec(`INSERT INTO settings (k, v) VALUES (?,?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, key, val)
	return err
}

// Delete 删除指定设置。
func (r *SettingRepo) Delete(key string) error {
	_, err := r.db.sql.Exec(`DELETE FROM settings WHERE k = ?`, key)
	return err
}

// Trimmed 返回去除首尾空白后的字符串。
func Trimmed(s string) string { return strings.TrimSpace(s) }
