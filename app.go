package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/keytest"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
	"termferry/internal/terminal"
	"termferry/internal/update"
	"termferry/internal/vault"
)

// App 是 Wails 绑定层，负责把 service 的能力暴露给前端。
type App struct {
	ctx              context.Context
	svc              *service.Service
	authReplies      sync.Map
	connectionTests  sync.Map
	rsyncInstalls    sync.Map
	codexInstalls    sync.Map
	dockerQueries    sync.Map
	databaseRequests sync.Map
	transfers        workspaceTransferQueue

	updateMu         sync.Mutex
	updateCtx        context.Context
	cancelUpdate     context.CancelFunc
	checkedUpdate    update.Release
	preparedUpdate   *update.Prepared
	updateRestarting bool
	// termServer 终端 WebSocket 服务，供前端 xterm.js 连接
	termServer *terminal.Server
}

// NewApp 创建应用实例。
func NewApp(svc *service.Service) *App {
	return &App{svc: svc}
}

// SetWindowAppearance 同步原生窗口的主题。
func (a *App) SetWindowAppearance(theme string) {
	setWindowAppearance(a.ctx, theme == "dark")
}

// StartTerminalServer 启动终端 WebSocket 服务（本地随机端口）。
func (a *App) StartTerminalServer() error {
	// Wails sets this only when the desktop WebView uses its development asset server.
	var assetPort string
	if a.ctx != nil {
		assetPort, _ = a.ctx.Value("assetserverport").(string)
	}
	srv := terminal.New(func(id string) (terminal.Stream, bool) {
		stream, ok := a.svc.GetTerminalStream(id)
		if !ok {
			return nil, false
		}
		return stream, true
	}, assetPort)
	addr, err := srv.Start()
	if err != nil {
		return err
	}
	a.termServer = srv
	fmt.Printf("终端 WebSocket 服务已启动: %s\n", addr)
	return nil
}

// StopTerminalServer 关闭终端 WebSocket 服务。
func (a *App) StopTerminalServer() {
	if a.termServer != nil {
		a.termServer.Stop()
		a.termServer = nil
	}
}

// startup 应用启动时初始化。
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.updateCtx, a.cancelUpdate = context.WithCancel(ctx)
	sshx.SetHostKeyVerifier(func(address, fingerprint string) error {
		return a.svc.VerifyHostKey(address, fingerprint, func() (bool, error) {
			answer, err := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
				Type:          wailsruntime.QuestionDialog,
				Title:         "SSH host key · SSH 主机密钥",
				Message:       fmt.Sprintf("%s\n%s\n\n请通过可信渠道核对指纹，确认后继续连接。\nVerify the fingerprint through a trusted channel before connecting.", address, fingerprint),
				Buttons:       []string{"No", "Yes"},
				DefaultButton: "No",
				CancelButton:  "No",
			})
			return answer == "Yes", err
		})
	})
	// 订阅日志流：后端每产生一条日志就推给前端
	a.svc.SetLogListener(func(entry model.LogEntry) {
		if a.ctx != nil {
			emitLog(a.ctx, entry)
		}
	})

	// 启动终端 WebSocket 服务（本地随机端口，供 xterm.js 连接）
	if err := a.StartTerminalServer(); err != nil {
		fmt.Fprintf(os.Stderr, "启动终端通道失败: %v\n", err)
	}
}

// shutdown 应用退出时清理。
func (a *App) shutdown(ctx context.Context) {
	a.closeUpdate()
	a.StopTerminalServer()
	_ = a.svc.Close()
}

// --- 密钥 ---

// ListKeys 返回全部密钥。
func (a *App) ListKeys() ([]model.Key, error) { return a.svc.ListKeys() }

// CreateKey 生成新密钥。
func (a *App) CreateKey(in service.CreateKeyInput) (*model.Key, error) {
	return a.svc.CreateKey(in)
}

// ImportKey 导入已有私钥。
func (a *App) ImportKey(in service.ImportKeyInput) (*model.Key, error) {
	return a.svc.ImportKey(in)
}

// DeleteKey 删除密钥。
func (a *App) DeleteKey(keyID string) error { return a.svc.DeleteKey(keyID) }

// CopyPrivateKey 读取选定密钥的私钥文件并写入系统剪贴板。
func (a *App) CopyPrivateKey(keyID string) error {
	content, err := a.svc.ReadPrivateKey(keyID)
	if err != nil {
		return err
	}
	if err := wailsruntime.ClipboardSetText(a.ctx, content); err != nil {
		return fmt.Errorf("复制私钥失败: %w", err)
	}
	return nil
}

// GetKeyUsage 反查密钥使用情况。
func (a *App) GetKeyUsage(keyID string) (*service.KeyUsage, error) {
	return a.svc.GetKeyUsage(keyID)
}

// UpdateKeyNote 更新密钥备注。
func (a *App) UpdateKeyNote(keyID, note string) error { return a.svc.UpdateKeyNote(keyID, note) }

// UpdateKeyOptions 更新密钥的使用限制（authorized_keys 前置选项）。
func (a *App) UpdateKeyOptions(keyID, options string) error {
	return a.svc.UpdateKeyOptions(keyID, options)
}

// --- 服务器 ---

// ListServers 返回服务器列表。
func (a *App) ListServers() ([]model.ServerWithKeys, error) { return a.svc.ListServers() }

// MoveServerToGroup 移动服务器到指定分组。
func (a *App) MoveServerToGroup(id, group string) error {
	return a.svc.MoveServerToGroup(id, group)
}

// ListServerGroups 返回显式创建的服务器分组。
func (a *App) ListServerGroups() ([]string, error) { return a.svc.ListServerGroups() }

// CreateServerGroup 新建服务器分组。
func (a *App) CreateServerGroup(name string) error { return a.svc.CreateServerGroup(name) }

func (a *App) RenameServerGroup(oldName, newName string) error {
	return a.svc.RenameServerGroup(oldName, newName)
}

// GetServer 返回服务器详情。
func (a *App) GetServer(id string) (*model.ServerWithKeys, error) { return a.svc.GetServer(id) }

// AddServer 新增服务器。
func (a *App) AddServer(in service.ServerInput) (*model.Server, error) {
	return a.svc.AddServer(in)
}

// UpdateServer 修改服务器。
func (a *App) UpdateServer(in service.ServerInput) error { return a.svc.UpdateServer(in) }

func (a *App) RenameServer(id, alias string) error { return a.svc.RenameServer(id, alias) }

func (a *App) SetServerDefaultPath(serverID, directory string) error {
	return a.svc.SetServerDefaultPath(serverID, directory)
}

// DeleteServer 删除服务器。
func (a *App) DeleteServer(id string) error { return a.svc.DeleteServer(id) }

// ImportServers 从 CSV 批量导入。
func (a *App) ImportServers(in service.ImportServersInput) (*service.ImportResult, error) {
	return a.svc.ImportServers(in)
}

// ListAuthorizedKeys 读取远端 authorized_keys 指纹列表。
func (a *App) ListAuthorizedKeys(serverID string) ([]string, error) {
	return a.svc.ListAuthorizedKeys(serverID)
}

// TestKeyLogin 用指定密钥实际登录一次服务器，验证这把钥匙现在能不能用。
func (a *App) TestKeyLogin(in service.TestKeyLoginInput) (*keytest.Result, error) {
	return a.svc.TestKeyLogin(in)
}

// --- 操作 ---

// Provision 开通密钥登录。
func (a *App) Provision(in service.ProvisionInput) (*service.ProvisionResult, error) {
	return a.svc.Provision(in)
}

// EnablePasswordLogin 重新开启服务器的密码登录。
func (a *App) EnablePasswordLogin(in service.EnablePasswordLoginInput) (*service.ProvisionResult, error) {
	return a.svc.EnablePasswordLogin(in)
}

// Rotate 执行换钥。
func (a *App) Rotate(in service.RotateInput) (*service.RotateResult, error) {
	return a.svc.Rotate(in)
}

// CheckAll 执行体检。
func (a *App) CheckAll(serverIDs []string) (*service.CheckResult, error) {
	return a.svc.CheckAll(serverIDs)
}

// StartBatch 启动批量任务。
func (a *App) StartBatch(in service.BatchInput) (*model.Task, error) {
	return a.svc.StartBatch(in)
}

// CancelTask 取消批量任务。
func (a *App) CancelTask(taskID string) { a.svc.CancelTask(taskID) }

// ListTasks 返回任务列表。
func (a *App) ListTasks() []model.Task { return a.svc.ListTasks() }

// GetTask 返回单个任务。
func (a *App) GetTask(taskID string) (*model.Task, error) { return a.svc.GetTask(taskID) }

// --- 导出与设置 ---

// ExportSSHCfg 生成 ssh config 片段。
func (a *App) ExportSSHCfg(in service.ExportSSHCfgInput) (string, error) {
	return a.svc.ExportSSHCfg(in)
}

// GetSchedule 返回定时配置。
func (a *App) GetSchedule() service.ScheduleConfig { return a.svc.GetSchedule() }

// SetSchedule 设置定时体检。
func (a *App) SetSchedule(cfg service.ScheduleConfig) error { return a.svc.SetSchedule(cfg) }

// RecentLogs 返回最近日志。
func (a *App) RecentLogs(limit int) ([]model.LogEntry, error) { return a.svc.RecentLogs(limit) }

// RecentAudit 返回最近审计记录。
func (a *App) RecentAudit(limit int) ([]model.AuditLog, error) { return a.svc.RecentAudit(limit) }

// VaultAvailable 检测系统钥匙串是否可用。
func (a *App) VaultAvailable() bool { return a.svc.VaultAvailable() }

// SavePassword 保存密码到系统钥匙串。
func (a *App) SavePassword(serverID, password string) error {
	return a.svc.SavePassword(serverID, password)
}

// ForgetPassword 从钥匙串删除密码。
func (a *App) ForgetPassword(serverID string) error {
	return a.svc.ForgetPassword(serverID)
}

// HasPassword 判断是否已保存密码。
func (a *App) HasPassword(serverID string) bool { return a.svc.HasPassword(serverID) }

// RevealPassword 读取钥匙串中保存的密码明文（供管理界面掩码/明文切换）。
func (a *App) RevealPassword(serverID string) (string, error) {
	return a.svc.RevealPassword(serverID)
}

// CopyServerConnection copies the saved server profile directly to the system clipboard.
func (a *App) CopyServerConnection(serverID string) error {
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
	return wailsruntime.ClipboardSetText(a.ctx, text)
}

// --- 远程工作台 ---

// OpenWorkspace 建立与服务器的连接，返回工作台信息。
func (a *App) OpenWorkspace(serverID string, password string) (*service.WorkspaceInfo, error) {
	return a.svc.OpenWorkspace(serverID, password)
}

// OpenWorkspaceSession 为服务器新建独立的工作台连接。
func (a *App) OpenWorkspaceSession(serverID, password string) (*service.WorkspaceInfo, error) {
	return a.svc.OpenWorkspaceSession(serverID, password)
}

// CloseWorkspace 关闭工作台连接。
func (a *App) CloseWorkspace(workspaceID string) error {
	a.CancelCodexInstallation(workspaceID)
	return a.svc.CloseWorkspace(workspaceID)
}

// ListRemoteDir 列出远程目录。
func (a *App) ListRemoteDir(workspaceID string, path string) ([]sshx.FileEntry, error) {
	return a.svc.ListRemoteDir(workspaceID, path)
}

// RemoteFileAction 执行文件树右键菜单的 SFTP 操作。
func (a *App) RemoteFileAction(workspaceID, action, target, value string) error {
	return a.svc.RemoteFileAction(workspaceID, action, target, value)
}

// ReadRemoteFile 读取远程文件内容。
func (a *App) ReadRemoteFile(workspaceID string, path string) (string, error) {
	return a.svc.ReadRemoteFile(workspaceID, path)
}

// ReadRemoteImage returns a base64-encoded remote image for preview.
func (a *App) ReadRemoteImage(workspaceID, path string) (string, error) {
	return a.svc.ReadRemoteImage(workspaceID, path)
}

// WriteRemoteFile 写回远程文件（自动备份原文件为 .bak）。
func (a *App) WriteRemoteFile(workspaceID string, path string, content string) error {
	return a.svc.WriteRemoteFile(workspaceID, path, content)
}

// WriteRemoteFileIfUnchanged saves an editor draft only if its remote baseline still matches.
func (a *App) WriteRemoteFileIfUnchanged(workspaceID, path, content, expected string) (service.RemoteFileSaveResult, error) {
	return a.svc.WriteRemoteFileIfUnchanged(workspaceID, path, content, expected)
}

// RunRemoteCommand 在远程执行一条命令。
func (a *App) RunRemoteCommand(workspaceID string, cmd string) (string, error) {
	return a.svc.RunRemoteCommand(workspaceID, cmd)
}

// GetWorkspaceMonitor 读取当前服务器的运行指标。
func (a *App) GetWorkspaceMonitor(workspaceID string) (*service.MonitorSample, error) {
	return a.svc.GetWorkspaceMonitor(workspaceID)
}

// GetServerMonitors 读取服务器列表中的 Linux 主机指标。
func (a *App) GetServerMonitors(ids []string) ([]service.ServerMonitorResult, error) {
	return a.svc.GetServerMonitors(ids)
}

// ProbeServerLatency 探测连接并等待服务器 SSH 协议响应的耗时。
func (a *App) ProbeServerLatency(ids []string) ([]service.ServerLatency, error) {
	return a.svc.ProbeServerLatency(ids)
}

// UploadFile 把本机文件上传到远程目录，返回上传后的远端路径。
func (a *App) UploadFile(workspaceID string, localPath string, remoteDir string) (string, error) {
	return a.svc.UploadFile(workspaceID, localPath, remoteDir)
}

// DownloadFile 把远程文件下载到本机路径。
func (a *App) DownloadFile(workspaceID string, remotePath string, localPath string) error {
	return a.svc.DownloadFile(workspaceID, remotePath, localPath)
}

// PickLocalFile 弹出系统文件选择框，让用户挑一个本机文件（用于上传）。
func (a *App) PickLocalFile(title string) (string, error) {
	return wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: title,
	})
}

// PickLocalPrivateKey 选择 SSH 私钥文件并返回路径。
func (a *App) PickLocalPrivateKey(title string) (string, error) {
	options := wailsruntime.OpenDialogOptions{
		Title: title, ShowHiddenFiles: true,
	}
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, ".ssh")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			options.DefaultDirectory = dir
		}
	}
	path, err := wailsruntime.OpenFileDialog(a.ctx, options)
	if err != nil || path == "" {
		return path, err
	}
	if err := sshx.ValidatePrivateKeyFile(path); err != nil {
		return "", err
	}
	return path, nil
}

// PickLocalFolder 弹出系统文件夹选择框。
func (a *App) PickLocalFolder(title string) (string, error) {
	return wailsruntime.OpenDirectoryDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: title,
	})
}

// PickSavePath 弹出系统保存对话框，让用户选一个本机保存位置（用于下载）。
func (a *App) PickSavePath(defaultName, title string) (string, error) {
	return wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
		Title:           title,
		DefaultFilename: defaultName,
	})
}

// StartTerminal 打开一个新的交互式终端，返回终端 ID。
func (a *App) StartTerminal(serverID string, cols int, rows int) (string, error) {
	return a.svc.StartTerminal(serverID, cols, rows)
}

// StopTerminal 关闭终端。
func (a *App) StopTerminal(terminalID string) error {
	return a.svc.StopTerminal(terminalID)
}

// TerminalResize 同步终端窗口尺寸。
func (a *App) TerminalResize(terminalID string, cols int, rows int) error {
	return a.svc.TerminalResize(terminalID, cols, rows)
}

// ListTerminals 列出一个工作台的所有终端。
func (a *App) ListTerminals(workspaceID string) []service.TerminalInfo {
	return a.svc.ListTerminals(workspaceID)
}

// TerminalWSURL 返回终端 WebSocket 基地址。
func (a *App) TerminalWSURL() string {
	if a.termServer == nil {
		return ""
	}
	return a.termServer.WSURL()
}

// AppInfo 返回应用信息，供前端展示。
type AppInfo struct {
	Version   string `json:"version"`
	DataDir   string `json:"dataDir"`
	KeyDir    string `json:"keyDir"`
	VaultOK   bool   `json:"vaultOk"`
	Platform  string `json:"platform"`
	BuildTime string `json:"buildTime"`
}

func appVersion() string {
	var config struct {
		Info struct {
			ProductVersion string `json:"productVersion"`
		} `json:"info"`
	}
	// Wails 和应用界面共用 wails.json 中的发行版本号。
	_ = json.Unmarshal(wailsConfig, &config)
	return config.Info.ProductVersion
}

// GetAppInfo 返回应用信息。
func (a *App) GetAppInfo() AppInfo {
	return AppInfo{
		Version:   appVersion(),
		DataDir:   a.svc.DataDir(),
		KeyDir:    filepath.Join(a.svc.DataDir(), "keys"),
		VaultOK:   a.svc.VaultAvailable(),
		Platform:  fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		BuildTime: "2026-12-07",
	}
}

// OpenDataDir 在文件管理器中打开数据目录。
func (a *App) OpenDataDir() error {
	return openPath(a.svc.DataDir())
}

// OpenKeyDir 在文件管理器中打开密钥目录。
func (a *App) OpenKeyDir() error {
	return openPath(filepath.Join(a.svc.DataDir(), "keys"))
}

// RevealInFolder 在文件管理器中打开指定文件所在的文件夹，并尽量选中该文件。
//
// 用于「浏览」按钮：把用户带到私钥所在目录，方便直接取用或备份。
func (a *App) RevealInFolder(path string) error {
	return revealInFolder(path)
}
