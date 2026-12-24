// Package service 编排各模块，提供给 Wails 绑定层调用的应用服务。
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"termferry/internal/authkeys"
	"termferry/internal/health"
	"termferry/internal/keygen"
	"termferry/internal/keytest"
	"termferry/internal/model"
	"termferry/internal/provision"
	"termferry/internal/rotate"
	"termferry/internal/sshx"
	"termferry/internal/store"
	"termferry/internal/vault"
)

// Service 是应用服务总管。
type Service struct {
	databaseComponentVersion string
	teamIdentityMu           sync.Mutex
	models                   modelState
	fileSync                 fileSyncState
	db                       *store.DB
	keys                     *store.KeyRepo
	servers                  *store.ServerRepo
	bindings                 *store.BindingRepo
	auditRepo                *store.AuditRepo
	logs                     *store.LogRepo
	settings                 *store.SettingRepo
	userMu                   sync.Mutex
	hostTrustMu              sync.Mutex
	databaseProfileMu        sync.Mutex
	directDatabaseWorkspace  workspace
	opsRuleMu                sync.Mutex
	opsRulePreview           OpsReleaseBackupPreview

	keygen      *keygen.Manager
	vault       vault.Vault
	credentials *vault.Local
	rotator     *rotate.Rotator
	checker     *health.Checker
	editor      *provision.RemoteEditor
	tester      *keytest.Tester

	dataDir string
	keyDir  string

	// cron 定时调度器
	cron *cron.Cron

	// mu 保护任务表与并发写
	mu    sync.Mutex
	tasks map[string]*model.Task
	// cancel 控制批量任务中断
	cancel map[string]bool
	// scheduleID 当前定时体检的 cron entry ID
	scheduleID                   cron.EntryID
	databaseBackupRunMu          sync.RWMutex
	databaseCleanupActive        sync.Map // schedule ID -> context.CancelFunc
	databaseBackupActive         map[string]context.CancelFunc
	databaseBackupPresetMu       sync.Mutex
	cancelDatabaseBackupSchedule context.CancelFunc

	// --- 远程工作台 ---
	// wsMu 保护工作台、终端索引与工具授权
	wsMu            sync.Mutex
	tools           toolAccess
	localProjects   map[string]map[string]bool // protected by wsMu
	diagnosticSlots chan struct{}
	// workspaces 工作台 ID → 工作台会话
	workspaces map[string]*workspace
	// terminalIndex 终端 ID → 所属工作台
	terminalIndex map[string]*workspace

	// logListeners 日志订阅者（前端通过 Wails 事件订阅）
	logMu       sync.RWMutex
	logListener func(model.LogEntry)
}

// NewDesktop applies the desktop model policy before any background work starts.
func NewDesktop(dataDir string) (*Service, error) {
	return newService(dataDir, true)
}

// New 创建应用服务。
func New(dataDir string) (*Service, error) {
	return newService(dataDir, false)
}

func newService(dataDir string, desktop bool) (*Service, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	dbPath := filepath.Join(dataDir, "skmanager.db")
	_, statErr := os.Stat(dbPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}

	keyDir := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("创建密钥目录失败: %w", err)
	}

	credentials, err := vault.OpenLocal(dataDir, statErr == nil, db.SQL())
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("打开本地凭据库失败: %w", err)
	}
	s := &Service{
		models:          modelState{desktop: desktop, keys: credentials.Namespace(vault.Model), probes: make(map[string]context.CancelFunc)},
		db:              db,
		keys:            store.NewKeyRepo(db),
		servers:         store.NewServerRepo(db),
		bindings:        store.NewBindingRepo(db),
		auditRepo:       store.NewAuditRepo(db),
		logs:            store.NewLogRepo(db),
		settings:        store.NewSettingRepo(db),
		keygen:          keygen.NewManager(),
		vault:           credentials.Namespace(vault.Server),
		credentials:     credentials,
		rotator:         rotate.NewRotator(),
		checker:         health.NewChecker(),
		editor:          provision.NewRemoteEditor(),
		tester:          keytest.NewTester(),
		dataDir:         dataDir,
		keyDir:          keyDir,
		tasks:           map[string]*model.Task{},
		workspaces:      map[string]*workspace{},
		terminalIndex:   map[string]*workspace{},
		cancel:          map[string]bool{},
		diagnosticSlots: make(chan struct{}, 4),
	}
	// Remove settings left by the retired inspection feature.
	_ = s.settings.Delete("desktop_inspection_v1")
	_ = s.settings.Delete("inspection_background_v1")
	s.localProjects, err = db.LocalProjects()
	if err != nil {
		_ = db.Close()
		_ = credentials.Close()
		return nil, err
	}
	if err := s.registerWorkspaceTool(); err != nil {
		_ = db.Close()
		_ = credentials.Close()
		return nil, err
	}
	if err := s.registerDiagnostics(); err != nil {
		_ = db.Close()
		_ = credentials.Close()
		return nil, err
	}
	if err := s.registerDataReadTools(); err != nil {
		_ = db.Close()
		_ = credentials.Close()
		return nil, err
	}
	if err := s.registerManagedFileTools(); err != nil {
		_ = db.Close()
		_ = credentials.Close()
		return nil, err
	}
	s.cron = cron.New()
	s.cron.Start()
	s.loadSchedule()
	s.startDatabaseBackupSchedule()
	return s, nil
}

// Close 关闭服务。
func (s *Service) Close() error {
	s.closeModelTests()
	s.wsMu.Lock()
	s.tools.closed = true
	for session := range s.tools.sessions {
		s.closeToolSessionLocked(session)
	}
	s.wsMu.Unlock()
	if s.cancelDatabaseBackupSchedule != nil {
		s.cancelDatabaseBackupSchedule()
	}
	s.cron.Stop()
	s.databaseBackupRunMu.Lock()
	defer s.databaseBackupRunMu.Unlock()
	s.directDatabaseWorkspace.closeDatabases()
	s.wsMu.Lock()
	workspaces := make([]*workspace, 0, len(s.workspaces))
	for _, ws := range s.workspaces {
		workspaces = append(workspaces, ws)
	}
	s.wsMu.Unlock()
	for _, ws := range workspaces {
		ws.closeDatabases()
	}
	return errors.Join(s.db.Close(), s.credentials.Close())
}

// DataDir 返回数据目录。
func (s *Service) DataDir() string { return s.dataDir }

// SetLogListener 设置日志监听器（前端订阅实时日志）。
func (s *Service) SetLogListener(fn func(model.LogEntry)) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.logListener = fn
}

// emitLog 输出一条日志：落库 + 推送前端。
func (s *Service) emitLog(level model.LogLevel, taskID, serverID, server, msg string) {
	msg = SanitizeText(msg)
	entry := model.LogEntry{
		Time:     time.Now(),
		TaskID:   SanitizeText(taskID),
		ServerID: SanitizeText(serverID),
		Server:   SanitizeText(server),
		Level:    level,
		Message:  msg,
	}
	_ = s.logs.Append(&entry)

	s.logMu.RLock()
	fn := s.logListener
	s.logMu.RUnlock()
	if fn != nil {
		fn(entry)
	}
}

// audit 写一条审计记录。
func (s *Service) audit(serverID, serverName string, action model.ActionType, result model.ResultType, msg, detail string) {
	s.appendAudit(serverID, serverName, action, result, SanitizeText(msg), sanitizeAuditDetail(detail))
}

func (s *Service) appendAudit(serverID, serverName string, action model.ActionType, result model.ResultType, msg, detail string) {
	if s.auditRepo == nil {
		return
	}
	_ = s.auditRepo.Append(&model.AuditLog{
		Time:       time.Now(),
		ServerID:   SanitizeText(serverID),
		ServerName: SanitizeText(serverName),
		Action:     action,
		Result:     result,
		Message:    msg,
		Detail:     detail,
	})
}

// --- 密钥管理 ---

// CreateKeyInput 创建密钥的入参。
type CreateKeyInput struct {
	Name       string `json:"name"`
	Comment    string `json:"comment"`
	Passphrase string `json:"passphrase"`
	Note       string `json:"note"`
	Algorithm  string `json:"algorithm"`
	// Options authorized_keys 前置选项，限制这把密钥的使用范围与能力
	Options string `json:"options"`
}

// CreateKey 生成一把新密钥。
func (s *Service) CreateKey(in CreateKeyInput) (*model.Key, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("密钥名称不能为空")
	}
	if exists, err := s.keys.NameExists(name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, fmt.Errorf("密钥名称已存在: %s", name)
	}
	algo := model.AlgoED25519
	switch strings.ToLower(in.Algorithm) {
	case "rsa":
		algo = model.AlgoRSA
	case "ecdsa":
		algo = model.AlgoECDSA
	}

	comment := in.Comment
	if comment == "" {
		comment = "skmanager:" + name
	}
	k, err := s.keygen.Generate(s.keyDir, name, comment, in.Passphrase, algo)
	if err != nil {
		return nil, err
	}
	k.ID = uuid.NewString()
	k.Name = name
	k.Note = in.Note
	k.Options = strings.TrimSpace(in.Options)
	if err := s.keys.Create(k); err != nil {
		return nil, err
	}
	s.audit("", name, model.ActionCreateKey, model.ResultSuccess, "创建密钥 "+name, k.Fingerprint)
	s.emitLog(model.LevelSuccess, "", "", name, "已创建密钥 "+name+" ("+k.Fingerprint+")")
	return k, nil
}

// ImportKeyInput 导入已有私钥的入参。
type ImportKeyInput struct {
	PrivateKeyPath string `json:"privateKeyPath"`
	Name           string `json:"name"`
	Passphrase     string `json:"passphrase"`
	Note           string `json:"note"`
	// Options authorized_keys 前置选项，限制这把密钥的使用范围与能力
	Options string `json:"options"`
}

// ImportKey 导入一把已有的私钥（只引用路径）。
func (s *Service) ImportKey(in ImportKeyInput) (*model.Key, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("密钥名称不能为空")
	}
	if exists, err := s.keys.NameExists(name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, fmt.Errorf("密钥名称已存在: %s", name)
	}
	k, err := s.keygen.Import(in.PrivateKeyPath, name, in.Passphrase)
	if err != nil {
		return nil, err
	}
	k.ID = uuid.NewString()
	k.Note = in.Note
	k.Options = strings.TrimSpace(in.Options)
	if err := s.keys.Create(k); err != nil {
		return nil, err
	}
	s.audit("", name, model.ActionCreateKey, model.ResultSuccess, "导入密钥 "+name, k.Fingerprint)
	s.emitLog(model.LevelSuccess, "", "", name, "已导入密钥 "+name+" ("+k.Fingerprint+")")
	return k, nil
}

// ListKeys 返回全部密钥。
func (s *Service) ListKeys() ([]model.Key, error) { return s.keys.List() }

// ReadPrivateKey 按密钥记录读取本机私钥文件，保留原始格式与换行。
func (s *Service) ReadPrivateKey(keyID string) (string, error) {
	key, err := s.keys.Get(keyID)
	if err != nil {
		return "", err
	}
	if key.PrivateKeyPath == "" {
		return "", fmt.Errorf("这把密钥没有本地私钥文件")
	}
	content, err := os.ReadFile(key.PrivateKeyPath)
	if err != nil {
		return "", fmt.Errorf("读取私钥文件失败: %w", err)
	}
	if len(content) == 0 {
		return "", fmt.Errorf("私钥文件为空")
	}
	return string(content), nil
}

// KeyUsage 描述一把密钥的使用情况。
type KeyUsage struct {
	Key model.Key `json:"key"`
	// ServerCount 使用该密钥的服务器数量
	ServerCount int `json:"serverCount"`
	// Servers 具体的服务器列表
	Servers []model.Server `json:"servers"`
}

// GetKeyUsage 反查某把密钥被哪些服务器使用。
func (s *Service) GetKeyUsage(keyID string) (*KeyUsage, error) {
	k, err := s.keys.Get(keyID)
	if err != nil {
		return nil, err
	}
	servers, err := s.keys.ServersUsingKey(keyID)
	if err != nil {
		return nil, err
	}
	return &KeyUsage{Key: *k, ServerCount: len(servers), Servers: servers}, nil
}

// DeleteKey 删除密钥（受保护：仍在使用时会拒绝）。
func (s *Service) DeleteKey(keyID string) error {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	k, err := s.keys.Get(keyID)
	if err != nil {
		return err
	}
	count, err := s.keys.CountByServer(keyID)
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("该密钥还有 %d 台服务器在使用，请先解除绑定或执行换钥", count)
	}
	if err := s.keys.Delete(keyID); err != nil {
		return err
	}
	s.audit("", k.Name, model.ActionDeleteKey, model.ResultSuccess, "删除密钥 "+k.Name, "")
	s.emitLog(model.LevelInfo, "", "", k.Name, "已删除密钥 "+k.Name)
	return nil
}

// UpdateKeyNote 更新密钥备注。
func (s *Service) UpdateKeyNote(keyID, note string) error {
	k, err := s.keys.Get(keyID)
	if err != nil {
		return err
	}
	k.Note = note
	return s.keys.Update(k)
}

// UpdateKeyOptions 更新密钥的使用限制（authorized_keys 前置选项）。
//
// 只改本地记录；要让服务器上的 authorized_keys 生效，
// 需要对该服务器重新执行一次「开通密钥登录」——
// 写入逻辑会检测到限制变化并就地更新那一行。
func (s *Service) UpdateKeyOptions(keyID, options string) error {
	k, err := s.keys.Get(keyID)
	if err != nil {
		return err
	}
	k.Options = strings.TrimSpace(options)
	return s.keys.Update(k)
}

// --- 服务器管理 ---

// ServerInput 新增/修改服务器的入参。
type ServerInput struct {
	PrivateKeyText string `json:"privateKeyText,omitempty"`
	// ExpiryDate 为空串时清除到期日期，未传入时保留当前设置。
	ExpiryDate     *string                   `json:"expiryDate"`
	Connection     *model.ConnectionSettings `json:"connection"`
	PasswordEdited bool                      `json:"passwordEdited"`
	ID             string                    `json:"id"`
	Alias          string                    `json:"alias"`
	Host           string                    `json:"host"`
	Port           int                       `json:"port"`
	User           string                    `json:"user"`
	Group          string                    `json:"group"`
	Note           string                    `json:"note"`
	Password       string                    `json:"password"`
	// RememberPassword retained for compatibility; supplied passwords are always stored.
	RememberPassword bool `json:"rememberPassword"`
}

// validateExpiryDate 校验可选的续费日期。
func validateExpiryDate(date *string) error {
	if date == nil || *date == "" {
		return nil
	}
	parsed, err := time.Parse(time.DateOnly, *date)
	if err != nil || parsed.Year() < 1 || parsed.Format(time.DateOnly) != *date {
		return fmt.Errorf("请输入有效的到期日期（YYYY-MM-DD）")
	}
	return nil
}

// AddServer 新增服务器。
func (s *Service) AddServer(in ServerInput) (*model.Server, error) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	return s.addServer(in)
}

func (s *Service) addServer(in ServerInput) (*model.Server, error) {
	if err := validateExpiryDate(in.ExpiryDate); err != nil {
		return nil, err
	}
	alias := strings.TrimSpace(in.Alias)
	host := strings.TrimSpace(in.Host)
	user := strings.TrimSpace(in.User)
	if alias == "" || host == "" || user == "" {
		return nil, fmt.Errorf("别名、地址、用户名都不能为空")
	}
	if in.Port <= 0 {
		in.Port = 22
	}
	if in.Port > 65535 {
		return nil, fmt.Errorf("端口应在 1 到 65535 之间")
	}
	if exists, err := s.servers.AliasExists(alias, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, fmt.Errorf("别名已存在: %s", alias)
	}

	srv := &model.Server{
		ID:        uuid.NewString(),
		Alias:     alias,
		Host:      host,
		Port:      in.Port,
		User:      user,
		Group:     in.Group,
		Note:      in.Note,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if in.ExpiryDate != nil {
		srv.ExpiryDate = *in.ExpiryDate
	}
	keyPath, err := s.preparePastedPrivateKey(&in, s.keyDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if keyPath != "" {
			_ = os.Remove(keyPath)
		}
	}()
	if err := s.applyConnection(srv, in.Connection); err != nil {
		return nil, err
	}
	savePassword := in.Password != ""
	if savePassword {
		if err := s.vault.Store(srv.ID, in.Password); err != nil {
			return nil, fmt.Errorf("保存本地密码失败: %w", err)
		}
	}
	if err := s.persistProxyCredentials(srv, false, func() error { return s.servers.Create(srv) }); err != nil {
		if savePassword {
			err = errors.Join(err, s.vault.Delete(srv.ID))
		}
		return nil, err
	}
	keyPath = ""
	s.audit(srv.ID, alias, model.ActionAddServer, model.ResultSuccess, "添加服务器 "+alias, fmt.Sprintf("%s@%s:%d", user, host, in.Port))
	s.emitLog(model.LevelSuccess, "", srv.ID, alias, "已添加服务器 "+alias)
	return srv, nil
}

// UpdateServer 修改服务器。
func (s *Service) UpdateServer(in ServerInput) error {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	return s.updateServer(in)
}

func (s *Service) updateServer(in ServerInput) error {
	if err := validateExpiryDate(in.ExpiryDate); err != nil {
		return err
	}
	srv, err := s.servers.Get(in.ID)
	if err != nil {
		return err
	}
	alias := strings.TrimSpace(in.Alias)
	if alias == "" {
		return fmt.Errorf("别名不能为空")
	}
	if exists, err := s.servers.AliasExists(alias, srv.ID); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("别名已存在: %s", alias)
	}
	if strings.TrimSpace(in.Host) == "" || strings.TrimSpace(in.User) == "" || in.Port > 65535 {
		return fmt.Errorf("请检查地址、登录用户和端口")
	}
	srv.Alias = alias
	srv.Host = strings.TrimSpace(in.Host)
	srv.Port = in.Port
	if srv.Port <= 0 {
		srv.Port = 22
	}
	srv.User = strings.TrimSpace(in.User)
	srv.Group = in.Group
	srv.Note = in.Note
	keyPath, err := s.preparePastedPrivateKey(&in, s.keyDir)
	if err != nil {
		return err
	}
	defer func() {
		if keyPath != "" {
			_ = os.Remove(keyPath)
		}
	}()
	hadProxyAuth := srv.Connection.ProxyAuth
	if err := s.applyConnection(srv, in.Connection); err != nil {
		return err
	}
	if err := s.persistProxyCredentials(srv, hadProxyAuth, func() error {
		return s.updateServerAndPassword(srv, in)
	}); err != nil {
		return err
	}
	keyPath = ""
	s.audit(srv.ID, srv.Alias, model.ActionUpdateServer, model.ResultSuccess, "修改服务器 "+srv.Alias, "")
	s.emitLog(model.LevelInfo, "", srv.ID, srv.Alias, "已更新服务器 "+srv.Alias)
	return nil
}

// DeleteServer 删除服务器。
func (s *Service) DeleteServer(id string) error {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	srv, err := s.servers.Get(id)
	if err != nil {
		return err
	}
	profiles, err := s.listDatabaseProfiles(id)
	if err != nil {
		return err
	}
	if err := s.servers.Delete(id); err != nil {
		return err
	}
	for _, profile := range profiles {
		s.closeDatabaseProfileSessions(id, profile.ID)
	}
	_ = s.vault.Delete(id)
	if srv.Connection.ProxyAuth {
		_ = s.vault.Delete(proxyCredentialKey(id))
	}
	s.audit(id, srv.Alias, model.ActionDeleteServer, model.ResultSuccess, "删除服务器 "+srv.Alias, "")
	s.emitLog(model.LevelInfo, "", id, srv.Alias, "已删除服务器 "+srv.Alias)
	return nil
}

// MoveServerToGroup 更新服务器所属分组，空字符串表示未分组。
func (s *Service) MoveServerToGroup(serverID, group string) error {
	return s.servers.MoveToGroup(serverID, group)
}

// ListServerGroups 返回显式创建的服务器分组。
func (s *Service) ListServerGroups() ([]string, error) {
	return s.servers.ListGroups()
}

// CreateServerGroup 创建可独立于服务器存在的分组。
func (s *Service) CreateServerGroup(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("请输入分组名称")
	}
	return s.servers.CreateGroup(name)
}

// RenameServerGroup updates a named group and its member servers.
func (s *Service) RenameServerGroup(oldName, newName string) error {
	if oldName == "" {
		return fmt.Errorf("未分组是系统分类，无法重命名")
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return fmt.Errorf("请输入分组名称")
	}
	return s.servers.RenameGroup(oldName, newName)
}

// ListServers 返回服务器列表（含绑定密钥）。
func (s *Service) ListServers() ([]model.ServerWithKeys, error) {
	servers, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	allKeys, err := s.keys.List()
	if err != nil {
		return nil, err
	}
	keyMap := map[string]model.Key{}
	for _, k := range allKeys {
		keyMap[k.ID] = k
	}

	out := make([]model.ServerWithKeys, 0, len(servers))
	for _, srv := range servers {
		bindings, err := s.bindings.ListByServer(srv.ID)
		if err != nil {
			return nil, err
		}
		item := model.ServerWithKeys{Server: srv, Keys: []model.Key{}}
		for _, b := range bindings {
			if k, ok := keyMap[b.KeyID]; ok {
				item.Keys = append(item.Keys, k)
			}
			if b.Primary {
				item.PrimaryKeyID = b.KeyID
				if k, ok := keyMap[b.KeyID]; ok {
					item.PrimaryFingerprint = shortFingerprint(k.Fingerprint)
				}
			}
		}
		users, err := s.ListServerUsers(srv.ID)
		if err != nil {
			return nil, err
		}
		known := map[string]bool{}
		for _, key := range item.Keys {
			known[key.ID] = true
		}
		for _, user := range users {
			for _, binding := range user.Keys {
				if key, ok := keyMap[binding.KeyID]; ok && !known[key.ID] {
					item.Keys = append(item.Keys, key)
					known[key.ID] = true
				}
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// GetServer 返回单台服务器详情。
func (s *Service) GetServer(id string) (*model.ServerWithKeys, error) {
	all, err := s.ListServers()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, fmt.Errorf("服务器不存在")
}

// shortFingerprint 取指纹前 8 位。
func shortFingerprint(fp string) string {
	fp = strings.TrimPrefix(fp, "SHA256:")
	if len(fp) <= 8 {
		return fp
	}
	return fp[:8]
}

// ImportServersInput CSV 批量导入的入参。
type ImportServersInput struct {
	// CSV 内容，格式：IP,端口,用户,密码,别名(可选),分组(可选)
	CSV string `json:"csv"`
	// DefaultGroup 默认分组
	DefaultGroup string `json:"defaultGroup"`
	// RememberPassword retained for compatibility; supplied passwords are always stored.
	RememberPassword bool `json:"rememberPassword"`
}

// ImportResult 批量导入结果。
type ImportResult struct {
	Success int      `json:"success"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors"`
}

// ImportServers 从 CSV 批量导入服务器。
func (s *Service) ImportServers(in ImportServersInput) (*ImportResult, error) {
	res := &ImportResult{Errors: []string{}}
	lines := strings.Split(strings.ReplaceAll(in.CSV, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lineNo := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cols := strings.Split(trimmed, ",")
		if len(cols) < 3 {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("第 %d 行: 格式不足（需要至少 IP,端口,用户）", lineNo))
			continue
		}
		host := strings.TrimSpace(cols[0])
		port := 22
		if p := strings.TrimSpace(cols[1]); p != "" {
			fmt.Sscanf(p, "%d", &port)
		}
		user := strings.TrimSpace(cols[2])
		password := ""
		if len(cols) > 3 {
			password = strings.TrimSpace(cols[3])
		}
		alias := ""
		if len(cols) > 4 {
			alias = strings.TrimSpace(cols[4])
		}
		group := in.DefaultGroup
		if len(cols) > 5 && strings.TrimSpace(cols[5]) != "" {
			group = strings.TrimSpace(cols[5])
		}
		if alias == "" {
			alias = fmt.Sprintf("%s-%d", host, port)
		}

		_, err := s.AddServer(ServerInput{
			Alias: alias, Host: host, Port: port, User: user, Group: group,
			Password: password, RememberPassword: in.RememberPassword,
		})
		if err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("第 %d 行 (%s): %v", lineNo, alias, err))
			continue
		}
		res.Success++
	}
	s.audit("", "", model.ActionImportServers, model.ResultSuccess,
		fmt.Sprintf("批量导入 %d 台成功 / %d 台失败", res.Success, res.Failed), "")
	return res, nil
}

// ExportSSHCfgInput 导出 ssh config 的入参。
type ExportSSHCfgInput struct {
	// ServerIDs 指定导出的服务器；为空则导出全部
	ServerIDs []string `json:"serverIds"`
}

// ExportSSHCfg 生成 ~/.ssh/config 片段。
func (s *Service) ExportSSHCfg(in ExportSSHCfgInput) (string, error) {
	servers, err := s.ListServers()
	if err != nil {
		return "", err
	}
	allKeys, err := s.keys.List()
	if err != nil {
		return "", err
	}
	keyMap := map[string]model.Key{}
	for _, k := range allKeys {
		keyMap[k.ID] = k
	}

	var sb strings.Builder
	sb.WriteString("# 由 TermFerry 生成\n")
	sb.WriteString("# 追加到 ~/.ssh/config 即可使用 ssh <别名> 登录\n\n")

	for _, srv := range servers {
		if len(in.ServerIDs) > 0 && !contains(in.ServerIDs, srv.ID) {
			continue
		}
		sb.WriteString(fmt.Sprintf("Host %s\n", srv.Alias))
		sb.WriteString(fmt.Sprintf("    HostName %s\n", srv.Host))
		sb.WriteString(fmt.Sprintf("    Port %d\n", srv.Port))
		sb.WriteString(fmt.Sprintf("    User %s\n", srv.User))
		if srv.PrimaryKeyID != "" {
			if k, ok := keyMap[srv.PrimaryKeyID]; ok && k.PrivateKeyPath != "" {
				sb.WriteString(fmt.Sprintf("    IdentityFile %s\n", k.PrivateKeyPath))
				sb.WriteString("    IdentitiesOnly yes\n")
			}
		}
		sb.WriteString("\n")
	}
	out := SanitizeText(sb.String())
	s.audit("", "", model.ActionExportConfig, model.ResultSuccess, "导出 ssh config 片段", "")
	return out, nil
}

// contains 判断切片是否包含某值。
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// --- 授权文件工具 ---

// TestKeyLoginInput 是「用指定密钥登录指定服务器」的入参。
type TestKeyLoginInput struct {
	// ServerID 目标服务器
	ServerID string `json:"serverId"`
	// KeyID 要测试的密钥
	KeyID string `json:"keyId"`
}

// TestKeyLogin 用指定的那一把密钥实际登录一次服务器。
//
// 这是给用户排查问题用的即时反馈：点一下就知道这把钥匙现在能不能用。
// 只做纯密钥认证，绝不回落密码 —— 否则「这把钥匙能用」会是假结论。
func (s *Service) TestKeyLogin(in TestKeyLoginInput) (*keytest.Result, error) {
	if in.ServerID == "" || in.KeyID == "" {
		return nil, fmt.Errorf("缺少服务器或密钥标识")
	}
	srv, err := s.servers.Get(in.ServerID)
	if err != nil {
		return nil, err
	}
	key, err := s.keys.Get(in.KeyID)
	if err != nil {
		return nil, err
	}

	target, err := s.connectionTarget(srv, nil)
	if err != nil {
		return nil, err
	}
	res := s.tester.Test(srv, key, target)

	// 审计与日志：谁在什么时候用哪把钥匙测了哪台机器
	result := model.ResultFailure
	if res.Success {
		result = model.ResultSuccess
	}
	s.audit(srv.ID, srv.Alias, model.ActionTestKey, result, res.Message, res.Detail)
	level := model.LevelError
	if res.Success {
		level = model.LevelSuccess
	}
	s.emitLog(level, "", srv.ID, srv.Alias, res.Message)

	return &res, nil
}

// ListAuthorizedKeys 读取远端某账号的 authorized_keys 指纹列表。
func (s *Service) ListAuthorizedKeys(serverID string) ([]string, error) {
	srv, err := s.servers.Get(serverID)
	if err != nil {
		return nil, err
	}
	conn, err := s.dialWithAnyAuth(srv, "")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	out, _, err := conn.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		return nil, err
	}
	return authkeys.ListFingerprints(out), nil
}

// dialWithAnyAuth 用旧私钥或本地保存的密码建立连接。
func (s *Service) dialWithAnyAuth(srv *model.Server, password string) (*sshx.Client, error) {
	target, err := s.connectionTarget(srv, nil)
	if err != nil {
		return nil, err
	}
	if srv.Connection.AuthMode != "" {
		method, err := s.configureAuth(srv, &target, password, nil)
		if err != nil {
			return nil, err
		}
		return sshx.Connect(target, sshx.Options{AuthMethod: method, ExpectedHostKey: srv.HostKeyFingerprint})
	}
	target.Password = password
	opts := sshx.Options{
		AuthMethod: sshx.AuthPassword, ExpectedHostKey: srv.HostKeyFingerprint,
		Timeout: 15 * time.Second,
	}
	// 先试主密钥
	if primaryKeyID, err := s.bindings.PrimaryKeyID(srv.ID); err == nil && primaryKeyID != "" {
		if k, err := s.keys.Get(primaryKeyID); err == nil && k.PrivateKeyPath != "" {
			t2 := target
			t2.PrivateKeyPath = k.PrivateKeyPath
			o2 := opts
			o2.AuthMethod = sshx.AuthPublicKey
			if c, err := sshx.Connect(t2, o2); err == nil {
				return c, nil
			}
		}
	}
	if password == "" {
		if pw, err := s.vault.Retrieve(srv.ID); err == nil {
			password = pw
		}
	}
	if password == "" {
		return nil, fmt.Errorf("无法连接：没有可用私钥或已保存的密码")
	}
	target.Password = password
	return sshx.Connect(target, opts)
}

// dialForProvision 建立「开通密钥登录」所需的连接。
//
// 凭据按以下顺序尝试，避免让用户重复输入已经给过的密码：
//  1. 本次输入的密码（用户显式填写，最准确）；
//  2. 已绑定的主密钥（这台机器之前已经开通过密钥登录的情况）；
//  3. 本地凭据库里保存的密码（添加服务器时勾选了「记住密码」的情况）。
//
// 三种都没有时才报错，并提示用户该怎么做。
func (s *Service) dialForProvision(srv *model.Server, target sshx.Target, password string) (*sshx.Client, error) {
	target.Password = password
	opts := sshx.Options{
		AuthMethod: sshx.AuthPassword,
		Timeout:    20 * time.Second,
	}
	if srv.HostKeyFingerprint != "" {
		// 已经记录过主机密钥，改为严格校验，防止中间人
		opts.ExpectedHostKey = srv.HostKeyFingerprint
	} else {
		// 首次连接采用 TOFU：记录主机密钥指纹
		opts.RecordHostKey = func(fp string) error {
			srv.HostKeyFingerprint = fp
			return s.servers.UpdateStatus(srv)
		}
	}

	// 1) 本次输入的密码
	if password != "" {
		if c, err := sshx.Connect(target, opts); err == nil {
			return c, nil
		}
	}

	if srv.Connection.AuthMode == "key" || srv.Connection.AuthMode == "credential" {
		configured := target
		method, err := s.configureAuth(srv, &configured, "", nil)
		if err == nil {
			configuredOptions := opts
			configuredOptions.AuthMethod = method
			if c, err := sshx.Connect(configured, configuredOptions); err == nil {
				return c, nil
			}
		}
	}

	// 2) 已绑定的主密钥
	if primaryKeyID, err := s.bindings.PrimaryKeyID(srv.ID); err == nil && primaryKeyID != "" {
		if k, err := s.keys.Get(primaryKeyID); err == nil && k.PrivateKeyPath != "" {
			t2 := target
			t2.PrivateKeyPath = k.PrivateKeyPath
			o2 := opts
			o2.AuthMethod = sshx.AuthPublicKey
			if c, err := sshx.Connect(t2, o2); err == nil {
				return c, nil
			}
		}
	}

	// 3) 本机保存的密码
	if pw, err := s.vault.Retrieve(srv.ID); err == nil && pw != "" {
		t3 := target
		t3.Password = pw
		if c, err := sshx.Connect(t3, opts); err == nil {
			return c, nil
		}
	}

	return nil, fmt.Errorf(
		"无法连接 %s@%s:%d：请填写该机器的登录密码，或在添加服务器时勾选「记住密码」存入本地凭据库",
		srv.User, srv.Host, srv.Port)
}

// RenameServer changes only the display name, preserving connection and security settings.
func (s *Service) RenameServer(id, alias string) error {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return fmt.Errorf("别名不能为空")
	}
	if _, err := s.servers.Get(id); err != nil {
		return err
	}
	return s.servers.Rename(id, alias)
}
