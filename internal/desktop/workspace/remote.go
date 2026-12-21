package workspace

import (
	"fmt"

	"termferry/internal/service"
	"termferry/internal/sshx"
	"termferry/internal/terminal"
)

// StartTerminalServer 启动终端 WebSocket 服务（本地随机端口）。
func (a *Workspace) StartTerminalServer() error {
	// Wails sets this only when the desktop WebView uses its development asset server.
	var assetPort string
	if a.ctx() != nil {
		assetPort, _ = a.ctx().Value("assetserverport").(string)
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
func (a *Workspace) StopTerminalServer() {
	if a.termServer != nil {
		a.termServer.Stop()
		a.termServer = nil
	}
}

// --- 远程工作台 ---

// OpenWorkspace 建立与服务器的连接，返回工作台信息。
func (a *Workspace) OpenWorkspace(serverID string, password string) (*service.WorkspaceInfo, error) {
	return a.svc.OpenWorkspace(serverID, password)
}

// OpenWorkspaceSession 为服务器新建独立的工作台连接。
func (a *Workspace) OpenWorkspaceSession(serverID, password string) (*service.WorkspaceInfo, error) {
	return a.svc.OpenWorkspaceSession(serverID, password)
}

// CloseWorkspace 关闭工作台连接。
func (a *Workspace) CloseWorkspace(workspaceID string) error {
	a.cancelCodex(workspaceID)
	return a.svc.CloseWorkspace(workspaceID)
}

// ListRemoteDir 列出远程目录。
func (a *Workspace) ListRemoteDir(workspaceID string, path string) ([]sshx.FileEntry, error) {
	return a.svc.ListRemoteDir(workspaceID, path)
}

// RemoteFileAction 执行文件树右键菜单的 SFTP 操作。
func (a *Workspace) RemoteFileAction(workspaceID, action, target, value string) error {
	return a.svc.RemoteFileAction(workspaceID, action, target, value)
}

// ReadRemoteFile 读取远程文件内容。
func (a *Workspace) ReadRemoteFile(workspaceID string, path string) (string, error) {
	return a.svc.ReadRemoteFile(workspaceID, path)
}

// ReadRemoteImage returns a base64-encoded remote image for preview.
func (a *Workspace) ReadRemoteImage(workspaceID, path string) (string, error) {
	return a.svc.ReadRemoteImage(workspaceID, path)
}

// WriteRemoteFile 写回远程文件（自动备份原文件为 .bak）。
func (a *Workspace) WriteRemoteFile(workspaceID string, path string, content string) error {
	return a.svc.WriteRemoteFile(workspaceID, path, content)
}

// WriteRemoteFileIfUnchanged saves an editor draft only if its remote baseline still matches.
func (a *Workspace) WriteRemoteFileIfUnchanged(workspaceID, path, content, expected string) (service.RemoteFileSaveResult, error) {
	return a.svc.WriteRemoteFileIfUnchanged(workspaceID, path, content, expected)
}

// RunRemoteCommand 在远程执行一条命令。
func (a *Workspace) RunRemoteCommand(workspaceID string, cmd string) (string, error) {
	return a.svc.RunRemoteCommand(workspaceID, cmd)
}

// GetWorkspaceMonitor 读取当前服务器的运行指标。
func (a *Workspace) GetWorkspaceMonitor(workspaceID string) (*service.MonitorSample, error) {
	return a.svc.GetWorkspaceMonitor(workspaceID)
}

// GetServerMonitors 读取服务器列表中的 Linux 主机指标。
func (a *Workspace) GetServerMonitors(ids []string) ([]service.ServerMonitorResult, error) {
	return a.svc.GetServerMonitors(ids)
}

// ProbeServerLatency 探测连接并等待服务器 SSH 协议响应的耗时。
func (a *Workspace) ProbeServerLatency(ids []string) ([]service.ServerLatency, error) {
	return a.svc.ProbeServerLatency(ids)
}

// UploadFile 把本机文件上传到远程目录，返回上传后的远端路径。
func (a *Workspace) UploadFile(workspaceID string, localPath string, remoteDir string) (string, error) {
	return a.svc.UploadFile(workspaceID, localPath, remoteDir)
}

// DownloadFile 把远程文件下载到本机路径。
func (a *Workspace) DownloadFile(workspaceID string, remotePath string, localPath string) error {
	return a.svc.DownloadFile(workspaceID, remotePath, localPath)
}

// StartTerminal 打开一个新的交互式终端，返回终端 ID。
func (a *Workspace) StartTerminal(serverID string, cols int, rows int) (string, error) {
	return a.svc.StartTerminal(serverID, cols, rows)
}

// StopTerminal 关闭终端。
func (a *Workspace) StopTerminal(terminalID string) error {
	return a.svc.StopTerminal(terminalID)
}

// TerminalResize 同步终端窗口尺寸。
func (a *Workspace) TerminalResize(terminalID string, cols int, rows int) error {
	return a.svc.TerminalResize(terminalID, cols, rows)
}

// ListTerminals 列出一个工作台的所有终端。
func (a *Workspace) ListTerminals(workspaceID string) []service.TerminalInfo {
	return a.svc.ListTerminals(workspaceID)
}

// TerminalWSURL 返回终端 WebSocket 基地址。
func (a *Workspace) TerminalWSURL() string {
	if a.termServer == nil {
		return ""
	}
	return a.termServer.WSURL()
}
