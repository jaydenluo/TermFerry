package workspace

import (
	"errors"
	"fmt"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/keytest"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/vault"
)

// --- 密钥 ---

// ListKeys 返回全部密钥。
func (a *Workspace) ListKeys() ([]model.Key, error) { return a.svc.ListKeys() }

// CreateKey 生成新密钥。
func (a *Workspace) CreateKey(in service.CreateKeyInput) (*model.Key, error) {
	return a.svc.CreateKey(in)
}

// ImportKey 导入已有私钥。
func (a *Workspace) ImportKey(in service.ImportKeyInput) (*model.Key, error) {
	return a.svc.ImportKey(in)
}

// DeleteKey 删除密钥。
func (a *Workspace) DeleteKey(keyID string) error { return a.svc.DeleteKey(keyID) }

// CopyPrivateKey 读取选定密钥的私钥文件并写入系统剪贴板。
func (a *Workspace) CopyPrivateKey(keyID string) error {
	content, err := a.svc.ReadPrivateKey(keyID)
	if err != nil {
		return err
	}
	if err := wailsruntime.ClipboardSetText(a.ctx(), content); err != nil {
		return fmt.Errorf("复制私钥失败: %w", err)
	}
	return nil
}

// GetKeyUsage 反查密钥使用情况。
func (a *Workspace) GetKeyUsage(keyID string) (*service.KeyUsage, error) {
	return a.svc.GetKeyUsage(keyID)
}

// UpdateKeyNote 更新密钥备注。
func (a *Workspace) UpdateKeyNote(keyID, note string) error { return a.svc.UpdateKeyNote(keyID, note) }

// UpdateKeyOptions 更新密钥的使用限制（authorized_keys 前置选项）。
func (a *Workspace) UpdateKeyOptions(keyID, options string) error {
	return a.svc.UpdateKeyOptions(keyID, options)
}

// --- 服务器 ---

// ListServers 返回服务器列表。
func (a *Workspace) ListServers() ([]model.ServerWithKeys, error) { return a.svc.ListServers() }

// MoveServerToGroup 移动服务器到指定分组。
func (a *Workspace) MoveServerToGroup(id, group string) error {
	return a.svc.MoveServerToGroup(id, group)
}

// ListServerGroups 返回显式创建的服务器分组。
func (a *Workspace) ListServerGroups() ([]string, error) { return a.svc.ListServerGroups() }

// CreateServerGroup 新建服务器分组。
func (a *Workspace) CreateServerGroup(name string) error { return a.svc.CreateServerGroup(name) }

func (a *Workspace) RenameServerGroup(oldName, newName string) error {
	return a.svc.RenameServerGroup(oldName, newName)
}

// GetServer 返回服务器详情。
func (a *Workspace) GetServer(id string) (*model.ServerWithKeys, error) { return a.svc.GetServer(id) }

// AddServer 新增服务器。
func (a *Workspace) AddServer(in service.ServerInput) (*model.Server, error) {
	return a.svc.AddServer(in)
}

// UpdateServer 修改服务器。
func (a *Workspace) UpdateServer(in service.ServerInput) error { return a.svc.UpdateServer(in) }

func (a *Workspace) RenameServer(id, alias string) error { return a.svc.RenameServer(id, alias) }

func (a *Workspace) SetServerDefaultPath(serverID, directory string) error {
	return a.svc.SetServerDefaultPath(serverID, directory)
}

// DeleteServer 删除服务器。
func (a *Workspace) DeleteServer(id string) error { return a.svc.DeleteServer(id) }

// ImportServers 从 CSV 批量导入。
func (a *Workspace) ImportServers(in service.ImportServersInput) (*service.ImportResult, error) {
	return a.svc.ImportServers(in)
}

// ListAuthorizedKeys 读取远端 authorized_keys 指纹列表。
func (a *Workspace) ListAuthorizedKeys(serverID string) ([]string, error) {
	return a.svc.ListAuthorizedKeys(serverID)
}

// TestKeyLogin 用指定密钥实际登录一次服务器，验证这把钥匙现在能不能用。
func (a *Workspace) TestKeyLogin(in service.TestKeyLoginInput) (*keytest.Result, error) {
	return a.svc.TestKeyLogin(in)
}

// --- 操作 ---

// Provision 开通密钥登录。
func (a *Workspace) Provision(in service.ProvisionInput) (*service.ProvisionResult, error) {
	return a.svc.Provision(in)
}

// EnablePasswordLogin 重新开启服务器的密码登录。
func (a *Workspace) EnablePasswordLogin(in service.EnablePasswordLoginInput) (*service.ProvisionResult, error) {
	return a.svc.EnablePasswordLogin(in)
}

// Rotate 执行换钥。
func (a *Workspace) Rotate(in service.RotateInput) (*service.RotateResult, error) {
	return a.svc.Rotate(in)
}

// CheckAll 执行体检。
func (a *Workspace) CheckAll(serverIDs []string) (*service.CheckResult, error) {
	return a.svc.CheckAll(serverIDs)
}

// StartBatch 启动批量任务。
func (a *Workspace) StartBatch(in service.BatchInput) (*model.Task, error) {
	return a.svc.StartBatch(in)
}

// CancelTask 取消批量任务。
func (a *Workspace) CancelTask(taskID string) { a.svc.CancelTask(taskID) }

// ListTasks 返回任务列表。
func (a *Workspace) ListTasks() []model.Task { return a.svc.ListTasks() }

// GetTask 返回单个任务。
func (a *Workspace) GetTask(taskID string) (*model.Task, error) { return a.svc.GetTask(taskID) }

// --- 导出与设置 ---

// ExportSSHCfg 生成 ssh config 片段。
func (a *Workspace) ExportSSHCfg(in service.ExportSSHCfgInput) (string, error) {
	return a.svc.ExportSSHCfg(in)
}

// GetSchedule 返回定时配置。
func (a *Workspace) GetSchedule() service.ScheduleConfig { return a.svc.GetSchedule() }

// SetSchedule 设置定时体检。
func (a *Workspace) SetSchedule(cfg service.ScheduleConfig) error { return a.svc.SetSchedule(cfg) }

// RecentLogs 返回最近日志。
func (a *Workspace) RecentLogs(limit int) ([]model.LogEntry, error) { return a.svc.RecentLogs(limit) }

// RecentAudit 返回最近审计记录。
func (a *Workspace) RecentAudit(limit int) ([]model.AuditLog, error) { return a.svc.RecentAudit(limit) }
func (a *Workspace) ClearHistory() error                             { return a.svc.ClearHistory() }

// VaultAvailable 检测本地凭据库是否可用。
func (a *Workspace) VaultAvailable() bool { return a.svc.VaultAvailable() }

// SavePassword 保存密码到本地凭据库。
func (a *Workspace) SavePassword(serverID, password string) error {
	return a.svc.SavePassword(serverID, password)
}

// ForgetPassword 从本地凭据库删除密码。
func (a *Workspace) ForgetPassword(serverID string) error {
	return a.svc.ForgetPassword(serverID)
}

// HasPassword 判断是否已保存密码。
func (a *Workspace) HasPassword(serverID string) bool { return a.svc.HasPassword(serverID) }

// RevealPassword 读取本地凭据库中保存的密码明文（供管理界面掩码/明文切换）。
func (a *Workspace) RevealPassword(serverID string) (string, error) {
	return a.svc.RevealPassword(serverID)
}

func (a *Workspace) RevealProxyPassword(serverID string) (string, error) {
	return a.svc.RevealProxyPassword(serverID)
}

// CopyServerConnection copies the saved server profile directly to the system clipboard.
func (a *Workspace) CopyServerConnection(serverID string) error {
	server, err := a.svc.GetServer(serverID)
	if err != nil {
		return err
	}
	password, err := a.svc.RevealPassword(serverID)
	var missing *vault.ErrNotFound
	if err != nil && !errors.As(err, &missing) {
		return err
	}
	text := fmt.Sprintf("名称: %s\n地址: %s\n端口: %d\n用户: %s\n密码: %s",
		server.Alias, server.Host, server.Port, server.User, password)
	return wailsruntime.ClipboardSetText(a.ctx(), text)
}

func (a *Workspace) PreviewServerImport(text, defaultGroup string) ([]service.ServerImportRow, error) {
	return a.svc.PreviewServerImport(text, defaultGroup)
}

func (a *Workspace) ImportServerText(input service.ServerTextImportInput) (*service.ServerTextImportResult, error) {
	return a.svc.ImportServerText(input)
}
