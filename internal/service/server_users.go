package service

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/provision"
	"termferry/internal/sshx"
)

type ServerUser struct {
	Username     string          `json:"username"`
	Role         string          `json:"role"`
	DefaultKeyID string          `json:"defaultKeyId"`
	Keys         []ServerUserKey `json:"keys"`
}

type ServerUserKey struct {
	KeyID    string `json:"keyId"`
	Options  string `json:"options"`
	Verified bool   `json:"verified"`
}

type ServerUserInput struct {
	ServerID          string `json:"serverId"`
	Username          string `json:"username"`
	Action            string `json:"action"`
	Role              string `json:"role"`
	KeyID             string `json:"keyId"`
	Source            string `json:"source"`
	DisableForwarding bool   `json:"disableForwarding"`
	DisablePTY        bool   `json:"disablePty"`
}

var linuxUsername = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// ListServerUsers 返回用户密钥台账。历史绑定继续由原先的服务器密钥功能管理。
func (s *Service) ListServerUsers(serverID string) ([]ServerUser, error) {
	rows, err := s.db.SQL().Query(`SELECT u.username, u.role, u.default_key_id, k.key_id, k.authorized_line, k.verified
		FROM server_users u LEFT JOIN server_user_keys k USING (server_id, username)
		WHERE u.server_id=? ORDER BY u.username, k.key_id`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []ServerUser{}
	for rows.Next() {
		var user ServerUser
		var defaultKey, keyID, line sql.NullString
		var verified sql.NullBool
		if err := rows.Scan(&user.Username, &user.Role, &defaultKey, &keyID, &line, &verified); err != nil {
			return nil, err
		}
		if len(users) == 0 || users[len(users)-1].Username != user.Username {
			user.DefaultKeyID = defaultKey.String
			user.Keys = []ServerUserKey{}
			users = append(users, user)
		}
		if keyID.Valid {
			_, _, options, _, err := ssh.ParseAuthorizedKey([]byte(line.String))
			if err != nil {
				return nil, fmt.Errorf("读取密钥绑定失败: %w", err)
			}
			current := &users[len(users)-1]
			current.Keys = append(current.Keys, ServerUserKey{keyID.String, strings.Join(options, ","), verified.Bool})
		}
	}
	return users, rows.Err()
}

// serverUserKeyLine 生成受管理的授权行，来源只接受单个 IP 或 CIDR。
func serverUserKeyLine(in ServerUserInput, key *model.Key) (string, error) {
	publicKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey))
	if err != nil {
		return "", fmt.Errorf("所选密钥缺少有效公钥")
	}
	var options []string
	if source := strings.TrimSpace(in.Source); source != "" {
		ip, ipErr := netip.ParseAddr(source)
		prefix, prefixErr := netip.ParsePrefix(source)
		switch {
		case ipErr == nil && ip.Zone() == "":
			options = append(options, fmt.Sprintf(`from="%s"`, ip))
		case prefixErr == nil:
			options = append(options, fmt.Sprintf(`from="%s"`, prefix.Masked()))
		default:
			return "", fmt.Errorf("来源须为 IP 地址或 CIDR 网段")
		}
	}
	if in.DisableForwarding {
		options = append(options, "no-port-forwarding", "no-agent-forwarding", "no-X11-forwarding")
	}
	if in.DisablePTY {
		options = append(options, "no-pty")
	}
	line := fmt.Sprintf("%s termferry-user-%x", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(publicKey))), sha256.Sum256([]byte(key.ID)))
	if len(options) > 0 {
		line = strings.Join(options, ",") + " " + line
	}
	return line, nil
}

// ApplyServerUser 管理指定 Linux 登录账号及其 OpenSSH 公钥。
func (s *Service) ApplyServerUser(in ServerUserInput, prompt AuthPrompt) ([]string, error) {
	in.Username = strings.TrimSpace(in.Username)
	if !linuxUsername.MatchString(in.Username) {
		return nil, fmt.Errorf("请输入有效的 Linux 用户名")
	}
	if in.Action != "inspect" {
		s.userMu.Lock()
		defer s.userMu.Unlock()
	}
	srv, err := s.servers.Get(in.ServerID)
	if err != nil {
		return nil, err
	}
	if in.Action == "verify" || in.Action == "default" {
		return nil, s.verifyServerUser(in, srv, prompt)
	}

	db := s.db.SQL()
	var role string
	err = db.QueryRow(`SELECT role FROM server_users WHERE server_id=? AND username=?`, in.ServerID, in.Username).Scan(&role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	switch in.Action {
	case "create":
		if role != "" || in.Username == "root" {
			return nil, fmt.Errorf("该账号已存在，请纳管已有用户")
		}
		if in.Role != "standard" && in.Role != "admin" {
			return nil, fmt.Errorf("请选择账号权限")
		}
	case "adopt", "inspect", "verify-existing", "default-existing", "revoke-existing":
	case "bind", "revoke":
		if role == "" {
			return nil, fmt.Errorf("请先纳管此用户")
		}
	default:
		return nil, fmt.Errorf("未知的用户密钥操作")
	}

	var line string
	switch in.Action {
	case "create", "bind":
		key, err := s.keys.Get(in.KeyID)
		if err != nil {
			return nil, fmt.Errorf("请选择已登记的密钥")
		}
		line, err = serverUserKeyLine(in, key)
		if err != nil {
			return nil, err
		}
	case "revoke":
		var defaultKey sql.NullString
		err := db.QueryRow(`SELECT k.authorized_line, u.default_key_id FROM server_user_keys k
			JOIN server_users u USING (server_id, username)
			WHERE k.server_id=? AND k.username=? AND k.key_id=?`, in.ServerID, in.Username, in.KeyID).Scan(&line, &defaultKey)
		if err != nil {
			return nil, err
		}
		if defaultKey.String == in.KeyID {
			return nil, fmt.Errorf("请先恢复原登录账号或更换默认登录密钥")
		}
	}

	if (in.Action == "revoke" || in.Action == "revoke-existing") && in.Username == srv.User {
		return nil, fmt.Errorf("请使用另一位管理用户撤销当前管理账号的密钥")
	}
	conn, _, _, err := s.dialWorkspace(srv, "", prompt)
	if err != nil {
		return nil, fmt.Errorf("连接管理账号 %s 失败: %w", srv.User, err)
	}
	defer conn.Close()
	switch in.Action {
	case "verify-existing", "default-existing", "revoke-existing":
		return nil, s.manageExistingServerUserKey(conn, in, srv, prompt)
	}
	var backup provision.BackupHandle
	admin := sshx.PrivilegedCommands(conn)
	if in.Action == "create" || in.Action == "bind" {
		pubkeyEnabled, _, err := s.editor.EffectiveAuth(admin)
		if err != nil {
			return nil, fmt.Errorf("读取公钥登录设置失败，请确认管理账号可使用 root 或免交互 sudo: %w", err)
		}
		if !pubkeyEnabled {
			parsed, err := s.editor.ReadConfig(admin)
			if err != nil {
				return nil, err
			}
			backup, err = s.editor.SetPubkeyAuthEnabled(admin, parsed)
			if err == nil {
				err = s.reloadAuthConfig(admin, backup)
			}
			if err == nil {
				pubkeyEnabled, _, err = s.editor.EffectiveAuth(admin)
				if err == nil && !pubkeyEnabled {
					err = fmt.Errorf("sshd 的公钥登录设置未生效")
				}
			}
			if err != nil {
				return nil, s.restoreAuthConfig(admin, backup, fmt.Errorf("开启公钥登录失败: %w", err))
			}
		}
	}
	out, err := manageRemoteServerUser(conn, in, line, srv.User)
	if err != nil {
		return nil, s.restoreAuthConfig(admin, backup, err)
	}
	if in.Action == "inspect" {
		fingerprints := []string{}
		for _, entry := range strings.Split(out, "\n") {
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entry))
			if err == nil {
				fingerprints = append(fingerprints, ssh.FingerprintSHA256(key))
			}
		}
		return fingerprints, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("远端操作已执行，写入本地记录失败: %w", err)
	}
	defer tx.Rollback()
	switch in.Action {
	case "create", "adopt":
		role := "existing"
		if in.Action == "create" {
			role = in.Role
		}
		_, err = tx.Exec(`INSERT INTO server_users (server_id, username, role) VALUES (?,?,?) ON CONFLICT DO NOTHING`,
			in.ServerID, in.Username, role)
	}
	if err == nil {
		switch in.Action {
		case "create", "bind":
			_, err = tx.Exec(`INSERT INTO server_user_keys (server_id, username, key_id, authorized_line) VALUES (?,?,?,?)
				ON CONFLICT DO NOTHING`, in.ServerID, in.Username, in.KeyID, line)
		case "revoke":
			_, err = tx.Exec(`DELETE FROM server_user_keys WHERE server_id=? AND username=? AND key_id=?`,
				in.ServerID, in.Username, in.KeyID)
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("远端操作已执行，写入本地记录失败: %w", err)
	}
	return []string{}, nil
}

// Match the existing authorization by its public key and keep the original options and comment.
func (s *Service) manageExistingServerUserKey(conn *ssh.Client, in ServerUserInput, srv *model.Server, prompt AuthPrompt) error {
	key, err := s.keys.Get(in.KeyID)
	if err != nil {
		return err
	}
	publicKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey))
	if err != nil {
		return fmt.Errorf("所选密钥缺少有效公钥")
	}
	inspect := in
	inspect.Action = "inspect"
	out, err := manageRemoteServerUser(conn, inspect, "", srv.User)
	if err != nil {
		return err
	}
	fingerprint := ssh.FingerprintSHA256(publicKey)
	var line string
	for _, entry := range strings.Split(out, "\n") {
		remoteKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entry))
		if err != nil || ssh.FingerprintSHA256(remoteKey) != fingerprint {
			continue
		}
		if line != "" && line != entry {
			return fmt.Errorf("同一公钥存在多条不同的授权记录，请先在服务器上核对")
		}
		line = entry
	}
	if line == "" {
		return fmt.Errorf("服务器上已找不到此公钥授权")
	}
	if in.Action == "revoke-existing" {
		var count int
		if err := s.db.SQL().QueryRow(`SELECT COUNT(*) FROM server_user_keys k JOIN keys ON keys.id=k.key_id
			WHERE k.server_id=? AND k.username=? AND (k.key_id=? OR keys.fingerprint=?)`,
			in.ServerID, in.Username, in.KeyID, fingerprint).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("此密钥已登记，请刷新后重试")
		}
		in.Action = "revoke"
		_, err := manageRemoteServerUser(conn, in, line, srv.User)
		return err
	}

	login := serverUserLogin(srv, in.Username, in.KeyID)
	verified, _, _, err := s.dialWorkspace(login, "", prompt)
	if err != nil {
		return err
	}
	_ = verified.Close()
	tx, err := s.db.SQL().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO server_users (server_id, username, role) VALUES (?,?,'existing') ON CONFLICT DO NOTHING`,
		in.ServerID, in.Username); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO server_user_keys (server_id, username, key_id, authorized_line, verified)
		VALUES (?,?,?,?,1) ON CONFLICT (server_id, username, key_id) DO UPDATE SET verified=1`,
		in.ServerID, in.Username, in.KeyID, line); err != nil {
		return err
	}
	if in.Action == "default-existing" {
		if err = setDefaultServerUser(tx, in); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// loginServer 为工作台选择已登记账号及私钥，管理操作仍使用原连接配置。
func (s *Service) loginServer(srv *model.Server, username, keyID string) (*model.Server, error) {
	if username == "" && keyID == "" {
		err := s.db.SQL().QueryRow(`SELECT username, default_key_id FROM server_users WHERE server_id=? AND default_key_id IS NOT NULL`,
			srv.ID).Scan(&username, &keyID)
		if errors.Is(err, sql.ErrNoRows) {
			return srv, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var id string
	if err := s.db.SQL().QueryRow(`SELECT key_id FROM server_user_keys WHERE server_id=? AND username=? AND key_id=?`,
		srv.ID, username, keyID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("此用户没有绑定所选密钥")
		}
		return nil, err
	}
	return serverUserLogin(srv, username, id), nil
}

func serverUserLogin(srv *model.Server, username, keyID string) *model.Server {
	login := *srv
	login.User = username
	login.Connection.AuthMode = "key"
	login.Connection.KeyID = keyID
	login.Connection.PrivateKeyPath = ""
	return &login
}

func (s *Service) verifyServerUser(in ServerUserInput, srv *model.Server, prompt AuthPrompt) error {
	login, err := s.loginServer(srv, in.Username, in.KeyID)
	if err != nil {
		return err
	}
	conn, _, _, err := s.dialWorkspace(login, "", prompt)
	if err != nil {
		_, updateErr := s.db.SQL().Exec(`UPDATE server_user_keys SET verified=0 WHERE server_id=? AND username=? AND key_id=?`,
			in.ServerID, in.Username, in.KeyID)
		if updateErr != nil {
			return errors.Join(err, updateErr)
		}
		return err
	}
	_ = conn.Close()
	db := s.db.SQL()
	if _, err := db.Exec(`UPDATE server_user_keys SET verified=1 WHERE server_id=? AND username=? AND key_id=?`,
		in.ServerID, in.Username, in.KeyID); err != nil {
		return err
	}
	if in.Action == "default" {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = setDefaultServerUser(tx, in); err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

func setDefaultServerUser(tx *sql.Tx, in ServerUserInput) error {
	if _, err := tx.Exec(`UPDATE server_users SET default_key_id=NULL WHERE server_id=?`, in.ServerID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE server_users SET default_key_id=? WHERE server_id=? AND username=?`, in.KeyID, in.ServerID, in.Username)
	return err
}

func (s *Service) ClearDefaultServerUser(serverID string) error {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	_, err := s.db.SQL().Exec(`UPDATE server_users SET default_key_id=NULL WHERE server_id=?`, serverID)
	return err
}

func quoteUserCommand(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func manageRemoteServerUser(conn *ssh.Client, in ServerUserInput, line, manager string) (string, error) {
	var blob string
	if in.Action == "revoke" {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return "", err
		}
		blob = strings.Fields(string(ssh.MarshalAuthorizedKey(key)))[1]
	}
	args := []string{remoteUserScript, "termferry", in.Action, in.Username, in.Role, line, manager, blob}
	for i, arg := range args {
		args[i] = quoteUserCommand(arg)
	}
	command := "sh -c " + strings.Join(args, " ")
	timer := time.AfterFunc(30*time.Second, func() { _ = conn.Close() })
	defer timer.Stop()
	out, code, err := sshx.RunOn(conn, command)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("用户密钥操作失败：%s", strings.TrimSpace(out))
	}
	return out, nil
}
