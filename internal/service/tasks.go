package service

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"termferry/internal/health"
	"termferry/internal/model"
	"termferry/internal/provision"
	"termferry/internal/rotate"
)

// ProvisionInput 开通密钥登录的入参。
type ProvisionInput struct {
	ServerID string `json:"serverId"`
	KeyID    string `json:"keyId"`
	// Password 首次连接用的密码（可用本地凭据库中的）
	Password string `json:"password"`
	// DisablePasswordLogin 验证通过后关闭密码登录
	DisablePasswordLogin bool `json:"disablePasswordLogin"`
	// SetPrimary 是否把该密钥设为主密钥
	SetPrimary bool `json:"setPrimary"`
}

// ProvisionResult 开通结果。
type ProvisionResult struct {
	Success bool                   `json:"success"`
	Message string                 `json:"message"`
	Steps   []provision.StepResult `json:"steps"`
	// PasswordAuthState 密码登录最终状态
	PasswordAuthState string `json:"passwordAuthState"`
	// RolledBack 是否发生回滚
	RolledBack bool `json:"rolledBack"`
}

// Provision 对单台服务器开通密钥登录。
func (s *Service) Provision(in ProvisionInput) (*ProvisionResult, error) {
	srv, err := s.servers.Get(in.ServerID)
	if err != nil {
		return nil, err
	}
	key, err := s.keys.Get(in.KeyID)
	if err != nil {
		return nil, err
	}

	log := func(level model.LogLevel, msg string) {
		s.emitLog(level, "", srv.ID, srv.Alias, msg)
	}

	// 1) 建立连接
	// 凭据优先级：本次输入的密码 → 已绑定的主密钥 → 本地凭据库里保存的密码。
	// 这样「添加服务器时勾了记住密码」或「之前已经开通过密钥登录」的场景
	// 都不需要再输入一次密码。
	target, err := s.connectionTarget(srv, nil)
	if err != nil {
		return &ProvisionResult{Success: false, Message: err.Error()}, nil
	}
	conn, err := s.dialForProvision(srv, target, in.Password)
	if err != nil {
		s.audit(srv.ID, srv.Alias, model.ActionProvision, model.ResultFailure, "开通失败", err.Error())
		log(model.LevelError, "连接失败: "+err.Error())
		return &ProvisionResult{Success: false, Message: err.Error()}, nil
	}
	defer conn.Close()

	// 2) 执行开通流水线
	prov := &provision.Provisioner{
		ConfigEditor: s.editor,
	}
	res := prov.Run(conn, target, provision.Options{
		Key:                  key,
		DisablePasswordLogin: in.DisablePasswordLogin,
		BackupDir:            s.dataDir,
		Log:                  log,
	})

	out := &ProvisionResult{
		Success:           res.Success,
		Message:           res.Message,
		Steps:             res.Steps,
		PasswordAuthState: res.PasswordAuthState,
		RolledBack:        res.RolledBack,
	}

	if !res.Success {
		s.audit(srv.ID, srv.Alias, model.ActionProvision, model.ResultFailure, "开通失败", res.Message)
		return out, nil
	}

	// 3) 写入绑定关系
	existing, err := s.bindings.ListByServer(srv.ID)
	if err != nil {
		return nil, err
	}
	alreadyBound := false
	for _, b := range existing {
		if b.KeyID == key.ID {
			alreadyBound = true
			break
		}
	}
	if !alreadyBound {
		b := &model.Binding{
			ID:          uuid.NewString(),
			ServerID:    srv.ID,
			KeyID:       key.ID,
			Primary:     in.SetPrimary || len(existing) == 0,
			InstalledAt: time.Now(),
		}
		if err := s.bindings.Create(b); err != nil {
			return nil, err
		}
	}
	if in.SetPrimary {
		if err := s.bindings.SetPrimary(srv.ID, key.ID); err != nil {
			return nil, err
		}
	}
	_ = s.bindings.MarkVerified(srv.ID, key.ID, time.Now())

	// 4) 更新服务器状态
	srv.LastVerifiedAt = ptr(time.Now())
	srv.PasswordLoginDisabled = res.PasswordAuthDisabled
	srv.PasswordAuthState = res.PasswordAuthState
	srv.LastCheckStatus = "ok"
	srv.LastCheckMessage = "密钥登录已开通"
	srv.LastCheckAt = ptr(time.Now())
	var connection *model.ConnectionSettings
	if res.PasswordAuthDisabled {
		switch srv.Connection.AuthMode {
		case "password", "ask", "credential", "interactive":
			cfg := srv.Connection
			cfg.AuthMode, cfg.KeyID, cfg.CredentialServerID = "key", key.ID, ""
			cfg.PrivateKeyPath = ""
			connection = &cfg
		}
	}
	if err := s.servers.UpdateStatusAndConnection(srv, connection); err != nil {
		return nil, err
	}

	action := model.ActionProvision
	msg := "密钥登录已开通"
	if in.DisablePasswordLogin {
		action = model.ActionDisablePass
		msg = "密钥登录已开通，密码登录已关闭"
	}
	s.audit(srv.ID, srv.Alias, action, model.ResultSuccess, msg, key.Fingerprint)
	log(model.LevelSuccess, msg+"，已记录绑定关系")
	return out, nil
}

// RotateInput 换钥的入参。
type RotateInput struct {
	ServerIDs []string `json:"serverIds"`
	NewKeyID  string   `json:"newKeyId"`
	// Passwords 可选：为每台机器提供密码（key=serverID）
	Passwords map[string]string `json:"passwords"`
}

// RotateResult 换钥结果。
type RotateResult struct {
	Results []rotate.Result `json:"results"`
	Success int             `json:"success"`
	Failed  int             `json:"failed"`
}

// Rotate 对多台机器执行换钥（先加后减）。
func (s *Service) Rotate(in RotateInput) (*RotateResult, error) {
	newKey, err := s.keys.Get(in.NewKeyID)
	if err != nil {
		return nil, err
	}
	out := &RotateResult{Results: []rotate.Result{}}

	for _, sid := range in.ServerIDs {
		srv, err := s.servers.Get(sid)
		if err != nil {
			continue
		}
		// 取旧密钥
		var oldKey *model.Key
		if pkID, err := s.bindings.PrimaryKeyID(sid); err == nil && pkID != "" {
			if k, err := s.keys.Get(pkID); err == nil {
				oldKey = k
			}
		}

		password := in.Passwords[sid]
		if password == "" {
			if pw, err := s.vault.Retrieve(sid); err == nil {
				password = pw
			}
		}

		target, routeErr := s.connectionTarget(srv, nil)
		if routeErr != nil {
			out.Results = append(out.Results, rotate.Result{ServerID: srv.ID, ServerName: srv.Alias, Message: routeErr.Error()})
			out.Failed++
			continue
		}
		res := s.rotator.Rotate(rotate.Target{
			Server: *srv, OldKey: oldKey, NewKey: newKey, Password: password, Connection: &target,
		}, func(level model.LogLevel, msg string) {
			s.emitLog(level, "", srv.ID, srv.Alias, msg)
		})
		out.Results = append(out.Results, res)
		if res.Success {
			out.Success++
			// 更新绑定：移除旧绑定，建立新绑定
			if oldKey != nil && oldKey.ID != newKey.ID {
				_ = s.bindings.Delete(srv.ID, oldKey.ID)
			}
			exists := false
			bindings, _ := s.bindings.ListByServer(srv.ID)
			for _, b := range bindings {
				if b.KeyID == newKey.ID {
					exists = true
					break
				}
			}
			if !exists {
				_ = s.bindings.Create(&model.Binding{
					ID: uuid.NewString(), ServerID: srv.ID, KeyID: newKey.ID,
					Primary: true, InstalledAt: time.Now(),
				})
			} else {
				_ = s.bindings.SetPrimary(srv.ID, newKey.ID)
			}
			_ = s.bindings.MarkVerified(srv.ID, newKey.ID, time.Now())
			srv.LastVerifiedAt = ptr(time.Now())
			var connection *model.ConnectionSettings
			if oldKey != nil && srv.Connection.AuthMode == "key" && srv.Connection.KeyID == oldKey.ID {
				cfg := srv.Connection
				cfg.KeyID = newKey.ID
				connection = &cfg
			}
			_ = s.servers.UpdateStatusAndConnection(srv, connection)
			s.audit(srv.ID, srv.Alias, model.ActionRotate, model.ResultSuccess, "换钥完成", res.Message)
		} else {
			out.Failed++
			s.audit(srv.ID, srv.Alias, model.ActionRotate, model.ResultFailure, "换钥失败", res.Message)
		}
	}
	return out, nil
}

// CheckResult 体检结果。
type CheckResult struct {
	Results []health.Result `json:"results"`
	Success int             `json:"success"`
	Failed  int             `json:"failed"`
	// Alerts 需要告警的条目（密码登录被重开等）
	Alerts []health.Result `json:"alerts"`
}

// CheckAll 对全部（或指定）服务器执行体检。
func (s *Service) CheckAll(serverIDs []string) (*CheckResult, error) {
	servers, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	out := &CheckResult{Results: []health.Result{}, Alerts: []health.Result{}}

	for _, srv := range servers {
		if len(serverIDs) > 0 && !contains(serverIDs, srv.ID) {
			continue
		}
		var key *model.Key
		if pkID, err := s.bindings.PrimaryKeyID(srv.ID); err == nil && pkID != "" {
			if k, err := s.keys.Get(pkID); err == nil {
				key = k
			}
		}
		srvPtr := &srv
		target, routeErr := s.connectionTarget(srvPtr, nil)
		var res health.Result
		if routeErr != nil {
			res = health.Result{ServerID: srv.ID, Server: srv.Alias, Status: health.StatusError, CheckedAt: time.Now(), Message: routeErr.Error()}
		} else {
			res = s.checker.Check(srvPtr, key, target)
		}
		out.Results = append(out.Results, res)

		// 更新服务器体检状态
		srvPtr.LastCheckAt = ptr(res.CheckedAt)
		srvPtr.LastCheckStatus = string(res.Status)
		srvPtr.LastCheckMessage = res.Message
		if res.PasswordAuthState != "" && res.PasswordAuthState != "unknown" {
			srvPtr.PasswordAuthState = res.PasswordAuthState
			// 注意：PasswordLoginDisabled 表示"我们期望密码登录处于关闭状态"，
			// 它记录的是用户/本工具的意图，而不是探测到的瞬时状态。
			// 若在这里把它改成 false，一旦密码登录被外部重新打开，
			// 后续体检就不会再触发告警（告警条件依赖这个标记），告警将只响一次。
			// 因此只有用户显式执行"开启密码登录"时才重置它。
		}
		_ = s.servers.UpdateStatus(srvPtr)

		switch res.Status {
		case health.StatusOK:
			out.Success++
		case health.StatusPasswordReopened:
			out.Failed++
			out.Alerts = append(out.Alerts, res)
			s.audit(srv.ID, srv.Alias, model.ActionHealthCheck, model.ResultFailure, "告警: 密码登录被重新打开", res.Message)
			s.emitLog(model.LevelError, "", srv.ID, srv.Alias, "["+srv.Alias+"] "+res.Message)
		default:
			out.Failed++
			s.audit(srv.ID, srv.Alias, model.ActionHealthCheck, model.ResultFailure, "体检未通过", res.Message)
			s.emitLog(model.LevelWarn, "", srv.ID, srv.Alias, "["+srv.Alias+"] "+res.Message)
		}
	}
	return out, nil
}

// --- 批量任务 ---

// BatchInput 批量任务的入参。
type BatchInput struct {
	Kind      string            `json:"kind"` // provision / rotate / check
	ServerIDs []string          `json:"serverIds"`
	KeyID     string            `json:"keyId"`
	Passwords map[string]string `json:"passwords"`
	// DisablePasswordLogin 批量开通时是否关闭密码登录
	DisablePasswordLogin bool `json:"disablePasswordLogin"`
}

// StartBatch 启动一个批量任务。
func (s *Service) StartBatch(in BatchInput) (*model.Task, error) {
	taskID := uuid.NewString()
	task := &model.Task{
		ID:        taskID,
		Kind:      in.Kind,
		State:     model.TaskRunning,
		Total:     len(in.ServerIDs),
		StartedAt: time.Now(),
	}
	s.mu.Lock()
	s.tasks[taskID] = task
	s.cancel[taskID] = false
	s.mu.Unlock()

	s.emitLog(model.LevelInfo, taskID, "", "", fmt.Sprintf("开始批量任务: %s，共 %d 台", in.Kind, task.Total))

	go func() {
		defer func() {
			s.mu.Lock()
			task.EndedAt = ptr(time.Now())
			if task.State == model.TaskRunning {
				task.State = model.TaskSuccess
			}
			task.Summary = fmt.Sprintf("成功 %d，失败 %d", task.Total-task.Failed, task.Failed)
			s.mu.Unlock()
			s.emitLog(model.LevelInfo, taskID, "", "", "批量任务结束: "+task.Summary)
		}()

		switch in.Kind {
		case "provision":
			s.batchProvision(taskID, in)
		case "rotate":
			s.batchRotate(taskID, in)
		case "check":
			s.batchCheck(taskID, in)
		default:
			s.mu.Lock()
			task.State = model.TaskFailed
			s.mu.Unlock()
			s.emitLog(model.LevelError, taskID, "", "", "未知任务类型: "+in.Kind)
		}
	}()

	return task, nil
}

// batchProvision 批量开通。
func (s *Service) batchProvision(taskID string, in BatchInput) {
	for _, sid := range in.ServerIDs {
		if s.isCancelled(taskID) {
			return
		}
		password := in.Passwords[sid]
		res, err := s.Provision(ProvisionInput{
			ServerID: sid, KeyID: in.KeyID, Password: password,
			DisablePasswordLogin: in.DisablePasswordLogin, SetPrimary: true,
		})
		s.mu.Lock()
		if t, ok := s.tasks[taskID]; ok {
			if err != nil || res == nil || !res.Success {
				t.Failed++
			}
		}
		s.mu.Unlock()
		s.updateTaskProgress(taskID)
	}
}

// batchRotate 批量换钥。
func (s *Service) batchRotate(taskID string, in BatchInput) {
	for _, sid := range in.ServerIDs {
		if s.isCancelled(taskID) {
			return
		}
		password := in.Passwords[sid]
		res, err := s.Rotate(RotateInput{
			ServerIDs: []string{sid}, NewKeyID: in.KeyID,
			Passwords: map[string]string{sid: password},
		})
		s.mu.Lock()
		if t, ok := s.tasks[taskID]; ok {
			if err != nil || res == nil || res.Failed > 0 {
				t.Failed++
			}
		}
		s.mu.Unlock()
		s.updateTaskProgress(taskID)
	}
}

// batchCheck 批量体检。
func (s *Service) batchCheck(taskID string, in BatchInput) {
	for _, sid := range in.ServerIDs {
		if s.isCancelled(taskID) {
			return
		}
		res, err := s.CheckAll([]string{sid})
		s.mu.Lock()
		if t, ok := s.tasks[taskID]; ok {
			if err != nil || res == nil || res.Failed > 0 {
				t.Failed++
			}
		}
		s.mu.Unlock()
		s.updateTaskProgress(taskID)
	}
}

// updateTaskProgress 更新任务进度。
func (s *Service) updateTaskProgress(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tasks[taskID]; ok {
		t.Completed = t.Completed + 1
	}
}

// isCancelled 判断任务是否被取消。
func (s *Service) isCancelled(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancel[taskID]
}

// CancelTask 取消批量任务。
func (s *Service) CancelTask(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel[taskID] = true
	if t, ok := s.tasks[taskID]; ok {
		t.State = model.TaskCancelled
	}
}

// ListTasks 返回所有任务。
func (s *Service) ListTasks() []model.Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, *t)
	}
	return out
}

// GetTask 返回单个任务。
func (s *Service) GetTask(taskID string) (*model.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tasks[taskID]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("任务不存在")
}

// ptr 返回时间指针。
func ptr(t time.Time) *time.Time { return &t }

// --- 定时调度 ---

// ScheduleConfig 定时体检配置。
type ScheduleConfig struct {
	// Enabled 是否启用
	Enabled bool `json:"enabled"`
	// Cron 表达式（5 段）
	Cron string `json:"cron"`
}

// GetSchedule 返回当前定时配置。
func (s *Service) GetSchedule() ScheduleConfig {
	return ScheduleConfig{
		Enabled: s.settings.Get("schedule_enabled", "false") == "true",
		Cron:    s.settings.Get("schedule_cron", "0 3 * * *"),
	}
}

// SetSchedule 设置定时体检。
func (s *Service) SetSchedule(cfg ScheduleConfig) error {
	s.settings.Set("schedule_enabled", boolStr(cfg.Enabled))
	s.settings.Set("schedule_cron", cfg.Cron)
	s.loadSchedule()
	return nil
}

// loadSchedule 按配置重新加载定时任务。
func (s *Service) loadSchedule() {
	// 移除已有的调度条目
	s.mu.Lock()
	if s.scheduleID != 0 {
		s.cron.Remove(s.scheduleID)
		s.scheduleID = 0
	}
	s.mu.Unlock()
	cfg := s.GetSchedule()
	if !cfg.Enabled {
		return
	}
	entryID, err := s.cron.AddFunc(cfg.Cron, func() {
		s.emitLog(model.LevelInfo, "", "", "", "定时体检开始")
		res, err := s.CheckAll(nil)
		if err == nil && len(res.Alerts) > 0 {
			s.emitLog(model.LevelError, "", "", "", fmt.Sprintf("定时体检发现 %d 条告警", len(res.Alerts)))
		}
	})
	if err != nil {
		s.emitLog(model.LevelError, "", "", "", "定时表达式无效: "+err.Error())
		return
	}
	s.mu.Lock()
	s.scheduleID = entryID
	s.mu.Unlock()
}

// boolStr 把布尔转成字符串。
func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// --- 日志与审计 ---

// RecentLogs 返回最近的执行日志。
func (s *Service) RecentLogs(limit int) ([]model.LogEntry, error) {
	logs, err := s.logs.Recent(limit)
	for i := range logs {
		entry := &logs[i]
		entry.TaskID, entry.ServerID = SanitizeText(entry.TaskID), SanitizeText(entry.ServerID)
		entry.Server, entry.Message = SanitizeText(entry.Server), SanitizeText(entry.Message)
	}
	return logs, err
}

// RecentAudit 返回最近的审计记录。
func (s *Service) RecentAudit(limit int) ([]model.AuditLog, error) {
	logs, err := s.auditRepo.List(limit)
	for i := range logs {
		entry := &logs[i]
		entry.ServerID, entry.ServerName = SanitizeText(entry.ServerID), SanitizeText(entry.ServerName)
		entry.Message, entry.Detail = SanitizeText(entry.Message), sanitizeAuditDetail(entry.Detail)
	}
	return logs, err
}

// ClearHistory removes persisted audit and execution history together.
func (s *Service) ClearHistory() error {
	return s.db.ClearOperationalHistory()
}

// VaultAvailable 检测本地凭据库是否可用。
func (s *Service) VaultAvailable() bool {
	return s.credentials.Available()
}

// SavePassword 把密码存入本地凭据库。
func (s *Service) SavePassword(serverID, password string) error {
	return s.vault.Store(serverID, password)
}

// ForgetPassword 从本地凭据库删除密码。
func (s *Service) ForgetPassword(serverID string) error {
	return s.vault.Delete(serverID)
}

// HasPassword 判断本地凭据库中是否保存了密码。
func (s *Service) HasPassword(serverID string) bool {
	return s.vault.Has(serverID)
}

// RevealPassword 读取本地凭据库中保存的密码明文。
//
// 仅供本机管理界面「查看/复制已保存的密码」使用：
// 前端默认以掩码显示，用户主动点击才展示明文。
func (s *Service) RevealPassword(serverID string) (string, error) {
	return s.vault.Retrieve(serverID)
}

// normalizeAlias 规范化别名（保留字母数字、连字符、下划线）。
func normalizeAlias(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			sb.WriteRune(r)
		default:
			sb.WriteRune('-')
		}
	}
	return sb.String()
}

// Ensure 用 sync.Once 保证只执行一次。
var once sync.Once
