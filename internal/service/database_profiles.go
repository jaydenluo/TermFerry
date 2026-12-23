package service

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"termferry/internal/model"
	"termferry/internal/store"
)

const (
	DatabaseMySQL      = "mysql"
	DatabasePostgres   = "postgres"
	DatabaseDoris      = "doris"
	DatabaseMariaDB    = "mariadb"
	DatabaseSQLite     = "sqlite"
	DatabaseSQLServer  = "sqlserver"
	DatabaseDuckDB     = "duckdb"
	DatabaseClickHouse = "clickhouse"
	DatabaseOracle     = "oracle"
	DatabaseStarRocks  = "starrocks"
)

// DatabaseProfile stores a database target and public TLS settings.
type DatabaseProfile struct {
	Environment      string `json:"environment,omitempty"`
	ReadOnly         bool   `json:"readOnly,omitempty"`
	ID               string `json:"id"`
	ServerID         string `json:"serverId"`
	Name             string `json:"name"`
	Engine           string `json:"engine"`
	Transport        string `json:"transport"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	SocketPath       string `json:"socketPath"`
	LocalPath        string `json:"localPath"`
	ContainerID      string `json:"containerId"`
	ContainerName    string `json:"containerName"`
	ComposeProject   string `json:"composeProject"`
	ComposeService   string `json:"composeService"`
	DockerNetwork    string `json:"dockerNetwork"`
	Username         string `json:"username"`
	Database         string `json:"database"`
	TLSMode          string `json:"tlsMode"`
	TLSServerName    string `json:"tlsServerName"`
	TLSRootCA        string `json:"tlsRootCA"`
	DorisHTTPURL     string `json:"dorisHttpUrl"`
	DorisBackendURLs string `json:"dorisBackendUrls"`
	HasPassword      bool   `json:"hasPassword,omitempty"`
}

// DatabaseConnectionInput carries credentials separately from exportable profile metadata.
type DatabaseConnectionInput struct {
	Profile          DatabaseProfile `json:"profile"`
	Password         string          `json:"password"`
	RememberPassword bool            `json:"rememberPassword"`
}

func normalizeDatabaseProfile(profile DatabaseProfile) (DatabaseProfile, error) {
	switch profile.Environment {
	case "", "production", "development", "local", "test":
	default:
		return profile, fmt.Errorf("未知的数据库环境")
	}
	profile.Name = strings.TrimSpace(profile.Name)
	profile.Username = strings.TrimSpace(profile.Username)
	profile.Database = strings.TrimSpace(profile.Database)
	profile.HasPassword = false
	if profile.Engine == DatabaseSQLite || profile.Engine == DatabaseDuckDB {
		if !filepath.IsAbs(profile.LocalPath) || strings.ContainsRune(profile.LocalPath, 0) {
			return profile, fmt.Errorf("请选择数据库文件的本机绝对路径")
		}
		database := ""
		if profile.Engine == DatabaseSQLite {
			database = "main"
		}
		return DatabaseProfile{ID: profile.ID, Environment: profile.Environment, ReadOnly: profile.ReadOnly, ServerID: profile.ServerID, Engine: profile.Engine,
			Transport: "local", LocalPath: filepath.Clean(profile.LocalPath), Name: profile.Name, Database: database, TLSMode: "disabled"}, nil
	}
	profile.LocalPath = ""
	if profile.Username == "" || strings.ContainsRune(profile.Username, 0) || strings.ContainsRune(profile.Database, 0) {
		return profile, fmt.Errorf("数据库用户名或数据库名称无效")
	}
	switch profile.Engine {
	case DatabaseMySQL, DatabaseMariaDB:
		if profile.Port == 0 {
			profile.Port = 3306
		}
	case DatabasePostgres:
		if profile.Port == 0 {
			profile.Port = 5432
		}
		if profile.Database == "" {
			profile.Database = "postgres"
		}
	case DatabaseDoris, DatabaseStarRocks:
		if profile.Port == 0 {
			profile.Port = 9030
		}
	case DatabaseSQLServer:
		if profile.Port == 0 {
			profile.Port = 1433
		}
		if profile.Database == "" {
			profile.Database = "master"
		}
		if profile.TLSMode == "" {
			profile.TLSMode = "verify-full"
		}
	case DatabaseClickHouse:
		if profile.Port == 0 {
			profile.Port = 8123
			if profile.TLSMode != "" && profile.TLSMode != "disabled" {
				profile.Port = 8443
			}
		}
		profile.Database = stringDefault(profile.Database, "default")
	case DatabaseOracle:
		if profile.Port == 0 {
			profile.Port = 1521
		}
		if profile.Database == "" {
			return profile, fmt.Errorf("请输入 Oracle 服务名")
		}
	default:
		return profile, fmt.Errorf("不支持此数据库引擎")
	}
	if profile.Port < 1 || profile.Port > 65535 {
		return profile, fmt.Errorf("数据库端口须在 1 到 65535 之间")
	}
	if profile.Transport == "" {
		profile.Transport = "tcp"
	}
	if profile.TLSMode == "" {
		profile.TLSMode = "disabled"
	}
	switch profile.Transport {
	case "tcp", "direct":
		profile.Host = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(profile.Host), "]"), "[")
		if profile.Host == "" {
			profile.Host = "127.0.0.1"
		}
		if !validDatabaseHost(profile.Host) {
			return profile, fmt.Errorf("数据库地址须为主机名或 IP")
		}
	case "unix":
		if profile.Engine == DatabaseDoris || profile.Engine == DatabaseSQLServer || databaseAnalyticsEngine(profile.Engine) {
			return profile, fmt.Errorf("此数据库引擎需要 TCP")
		}
		profile.SocketPath = strings.TrimSpace(profile.SocketPath)
		if !path.IsAbs(profile.SocketPath) || strings.ContainsRune(profile.SocketPath, 0) {
			return profile, fmt.Errorf("请输入数据库 Unix Socket 的绝对路径")
		}
		if profile.TLSMode != "disabled" {
			return profile, fmt.Errorf("Unix Socket 连接使用 SSH 加密，请选择关闭数据库 TLS")
		}
	case "docker":
		if profile.ContainerID != "" && !dockerContainerID.MatchString(profile.ContainerID) {
			return profile, fmt.Errorf("Docker 容器 ID 无效")
		}
		if (profile.ComposeProject == "") != (profile.ComposeService == "") {
			return profile, fmt.Errorf("请同时填写 Compose 项目和服务")
		}
		if profile.ContainerID == "" && profile.ContainerName == "" && profile.ComposeService == "" {
			return profile, fmt.Errorf("请选定数据库容器")
		}
	default:
		return profile, fmt.Errorf("不支持此数据库连接方式")
	}
	if profile.Transport != "tcp" && profile.Transport != "direct" {
		profile.Host = ""
	}
	if profile.Transport != "unix" {
		profile.SocketPath = ""
	}
	if profile.Transport != "docker" {
		profile.ContainerID = ""
		profile.ContainerName = ""
		profile.ComposeProject = ""
		profile.ComposeService = ""
		profile.DockerNetwork = ""
	}
	profile.TLSServerName = strings.TrimSpace(profile.TLSServerName)
	if profile.TLSMode != "verify-full" {
		profile.TLSServerName, profile.TLSRootCA = "", ""
	}
	switch profile.TLSMode {
	case "disabled", "require":
	case "verify-full":
		if profile.TLSServerName == "" && (profile.Transport == "tcp" || profile.Transport == "direct") {
			profile.TLSServerName = profile.Host
		}
		if !validDatabaseHost(profile.TLSServerName) {
			return profile, fmt.Errorf("请填写有效的数据库 TLS 证书主机名")
		}
		if _, err := databaseRootCAs(profile.TLSRootCA); err != nil {
			return profile, err
		}
	default:
		return profile, fmt.Errorf("不支持此数据库 TLS 模式")
	}
	if profile.Engine != DatabaseDoris {
		profile.DorisHTTPURL, profile.DorisBackendURLs = "", ""
	} else if err := normalizeDorisHTTPProfile(&profile); err != nil {
		return profile, err
	}
	return profile, nil
}

func validDatabaseHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return host != "" && strings.IndexFunc(host, func(r rune) bool {
		return r != '-' && r != '_' && r != '.' && !(r >= '0' && r <= '9') &&
			!(r >= 'A' && r <= 'Z') && !(r >= 'a' && r <= 'z')
	}) < 0
}

func databaseRootCAs(value string) (*x509.CertPool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	roots := x509.NewCertPool()
	for value != "" {
		block, rest := pem.Decode([]byte(value))
		if !strings.HasPrefix(value, "-----BEGIN CERTIFICATE-----") || block == nil || block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("TLS 根证书须为 PEM 证书")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("TLS 根证书无效")
		}
		roots.AddCert(cert)
		value = strings.TrimSpace(string(rest))
	}
	return roots, nil
}

func (s *Service) listDatabaseProfiles(serverID string) ([]DatabaseProfile, error) {
	return s.readDatabaseProfiles("WHERE server_id IS NULLIF(?, '')", serverID)
}

func (s *Service) ListSavedDatabaseProfiles() ([]DatabaseProfile, error) {
	return s.readDatabaseProfiles("")
}

func (s *Service) readDatabaseProfiles(filter string, args ...any) ([]DatabaseProfile, error) {
	rows, err := s.db.SQL().Query("SELECT profile, password <> '' FROM database_profiles "+filter+
		" ORDER BY json_extract(profile, '$.name') COLLATE NOCASE, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := []DatabaseProfile{}
	for rows.Next() {
		var raw []byte
		var profile DatabaseProfile
		var hasPassword bool
		if err := rows.Scan(&raw, &hasPassword); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &profile); err != nil {
			return nil, err
		}
		profile.HasPassword = hasPassword
		profiles = append(profiles, profile)
	}
	return profiles, rows.Err()
}

func (s *Service) databaseProfile(serverID, profileID string) (DatabaseProfile, error) {
	var profile DatabaseProfile
	var raw []byte
	var hasPassword bool
	err := s.db.SQL().QueryRow("SELECT profile, password <> '' FROM database_profiles WHERE server_id IS NULLIF(?, '') AND id=?", serverID, profileID).Scan(&raw, &hasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return profile, fmt.Errorf("找不到此数据库连接")
	}
	if err != nil {
		return profile, err
	}
	err = json.Unmarshal(raw, &profile)
	profile.HasPassword = hasPassword
	return profile, err
}

func (s *Service) ListDatabaseProfiles(workspaceID string) ([]DatabaseProfile, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	return s.listDatabaseProfiles(ws.serverID)
}

// sameDatabaseCredentialTarget omits presentation fields and initial database.
func sameDatabaseCredentialTarget(previous, next DatabaseProfile) bool {
	previous.Name, previous.Database, previous.HasPassword = "", "", false
	next.Name, next.Database, next.HasPassword = "", "", false
	if previous.Transport == "docker" && (previous.ContainerName != "" || previous.ComposeService != "") {
		previous.ContainerID, next.ContainerID = "", ""
	}
	return previous == next
}

func (s *Service) SaveDatabaseProfile(workspaceID string, input DatabaseConnectionInput) (DatabaseProfile, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return DatabaseProfile{}, err
	}
	return s.saveDatabaseProfile(ws.serverID, ws.serverID, input)
}

// CreateDatabaseProfile saves a connection for a registered server without dialing it.
func (s *Service) CreateDatabaseProfile(serverID string, input DatabaseConnectionInput) (DatabaseProfile, error) {
	if input.Profile.ID != "" {
		return DatabaseProfile{}, fmt.Errorf("新建数据库连接不能指定已有连接")
	}
	if serverID != "" {
		if _, err := s.servers.Get(serverID); err != nil {
			return DatabaseProfile{}, err
		}
	}
	return s.saveDatabaseProfile(serverID, serverID, input)
}

func (s *Service) UpdateSavedDatabaseProfile(previousServerID string, input DatabaseConnectionInput) (DatabaseProfile, error) {
	if input.Profile.ID == "" {
		return DatabaseProfile{}, fmt.Errorf("找不到此数据库连接")
	}
	return s.saveDatabaseProfile(previousServerID, input.Profile.ServerID, input)
}

func (s *Service) saveDatabaseProfile(previousServerID, serverID string, input DatabaseConnectionInput) (DatabaseProfile, error) {
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	profile, err := normalizeDatabaseProfile(input.Profile)
	if err != nil {
		return DatabaseProfile{}, err
	}
	if profile.Engine == DatabaseSQLite || profile.Engine == DatabaseDuckDB {
		input.RememberPassword, input.Password = false, ""
	}
	if profile.Name == "" {
		return DatabaseProfile{}, fmt.Errorf("请输入连接名称")
	}
	if err := validateDatabaseTransportScope(serverID, profile.Transport); err != nil {
		return DatabaseProfile{}, err
	}
	profile.ServerID = serverID
	var previous DatabaseProfile
	if profile.ID == "" {
		profile.ID = uuid.NewString()
	} else {
		previous, err = s.databaseProfile(previousServerID, profile.ID)
		if err != nil {
			return DatabaseProfile{}, err
		}
	}
	password := input.Password
	if input.RememberPassword && password == "" && sameDatabaseCredentialTarget(previous, profile) {
		password, err = s.databasePassword(context.Background(), previous, "")
		if err != nil {
			return DatabaseProfile{}, err
		}
	}
	if input.RememberPassword && password == "" {
		return DatabaseProfile{}, fmt.Errorf("请输入要记住的数据库密码")
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return DatabaseProfile{}, err
	}
	if previous.ID == "" {
		_, err = s.db.SQL().Exec("INSERT INTO database_profiles (id,server_id,profile,password) VALUES (?,NULLIF(?, ''),?,coalesce(?, ''))",
			profile.ID, profile.ServerID, encoded, s.credentials.SealDatabasePassword(profile.ID, password))
	} else {
		_, err = s.db.SQL().Exec("UPDATE database_profiles SET server_id=NULLIF(?, ''), profile=?, password=coalesce(?, '') WHERE id=? AND server_id IS NULLIF(?, '')",
			profile.ServerID, encoded, s.credentials.SealDatabasePassword(profile.ID, password), profile.ID, previousServerID)
	}
	if err != nil {
		return DatabaseProfile{}, err
	}
	profile.HasPassword = password != ""
	if previous.ID != "" {
		s.closeDatabaseProfileSessions(previousServerID, profile.ID)
	}
	return profile, nil
}

// rememberDatabasePassword runs under databaseProfileMu after a successful handshake.
func (s *Service) rememberDatabasePassword(connected DatabaseProfile, password string) error {
	current, err := s.databaseProfile(connected.ServerID, connected.ID)
	if err != nil || !sameDatabaseCredentialTarget(current, connected) {
		return fmt.Errorf("数据库连接设置已更改，请重新连接")
	}
	if _, err := s.db.SQL().Exec("UPDATE database_profiles SET password=coalesce(?, '') WHERE server_id IS NULLIF(?, '') AND id=?", s.credentials.SealDatabasePassword(current.ID, password), current.ServerID, current.ID); err != nil {
		return fmt.Errorf("无法将数据库密码保存到本机")
	}
	return nil
}

func (s *Service) DeleteDatabaseProfile(workspaceID, profileID string) error {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return err
	}
	return s.DeleteSavedDatabaseProfile(ws.serverID, profileID)
}

func (s *Service) DeleteSavedDatabaseProfile(serverID, profileID string) error {
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	if _, err := s.databaseProfile(serverID, profileID); err != nil {
		return err
	}
	_, err := s.db.SQL().Exec("DELETE FROM database_profiles WHERE server_id IS NULLIF(?, '') AND id=?", serverID, profileID)
	if err == nil {
		s.closeDatabaseProfileSessions(serverID, profileID)
	}
	return err
}

func (s *Service) DisconnectSavedDatabaseProfile(serverID, profileID string) error {
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	if _, err := s.databaseProfile(serverID, profileID); err != nil {
		return err
	}
	s.closeDatabaseProfileSessions(serverID, profileID)
	return nil
}

func (s *Service) databasePassword(ctx context.Context, profile DatabaseProfile, password string) (string, error) {
	if err := ctx.Err(); err != nil || password != "" || !profile.HasPassword {
		return password, err
	}
	var secret []byte
	if err := s.db.SQL().QueryRowContext(ctx, "SELECT password FROM database_profiles WHERE server_id IS NULLIF(?, '') AND id=?", profile.ServerID, profile.ID).Scan(&secret); err != nil {
		return "", fmt.Errorf("无法读取本机保存的数据库密码")
	}
	return s.credentials.OpenDatabasePassword(profile.ID, secret)
}

func (s *Service) GetSavedDatabasePassword(workspaceID, profileID string) (string, error) {
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	return s.GetSavedDatabaseProfilePassword(ws.serverID, profileID)
}

func (s *Service) GetSavedDatabaseProfilePassword(serverID, profileID string) (string, error) {
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	profile, err := s.databaseProfile(serverID, profileID)
	if err != nil {
		return "", err
	}
	return s.databasePassword(context.Background(), profile, "")
}

func (s *Service) prepareDatabaseProfileImport(existing, importing []model.Server, incoming []DatabaseProfile, serverIDs map[string]string, replace bool, passwords map[string]string) ([]store.DatabaseProfileRecord, []DatabaseProfile, error) {
	direct, err := s.listDatabaseProfiles("")
	if err != nil {
		return nil, nil, err
	}
	profilesByServer := map[string][]DatabaseProfile{"": direct}
	var removed []DatabaseProfile
	for _, server := range existing {
		profiles, err := s.listDatabaseProfiles(server.ID)
		if err != nil {
			return nil, nil, err
		}
		if !replace {
			profilesByServer[server.ID] = profiles
			continue
		}
		removed = append(removed, profiles...)
	}
	var records []store.DatabaseProfileRecord
	importedServers := make(map[string]bool, len(importing))
	for _, server := range importing {
		importedServers[server.ID] = true
	}
	add := func(profile DatabaseProfile, password string) error {
		profile.HasPassword = false
		encoded, err := json.Marshal(profile)
		if err != nil {
			return err
		}
		records = append(records, store.DatabaseProfileRecord{ID: profile.ID, ServerID: profile.ServerID, JSON: encoded, EncryptedPassword: s.credentials.SealDatabasePassword(profile.ID, password)})
		profile.HasPassword = password != ""
		profilesByServer[profile.ServerID] = append(profilesByServer[profile.ServerID], profile)
		return nil
	}
	// Older exports did not describe database profiles. Preserve connections
	// belonging to retained server IDs in that case.
	if replace && incoming == nil {
		discarded := removed[:0]
		for _, profile := range removed {
			if importedServers[profile.ServerID] {
				password, err := s.databasePassword(context.Background(), profile, "")
				if err != nil {
					return nil, nil, err
				}
				if err := add(profile, password); err != nil {
					return nil, nil, err
				}
			} else {
				discarded = append(discarded, profile)
			}
		}
		return records, discarded, nil
	}
	for _, draft := range incoming {
		target := serverIDs[draft.ServerID]
		if target == "" && draft.ServerID != "" {
			continue
		}
		profile, err := normalizeDatabaseProfile(draft)
		if err != nil || profile.Name == "" {
			return nil, nil, fmt.Errorf("备份包含无效的数据库连接")
		}
		if err := validateDatabaseTransportScope(target, profile.Transport); err != nil {
			return nil, nil, err
		}
		profile.ID, profile.ServerID = uuid.NewString(), target
		if idx := slices.IndexFunc(profilesByServer[target], func(current DatabaseProfile) bool {
			probe := profile
			probe.ID, probe.HasPassword = current.ID, current.HasPassword
			return probe == current
		}); idx >= 0 {
			existingProfile := &profilesByServer[target][idx]
			if password := passwords[draft.ID]; password != "" && !existingProfile.HasPassword {
				records = append(records, store.DatabaseProfileRecord{ID: existingProfile.ID, PasswordOnly: true, EncryptedPassword: s.credentials.SealDatabasePassword(existingProfile.ID, password)})
				existingProfile.HasPassword = true
			}
			continue
		}
		if err := add(profile, passwords[draft.ID]); err != nil {
			return nil, nil, err
		}
	}
	return records, removed, nil
}
