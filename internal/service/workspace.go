package service

import (
	"context"
	"encoding/base64"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

// WorkspaceInfo 远程工作台的连接信息。
type WorkspaceInfo struct {
	WorkspaceID string `json:"workspaceId"`
	ServerID    string `json:"serverId"`
	Alias       string `json:"alias"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	HomeDir     string `json:"homeDir"`
	AuthMethod  string `json:"authMethod"`
	HostKey     string `json:"hostKey"`
	ConnectedAt string `json:"connectedAt"`
}

// TerminalInfo 终端标签信息。
type TerminalInfo struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Started string `json:"started"`
}

// workspace 一台服务器的工作台会话：一条 SSH 连接 + 一个 SFTP 客户端 + 若干终端。
type workspace struct {
	serverID       string
	transferTarget WorkspaceTransferTarget
	disconnected   bool // protected by Service.wsMu
	toolWatch      bool // protected by Service.wsMu
	localOnly      bool // protected by Service.wsMu, blocks MCP/external grants
	conn           *ssh.Client
	sftp           *sshx.SFTPClient
	auth           string
	hostKey        string
	connected      time.Time
	startDir       string
	startupScript  string
	dockerMu       sync.Mutex
	database       databaseWorkspace

	mu        sync.Mutex
	terminals map[string]*sshx.StreamSession
	closed    bool
}

// OpenWorkspace 建立（或复用）与服务器的连接，返回工作台信息。
func (s *Service) OpenWorkspace(serverID string, password string) (*WorkspaceInfo, error) {
	return s.openWorkspace(context.Background(), serverID, serverID, password, "", "", nil, nil)
}

// OpenWorkspaceSession 为同一服务器建立一个独立的工作台连接。
func (s *Service) OpenWorkspaceSession(serverID, password string) (*WorkspaceInfo, error) {
	return s.OpenWorkspaceWithPrompt(serverID, password, nil)
}

// OpenWorkspaceWithPrompt 打开可回答 SSH 认证提示的工作台。
func (s *Service) OpenWorkspaceWithPrompt(serverID, password string, prompt AuthPrompt) (*WorkspaceInfo, error) {
	return s.OpenWorkspaceForUser(serverID, password, "", "", prompt)
}

// OpenDatabaseTunnel opens SSH without requesting SFTP, a shell or a PTY.
func (s *Service) OpenDatabaseTunnel(serverID, password string, prompt AuthPrompt) (*WorkspaceInfo, error) {
	srv, err := s.servers.Get(serverID)
	if err != nil {
		return nil, err
	}
	srv, err = s.loginServer(srv, "", "")
	if err != nil {
		return nil, err
	}
	conn, auth, hostKey, err := s.dialWorkspace(srv, password, prompt)
	if err != nil {
		return nil, err
	}
	id := "db-tunnel-" + uuid.NewString()
	ws := &workspace{
		serverID: srv.ID, conn: conn, auth: auth, hostKey: hostKey, connected: time.Now(),
		transferTarget: WorkspaceTransferTarget{ServerID: srv.ID, Alias: srv.Alias, Host: srv.Host, Port: srv.Port, User: srv.User, HostKey: hostKey},
		terminals:      map[string]*sshx.StreamSession{},
	}
	s.wsMu.Lock()
	s.workspaces[id] = ws
	s.wsMu.Unlock()
	return ws.info(id, srv), nil
}

// OpenWorkspaceForUser 使用指定账号，留空时使用已设置的默认账号。
func (s *Service) OpenWorkspaceForUser(serverID, password, username, keyID string, prompt AuthPrompt) (*WorkspaceInfo, error) {
	return s.OpenWorkspaceContext(context.Background(), serverID, password, username, keyID, prompt, nil)
}

func (s *Service) OpenWorkspaceContext(ctx context.Context, serverID, password, username, keyID string, prompt AuthPrompt, progress sshx.ConnectionProgress) (*WorkspaceInfo, error) {
	return s.openWorkspace(ctx, "workspace-"+uuid.NewString(), serverID, password, username, keyID, prompt, progress)
}

func (s *Service) openWorkspace(ctx context.Context, workspaceID, serverID, password, username, keyID string, prompt AuthPrompt, progress sshx.ConnectionProgress) (*WorkspaceInfo, error) {
	srv, err := s.servers.Get(serverID)
	if err != nil {
		return nil, err
	}
	srv, err = s.loginServer(srv, username, keyID)
	if err != nil {
		return nil, err
	}
	return s.openWorkspaceConnectionContext(ctx, workspaceID, srv, password, prompt, progress)
}

func (s *Service) openWorkspaceConnection(workspaceID string, srv *model.Server, password string, prompt AuthPrompt) (*WorkspaceInfo, error) {
	return s.openWorkspaceConnectionContext(context.Background(), workspaceID, srv, password, prompt, nil)
}

func (s *Service) openWorkspaceConnectionContext(ctx context.Context, workspaceID string, srv *model.Server, password string, prompt AuthPrompt, progress sshx.ConnectionProgress) (*WorkspaceInfo, error) {
	s.wsMu.Lock()
	if ws, ok := s.workspaces[workspaceID]; ok {
		s.wsMu.Unlock()
		return ws.info(workspaceID, srv), nil
	}
	s.wsMu.Unlock()

	conn, auth, hostKey, err := s.dialWorkspaceContext(ctx, srv, password, prompt, sshx.Options{Progress: progress})
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	progress.Report("sftp")
	sftpClient, err := sshx.NewSFTPClient(conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	progress.Report("directory")
	startDir := srv.Connection.DefaultPath
	if startDir == "" || startDir == "~" {
		startDir = sftpClient.HomeDir()
	} else if !path.IsAbs(startDir) {
		startDir = path.Join(sftpClient.HomeDir(), strings.TrimPrefix(startDir, "~/"))
	}

	if !stop() || ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	ws := &workspace{
		serverID:       srv.ID,
		transferTarget: WorkspaceTransferTarget{ServerID: srv.ID, Alias: srv.Alias, Host: srv.Host, Port: srv.Port, User: srv.User, HostKey: hostKey},
		startDir:       startDir,
		startupScript:  srv.Connection.StartupScript,
		conn:           conn,
		sftp:           sftpClient,
		auth:           auth,
		hostKey:        hostKey,
		connected:      time.Now(),
		terminals:      map[string]*sshx.StreamSession{},
	}

	s.wsMu.Lock()
	if existing := s.workspaces[workspaceID]; existing != nil {
		s.wsMu.Unlock()
		_ = ws.close()
		return existing.info(workspaceID, srv), nil
	}
	s.workspaces[workspaceID] = ws
	s.wsMu.Unlock()

	return ws.info(workspaceID, srv), nil
}

// info 汇总工作台信息。
func (w *workspace) info(workspaceID string, srv *model.Server) *WorkspaceInfo {
	return &WorkspaceInfo{
		WorkspaceID: workspaceID,
		ServerID:    w.serverID,
		Alias:       srv.Alias,
		Host:        srv.Host,
		Port:        srv.Port,
		User:        srv.User,
		HomeDir:     w.startDir,
		AuthMethod:  w.auth,
		HostKey:     w.hostKey,
		ConnectedAt: w.connected.Format("15:04:05"),
	}
}

// WaitForWorkspaceDisconnect 等待 SSH 连接中断。主动关闭时工作台已被移除。
func (s *Service) WaitForWorkspaceDisconnect(workspaceID string) (error, bool) {
	ws, err := s.getSSHConnection(workspaceID)
	if err != nil {
		return nil, false
	}
	return s.waitForWorkspaceDisconnect(workspaceID, ws)
}

func (s *Service) waitForWorkspaceDisconnect(workspaceID string, ws *workspace) (error, bool) {
	err := ws.conn.Wait()
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if !ws.disconnected {
		ws.disconnected = true
		s.revokeWorkspaceToolsLocked(ws)
	}
	return err, s.workspaces[workspaceID] == ws
}

// CloseWorkspace 关闭工作台连接与其中所有终端。
func (s *Service) CloseWorkspace(workspaceID string) error {
	s.wsMu.Lock()
	ws, ok := s.workspaces[workspaceID]
	delete(s.workspaces, workspaceID)
	// 一并清掉该工作台的所有终端索引
	if ok {
		s.revokeWorkspaceToolsLocked(ws)
		ws.mu.Lock()
		for id := range ws.terminals {
			delete(s.terminalIndex, id)
		}
		ws.mu.Unlock()
	}
	s.wsMu.Unlock()
	if !ok {
		return nil
	}
	return ws.close()
}

// close 关闭工作台。
func (w *workspace) close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	terms := make([]*sshx.StreamSession, 0, len(w.terminals))
	for id, t := range w.terminals {
		terms = append(terms, t)
		delete(w.terminals, id)
	}
	w.mu.Unlock()

	w.closeDatabases()
	for _, t := range terms {
		_ = t.Close()
	}
	if w.sftp != nil {
		_ = w.sftp.Close()
	}
	if w.conn != nil {
		_ = w.conn.Close()
	}
	return nil
}

// getWorkspace 取出工作台。
func (s *Service) getWorkspace(workspaceID string) (*workspace, error) {
	if strings.HasPrefix(workspaceID, "db-tunnel-") {
		return nil, fmt.Errorf("数据库通道不可用于工作台")
	}
	return s.getSSHConnection(workspaceID)
}

func (s *Service) getSSHConnection(workspaceID string) (*workspace, error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	ws, ok := s.workspaces[workspaceID]
	if !ok {
		return nil, fmt.Errorf("尚未连接到这台服务器，请先双击服务器建立连接")
	}
	return ws, nil
}

// ListRemoteDir 列出远程目录。
func (s *Service) ListRemoteDir(workspaceID, path string) ([]sshx.FileEntry, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	return ws.sftp.ListDir(path)
}

// RemoteFileAction 在指定工作台上操作文件。
func (s *Service) RemoteFileAction(workspaceID, action, target, value string) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	if action != "forceDelete" {
		return ws.sftp.FileAction(action, target, value)
	}
	if !path.IsAbs(target) || strings.ContainsRune(target, 0) {
		return fmt.Errorf("需要有效的远程绝对路径")
	}
	target = path.Clean(target)
	if target == "/" {
		return fmt.Errorf("不能删除根目录")
	}
	out, status, err := sshx.RunOn(ws.conn, "rm -rf -- "+quoteUserCommand(target))
	if err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("删除失败（退出码 %d）: %s", status, strings.TrimSpace(out))
	}
	return nil
}

// ReadRemoteFile 读取远程文件内容。
func (s *Service) ReadRemoteFile(workspaceID, path string) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	data, err := ws.sftp.ReadTextFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ReadRemoteImage returns the original image bytes encoded for the frontend bridge.
func (s *Service) ReadRemoteImage(workspaceID, path string) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	const previewLimit = 20 << 20
	data, err := ws.sftp.ReadFileLimited(path, previewLimit)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// WriteRemoteFile 写回远程文件（保存前自动备份为 .bak）。
func (s *Service) WriteRemoteFile(workspaceID, path, content string) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	return ws.sftp.WriteFile(path, []byte(content), true)
}

type RemoteFileSaveResult struct {
	Changed bool   `json:"changed"`
	Content string `json:"content"`
}

// WriteRemoteFileIfUnchanged checks the baseline before backing up and saving.
func (s *Service) WriteRemoteFileIfUnchanged(workspaceID, path, content, expected string) (RemoteFileSaveResult, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return RemoteFileSaveResult{}, err
	}
	current, err := ws.sftp.ReadTextFile(path)
	if err != nil {
		return RemoteFileSaveResult{}, err
	}
	if string(current) != expected {
		return RemoteFileSaveResult{Changed: true, Content: string(current)}, nil
	}
	return RemoteFileSaveResult{}, ws.sftp.WriteFile(path, []byte(content), true)
}

// UploadFile 把本机文件上传到远程目录，返回上传后的远端路径。
func (s *Service) UploadFile(workspaceID, localPath, remoteDir string) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	return ws.sftp.Upload(localPath, remoteDir)
}

// DownloadFile 把远程文件下载到本机路径。
func (s *Service) DownloadFile(workspaceID, remotePath, localPath string) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	return ws.sftp.Download(remotePath, localPath)
}

// RunRemoteCommand 在远程执行一条命令并返回输出。
func (s *Service) RunRemoteCommand(workspaceID, cmd string) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	if cmd == "" {
		return "", fmt.Errorf("命令为空")
	}
	out, err := ws.sshRun(cmd)
	if err != nil {
		return "", err
	}
	return out, nil
}

// sshRun 在工作台连接上执行命令。
func (w *workspace) sshRun(cmd string) (string, error) {
	out, _, err := sshx.RunOn(w.conn, cmd)
	if err != nil {
		return out, err
	}
	return out, nil
}

// SetServerDefaultPath 保存文件列表与新终端共同使用的默认目录。
func (s *Service) SetServerDefaultPath(serverID, directory string) error {
	if !path.IsAbs(directory) || strings.ContainsRune(directory, 0) {
		return fmt.Errorf("需要有效的远程绝对路径")
	}
	return s.servers.SetDefaultPath(serverID, path.Clean(directory))
}

// StartTerminal 打开一个新的交互式终端，返回终端 ID。
func (s *Service) StartTerminal(workspaceID string, cols, rows int) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	server, err := s.servers.Get(ws.serverID)
	if err != nil {
		return "", err
	}
	startDir := server.Connection.DefaultPath
	if startDir != "" && !path.IsAbs(startDir) {
		if startDir == "~" {
			startDir = ws.sftp.HomeDir()
		} else {
			startDir = path.Join(ws.sftp.HomeDir(), strings.TrimPrefix(startDir, "~/"))
		}
	}
	// 终端复用已经认证的工作台连接，每个终端仍使用独立的 SSH 会话。
	stream, err := sshx.OpenStreamOn(ws.conn, sshx.StreamOptions{
		Cols: cols, Rows: rows, StartDir: startDir, StartupScript: ws.startupScript,
	})
	if err != nil {
		return "", err
	}

	s.wsMu.Lock()
	if s.workspaces[workspaceID] != ws {
		s.wsMu.Unlock()
		_ = stream.Close()
		return "", fmt.Errorf("工作台已关闭")
	}
	id := "term-" + uuid.NewString()
	s.terminalIndex[id] = ws
	ws.mu.Lock()
	ws.terminals[id] = stream
	ws.mu.Unlock()
	s.wsMu.Unlock()

	return id, nil
}

// StopTerminal 关闭一个终端。
func (s *Service) StopTerminal(terminalID string) error {
	s.wsMu.Lock()
	ws, ok := s.terminalIndex[terminalID]
	if ok {
		delete(s.terminalIndex, terminalID)
	}
	s.wsMu.Unlock()
	if !ok {
		return nil
	}
	ws.mu.Lock()
	stream := ws.terminals[terminalID]
	delete(ws.terminals, terminalID)
	ws.mu.Unlock()
	if stream != nil {
		return stream.Close()
	}
	return nil
}

// TerminalInput 把用户输入写进终端。
func (s *Service) TerminalInput(terminalID, data string) error {
	s.wsMu.Lock()
	ws, ok := s.terminalIndex[terminalID]
	s.wsMu.Unlock()
	if !ok {
		return fmt.Errorf("终端已关闭")
	}
	ws.mu.Lock()
	stream := ws.terminals[terminalID]
	ws.mu.Unlock()
	if stream == nil {
		return fmt.Errorf("终端已关闭")
	}
	_, err := stream.Write([]byte(data))
	return err
}

// TerminalResize 同步终端窗口尺寸。
func (s *Service) TerminalResize(terminalID string, cols, rows int) error {
	s.wsMu.Lock()
	ws, ok := s.terminalIndex[terminalID]
	s.wsMu.Unlock()
	if !ok {
		return nil
	}
	ws.mu.Lock()
	stream := ws.terminals[terminalID]
	ws.mu.Unlock()
	if stream == nil {
		return nil
	}
	return stream.Resize(cols, rows)
}

// ListTerminals 列出一个工作台的所有终端。
func (s *Service) ListTerminals(workspaceID string) []TerminalInfo {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	out := make([]TerminalInfo, 0, len(ws.terminals))
	for id := range ws.terminals {
		out = append(out, TerminalInfo{ID: id, Title: "终端"})
	}
	return out
}

// GetTerminalStream 取出终端的流（供 WebSocket 桥使用）。
func (s *Service) GetTerminalStream(terminalID string) (*sshx.StreamSession, bool) {
	s.wsMu.Lock()
	ws, ok := s.terminalIndex[terminalID]
	s.wsMu.Unlock()
	if !ok {
		return nil, false
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	stream := ws.terminals[terminalID]
	return stream, stream != nil
}
