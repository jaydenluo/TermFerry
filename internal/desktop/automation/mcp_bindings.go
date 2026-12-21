package automation

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"termferry/internal/localmcp"
	"termferry/internal/model"
	"termferry/internal/service"
)

type desktopMCP struct {
	mu          sync.Mutex
	listener    net.Listener
	endpoint    localmcp.Endpoint
	connections map[net.Conn]bool
	sessions    map[string]*mcpSession
	configMu    sync.Mutex
}

type mcpSession struct {
	conn    net.Conn
	session *service.ToolSession
	started time.Time
	client  localmcp.ClientInfo
}

type MCPSessionInfo struct {
	Client    localmcp.ClientInfo    `json:"client"`
	ID        string                 `json:"id"`
	Started   time.Time              `json:"started"`
	Resources []service.ToolResource `json:"resources"`
}

type MCPStatus struct {
	Databases  []service.MCPDatabase  `json:"databases"`
	Enabled    bool                   `json:"enabled"`
	Workspaces []service.MCPWorkspace `json:"workspaces"`
	Sessions   []MCPSessionInfo       `json:"sessions"`
	Audit      []model.AuditLog       `json:"audit"`
}

func (a *Automation) SetMCPEnabled(enabled bool) error {
	m := &a.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	if !enabled {
		if m.listener != nil {
			_ = m.listener.Close()
			m.listener = nil
			localmcp.RemoveEndpoint(a.svc.DataDir(), m.endpoint)
		}
		for _, session := range m.sessions {
			a.svc.CloseToolSession(session.session)
		}
		for conn := range m.connections {
			_ = conn.Close()
		}
		m.sessions = nil
		m.connections = nil
		return nil
	}
	if m.listener != nil {
		return nil
	}
	listener, endpoint, err := localmcp.Listen(a.svc.DataDir())
	if err != nil {
		return err
	}
	m.listener = listener
	m.endpoint = endpoint
	m.sessions = map[string]*mcpSession{}
	m.connections = map[net.Conn]bool{}
	go a.acceptMCP(listener, endpoint)
	return nil
}

func (a *Automation) acceptMCP(listener net.Listener, endpoint localmcp.Endpoint) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		m := &a.mcp
		m.mu.Lock()
		if m.listener != listener || len(m.connections) >= 32 {
			m.mu.Unlock()
			_ = conn.Close()
			continue
		}
		m.connections[conn] = true
		m.mu.Unlock()
		go a.serveMCP(listener, conn, endpoint)
	}
}

func (a *Automation) serveMCP(listener net.Listener, conn net.Conn, endpoint localmcp.Endpoint) {
	m := &a.mcp
	defer func() { _ = conn.Close(); m.mu.Lock(); delete(m.connections, conn); m.mu.Unlock() }()
	reader, err := localmcp.Authenticate(conn, endpoint)
	if err != nil {
		return
	}
	m.mu.Lock()
	if m.listener != listener {
		m.mu.Unlock()
		return
	}
	id := uuid.NewString()
	session, err := a.openMCPToolSession(id)
	if err != nil {
		m.mu.Unlock()
		return
	}
	active := &mcpSession{conn: conn, session: session, started: time.Now()}
	m.sessions[id] = active
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.sessions, id); a.svc.CloseToolSession(session); m.mu.Unlock() }()
	_ = localmcp.Serve(context.Background(), reader, conn, service.MCPHandler{Session: session}, func(client localmcp.ClientInfo) {
		clean := func(value string) string {
			chars := []rune(strings.TrimSpace(service.SanitizeText(value)))
			return string(chars[:min(len(chars), 96)])
		}
		m.mu.Lock()
		active.client = localmcp.ClientInfo{Name: clean(client.Name), Version: clean(client.Version)}
		m.mu.Unlock()
	})
}

func (a *Automation) GetMCPStatus() (MCPStatus, error) {
	m := &a.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	status := MCPStatus{Enabled: m.listener != nil, Workspaces: a.svc.MCPWorkspaces(), Sessions: []MCPSessionInfo{}}
	if status.Enabled {
		status.Databases = a.svc.MCPDatabases()
	}
	for id, session := range m.sessions {
		resources, err := session.session.ListResources()
		if err != nil {
			continue
		}
		status.Sessions = append(status.Sessions, MCPSessionInfo{Client: session.client, ID: id, Started: session.started, Resources: resources})
	}
	slices.SortFunc(status.Sessions, func(a, b MCPSessionInfo) int { return a.Started.Compare(b.Started) })
	var err error
	status.Audit, err = a.svc.MCPAudit()
	return status, err
}

func (a *Automation) mcpToolSession(id string) (*service.ToolSession, error) {
	m := &a.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[id]
	if session == nil {
		return nil, service.ErrToolDenied
	}
	return session.session, nil
}

func (a *Automation) GrantMCPResource(id, workspaceID, directory string, write bool) error {
	return a.GrantMCPDirectory(id, workspaceID, directory, write, false)
}

func (a *Automation) GrantMCPDirectory(id, workspaceID, directory string, write, release bool) error {
	session, err := a.mcpToolSession(id)
	if err != nil {
		return err
	}
	_, err = a.svc.GrantMCPDirectory(session, workspaceID, directory, write, release)
	return err
}

func (a *Automation) GrantMCPProcess(id, workspaceID, jobID string, elevate bool) error {
	session, err := a.mcpToolSession(id)
	if err != nil {
		return err
	}
	_, err = a.svc.GrantMCPProcess(session, workspaceID, jobID, elevate)
	return err
}

func (a *Automation) GrantMCPDatabase(id, workspaceID, connectionID, selectionID, database, schema string, write bool) error {
	session, err := a.mcpToolSession(id)
	if err != nil {
		return err
	}
	_, err = a.svc.GrantMCPDatabase(session, workspaceID, connectionID, selectionID, database, schema, write)
	return err
}

func (a *Automation) PickAndGrantMCPLocalDirectory(id, remote string, write, release bool) error {
	return a.pickAndGrantMCPLocalDirectory(id, remote, write, release, a.dialogs.PickLocalFolder)
}

func (a *Automation) pickAndGrantMCPLocalDirectory(id, remote string, write, release bool, pick func(string) (string, error)) error {
	session, err := a.mcpToolSession(id)
	if err != nil {
		return err
	}
	// Don't hold the desktop lock while the user picks a directory. Both the
	// original session and remote handle are revalidated at grant time.
	path, err := pick("TermFerry MCP · 选择并授权本机目录 / Select and authorize local directory")
	if err != nil || path == "" {
		return err
	}
	_, err = a.svc.GrantMCPLocalDirectory(session, remote, path, write, release)
	return err
}

func (a *Automation) RevokeMCPResource(id, handle string) error {
	m := &a.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[id]
	if session == nil || !session.session.AuditMCPRevocation(handle) {
		return service.ErrToolDenied
	}
	return nil
}

func (a *Automation) RevokeMCPSession(id string) error {
	m := &a.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[id]
	if session == nil {
		return service.ErrToolDenied
	}
	resources, _ := session.session.ListResources()
	for _, resource := range resources {
		session.session.AuditMCPRevocation(resource.Handle)
	}
	a.svc.CloseToolSession(session.session)
	delete(m.sessions, id)
	return session.conn.Close()
}

func (a *Automation) mcpClientConfig() (localmcp.ClientConfig, error) {
	exe, err := os.Executable()
	if err != nil {
		return localmcp.ClientConfig{}, err
	}
	dataDir, err := filepath.Abs(a.svc.DataDir())
	if err != nil {
		return localmcp.ClientConfig{}, err
	}
	return localmcp.ClientConfig{Command: exe, Args: []string{"--mcp-stdio", dataDir}}, nil
}

func (a *Automation) PreviewMCPConfig(client string, remove bool) (localmcp.Preview, error) {
	a.mcp.configMu.Lock()
	defer a.mcp.configMu.Unlock()
	config, err := a.mcpClientConfig()
	if err != nil {
		return localmcp.Preview{}, err
	}
	path, err := localmcp.ConfigPath(client)
	if err != nil {
		return localmcp.Preview{}, err
	}
	return localmcp.PreviewConfig(client, path, config, remove)
}

func (a *Automation) ApplyMCPConfig(preview localmcp.Preview) error {
	a.mcp.configMu.Lock()
	defer a.mcp.configMu.Unlock()
	config, err := a.mcpClientConfig()
	if err != nil {
		return err
	}
	path, err := localmcp.ConfigPath(preview.Client)
	if err != nil {
		return err
	}
	if path != preview.Path {
		return errors.New("Client configuration path changed")
	}
	return localmcp.ApplyConfig(preview.Client, path, config, preview.Remove, preview.Revision)
}

func (a *Automation) CopyMCPConfig() error {
	config, err := a.mcpClientConfig()
	if err != nil {
		return err
	}
	return runtime.ClipboardSetText(a.ctx(), localmcp.Generic(config))
}
