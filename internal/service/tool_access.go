package service

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"termferry/internal/model"
)

var (
	ErrToolDenied    = errors.New("tool access denied")
	ErrToolArguments = errors.New("invalid tool arguments")
)

type ToolMode uint8

const (
	ToolReadOnly ToolMode = iota
	ToolCollaborative
	ToolAutonomous
)

type ToolPermission uint8

const (
	ToolPropose ToolPermission = 1 << iota
	ToolWrite
	ToolShell
	ToolElevate
	toolRelease // Fixed managed release only. Never authorizes a shell.
)

const changePermissions = ToolWrite | ToolShell | ToolElevate | toolRelease
const toolPermissions = ToolPropose | changePermissions

// ToolRule grants read access until ExpiresAt. Other capabilities require both
// an explicit permission and a mode that allows it.
type ToolRule struct {
	desktop           bool
	databaseSelection *AgentResourceSelection
	Mode              ToolMode
	Permissions       ToolPermission
	ExpiresAt         time.Time
	NonProduction     bool
	AutonomousActions []ToolActionAuthorization
}

func (rule ToolRule) effectivePermissions() ToolPermission {
	switch rule.Mode {
	case ToolCollaborative:
		// Desktop capabilities are separately opted in and still require
		// per-call approval. Other proposal-only clients remain unchanged.
		if rule.desktop {
			return rule.Permissions
		}
		return rule.Permissions & ToolPropose
	case ToolAutonomous:
		return rule.Permissions
	default:
		return 0
	}
}

const (
	ToolWorkspaceResource = "workspace"
	// For a directory grant, ResourceID is the exact absolute remote path
	// selected by the trusted user controls.
	ToolDirectoryResource      = "remote_directory"
	ToolLocalDirectoryResource = "local_directory"
	ToolDatabaseResource       = "database"
)

// ToolResourceSpec is supplied by trusted user controls. ServerID and Account
// must match the selected workspace's actual connection.
type ToolResourceSpec struct {
	WorkspaceID string
	ServerID    string
	Account     string
	Kind        string
	ResourceID  string
	localFor    string // MCP local directories are paired to one remote handle.
}

type ToolResource struct {
	Handle     string   `json:"handle"`
	ServerID   string   `json:"serverId"`
	Account    string   `json:"account"`
	Kind       string   `json:"kind"`
	ResourceID string   `json:"resourceId"`
	PairedWith string   `json:"pairedWith,omitempty"`
	ExpiresAt  string   `json:"expiresAt,omitempty"`
	Writable   bool     `json:"writable,omitempty"`
	Release    bool     `json:"release,omitempty"`
	Elevate    bool     `json:"elevate,omitempty"`
	Tools      []string `json:"tools,omitempty"`
}

type toolCaller struct {
	entry    string
	clientID string
}

// ToolSession is an opaque invocation capability issued by the trusted Go
// entry. The entry keeps it server-side and exposes only its invocation methods.
type ToolSession struct {
	service *Service
	caller  toolCaller
}

type toolSessionKey struct {
	caller  toolCaller
	session *ToolSession
}

// All tool state is protected by wsMu, alongside workspace identity and liveness.
type toolAccess struct {
	closed          bool
	registry        map[string]registeredTool
	sessions        map[toolSessionKey]*toolSessionState
	approve         func(context.Context, ToolApproval) bool
	changeSlot      chan struct{}
	recoveryBlocked map[string]bool
}

type toolSessionState struct {
	grants map[string]*toolGrant
	calls  map[string]activeToolCall
}

type toolGrant struct {
	endpoint      WorkspaceTransferTarget
	conn          *ssh.Client
	desktop       bool
	spec          ToolResourceSpec
	workspace     *workspace
	database      *toolDatabase
	localInfo     os.FileInfo
	cursorKey     [32]byte
	permissions   ToolPermission
	expiresAt     time.Time
	nonProduction bool
	actions       []ToolActionAuthorization
}

type activeToolCall struct {
	releaseHost *toolGrant
	grant       *toolGrant
	peer        *toolGrant
	need        ToolPermission
	peerNeed    ToolPermission
	cancel      context.CancelFunc
	stop        context.CancelFunc
}

// OpenAgentToolSession accepts an identity established by the local Agent entry.
func (s *Service) OpenAgentToolSession(localClientID string) (*ToolSession, error) {
	return s.openToolSession(toolCaller{entry: "agent", clientID: localClientID})
}

// OpenMCPToolSession accepts the identity established by the MCP authenticator.
func (s *Service) OpenMCPToolSession(authenticatedClientID string) (*ToolSession, error) {
	return s.openToolSession(toolCaller{entry: "mcp", clientID: authenticatedClientID})
}

// OpenRemoteModelToolSession creates a distinct session for a remote model.
// Only the trusted model entry may select this destination.
func (s *Service) OpenRemoteModelToolSession(providerID string) (*ToolSession, error) {
	return s.openToolSession(toolCaller{entry: "remote_model", clientID: providerID})
}

// SetWorkspaceLocalOnly locks a sensitive workspace to the local Agent entry.
func (s *Service) SetWorkspaceLocalOnly(workspaceID string, localOnly bool) error {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	ws := s.workspaces[workspaceID]
	if ws == nil {
		return ErrToolDenied
	}
	ws.localOnly = localOnly
	if localOnly {
		s.revokeExternalWorkspaceToolsLocked(ws)
	}
	return nil
}

func (s *Service) openToolSession(caller toolCaller) (*ToolSession, error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if s.tools.closed || strings.TrimSpace(caller.clientID) == "" {
		return nil, ErrToolDenied
	}
	session := &ToolSession{service: s, caller: caller}
	if s.tools.sessions == nil {
		s.tools.sessions = make(map[toolSessionKey]*toolSessionState)
	}
	s.tools.sessions[session.key()] = &toolSessionState{
		grants: make(map[string]*toolGrant),
		calls:  make(map[string]activeToolCall),
	}
	return session, nil
}

func (session *ToolSession) key() toolSessionKey {
	if session == nil {
		return toolSessionKey{}
	}
	return toolSessionKey{caller: session.caller, session: session}
}

// GrantToolResource is for trusted user controls. Repeated rules for the same
// session and resource intersect. Widening requires explicit revoke and regrant.
func (s *Service) GrantToolResource(session *ToolSession, spec ToolResourceSpec, rule ToolRule) (handle string, err error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if session != nil && session.service == s {
		defer func() {
			status := model.ResultAllowed
			if err != nil {
				status = model.ResultDenied
			}
			resource := ToolResource{Handle: handle, ServerID: spec.ServerID, Account: spec.Account, ResourceID: spec.ResourceID}
			s.auditToolEvent(session.caller, ToolRequest{}, "", resource, model.ActionToolGrant, status, err)
		}()
	}

	state := s.tools.sessions[session.key()]
	ws := s.workspaces[spec.WorkspaceID]
	if state == nil || ws == nil || ws.disconnected ||
		(s.localOnlyLocked(ws) && session.caller.entry != "agent") ||
		spec.ServerID == "" || spec.Account == "" ||
		ws.serverID != spec.ServerID || ws.transferTarget.User != spec.Account {
		return "", ErrToolDenied
	}
	// Only grant resource kinds for which the service can verify the exact target.
	var localInfo os.FileInfo
	switch spec.Kind {
	case ToolWorkspaceResource:
		if spec.ResourceID != spec.WorkspaceID {
			return "", ErrToolDenied
		}
	case ToolDirectoryResource:
		if !validDiagnosticDirectory(spec.ResourceID) {
			return "", ErrToolArguments
		}
	case ToolLocalDirectoryResource:
		if session.caller.entry == "mcp" {
			remote := state.grants[spec.localFor]
			if !s.liveToolGrant(remote, time.Now()) || remote.workspace != ws || remote.spec.Kind != ToolDirectoryResource ||
				rule.effectivePermissions() & ^remote.permissions != 0 || filepath.Dir(spec.ResourceID) == spec.ResourceID {
				return "", ErrToolDenied
			}
			if remote.expiresAt.Before(rule.ExpiresAt) {
				rule.ExpiresAt = remote.expiresAt
			}
		} else if session.caller.entry != "agent" {
			return "", ErrToolDenied
		}
		if !filepath.IsAbs(spec.ResourceID) || filepath.Clean(spec.ResourceID) != spec.ResourceID {
			return "", ErrToolDenied
		}
		root, err := openLocalToolRoot(spec.ResourceID)
		if err != nil {
			return "", ErrToolDenied
		}
		defer root.Close()
		localInfo, err = root.Stat(".")
		if err != nil || !localInfo.IsDir() {
			return "", ErrToolDenied
		}
	default:
		return "", ErrToolDenied
	}
	// Preserve the Agent's existing host command + directory write requirement.
	if !rule.desktop && session.caller.entry == "agent" && (spec.Kind == ToolDirectoryResource || spec.Kind == ToolLocalDirectoryResource) && rule.effectivePermissions()&(ToolWrite|ToolShell) == ToolWrite|ToolShell {
		rule.Permissions |= toolRelease
	}
	return s.grantToolLocked(state, ws, spec, rule, nil, localInfo)
}

func (s *Service) grantToolLocked(state *toolSessionState, ws *workspace, spec ToolResourceSpec, rule ToolRule, db *toolDatabase, localInfo os.FileInfo) (string, error) {
	if rule.Mode > ToolAutonomous || rule.Permissions & ^toolPermissions != 0 ||
		!rule.ExpiresAt.After(time.Now()) {
		return "", ErrToolArguments
	}

	permissions := rule.effectivePermissions()
	if db != nil && db.profile.ReadOnly {
		permissions &^= changePermissions
	}
	for handle, grant := range state.grants {
		if !s.liveToolGrant(grant, time.Now()) {
			state.revoke(handle)
			continue
		}
		if grant.spec != spec || (db != nil && db.lifetime != grant.database.lifetime) ||
			(localInfo != nil && !os.SameFile(localInfo, grant.localInfo)) {
			continue
		}
		grant.permissions &= permissions
		wasNonProduction := grant.nonProduction
		previousActions := len(grant.actions)
		grant.nonProduction = grant.nonProduction && rule.NonProduction
		grant.actions = slices.DeleteFunc(grant.actions, func(action ToolActionAuthorization) bool {
			return !authorizedAction(rule.AutonomousActions, ToolRequest{Name: action.Name, Peer: action.Peer, Arguments: action.Arguments})
		})
		narrowed := wasNonProduction != grant.nonProduction || previousActions != len(grant.actions)
		earlier := rule.ExpiresAt.Before(grant.expiresAt)
		if earlier {
			grant.expiresAt = rule.ExpiresAt
		}
		for _, call := range state.calls {
			if call.releaseHost == grant && (earlier || grant.permissions&ToolShell == 0) {
				call.cancel()
			}
			if (call.grant == grant || call.peer == grant) && (earlier || narrowed || (call.grant == grant && grant.permissions&call.need != call.need || call.peer == grant && grant.permissions&call.peerNeed != call.peerNeed)) {
				call.cancel()
			}
		}
		return handle, nil
	}

	handle := uuid.NewString()
	grant := &toolGrant{
		endpoint: ws.transferTarget, conn: ws.conn, desktop: rule.desktop,
		spec: spec, workspace: ws, permissions: permissions, expiresAt: rule.ExpiresAt,
		database: db, localInfo: localInfo, nonProduction: rule.NonProduction, actions: cloneActions(rule.AutonomousActions),
	}
	if spec.Kind == ToolDirectoryResource {
		_, _ = rand.Read(grant.cursorKey[:])
	}
	if grant.desktop && grant.nonProduction {
		grant.nonProduction = s.desktopNonProduction(grant)
	}
	state.grants[handle] = grant

	if ws.conn != nil && !ws.toolWatch {
		ws.toolWatch = true
		go s.waitForWorkspaceDisconnect(spec.WorkspaceID, ws)
	}
	return handle, nil
}

func (s *Service) revokeExternalWorkspaceToolsLocked(ws *workspace) {
	for key, state := range s.tools.sessions {
		if key.caller.entry != "agent" {
			for handle, grant := range state.grants {
				if grant.workspace == ws {
					state.revoke(handle)
				}
			}
		}
	}
}

func (s *Service) RevokeToolResource(session *ToolSession, handle string) bool {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state := s.tools.sessions[session.key()]
	if state == nil || state.grants[handle] == nil {
		return false
	}
	state.revoke(handle)
	return true
}

func (state *toolSessionState) revoke(handle string) {
	grant := state.grants[handle]
	delete(state.grants, handle)
	if grant.spec.Kind == ToolDirectoryResource {
		for id, other := range state.grants {
			if other.spec.localFor == handle {
				state.revoke(id)
			}
		}
	}
	for _, call := range state.calls {
		if call.grant == grant || call.peer == grant || call.releaseHost == grant {
			call.cancel()
		}
	}
}

func (s *Service) CloseToolSession(session *ToolSession) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	s.closeToolSessionLocked(session.key())
}

func (s *Service) closeToolSessionLocked(key toolSessionKey) {
	if state := s.tools.sessions[key]; state != nil {
		delete(s.tools.sessions, key)
		for _, call := range state.calls {
			call.cancel()
		}
	}
}

func (s *Service) revokeWorkspaceToolsLocked(ws *workspace) {
	for _, state := range s.tools.sessions {
		for handle, grant := range state.grants {
			if grant.workspace == ws {
				state.revoke(handle)
			}
		}
	}
}

func (s *Service) liveToolGrant(grant *toolGrant, now time.Time) bool {
	return grant != nil && now.Before(grant.expiresAt) &&
		(s.workspaces[grant.spec.WorkspaceID] == grant.workspace || grant.workspace == &s.directDatabaseWorkspace) &&
		grant.workspace.transferTarget == grant.endpoint && (!grant.desktop || grant.workspace.conn == grant.conn) &&
		(grant.database != nil || grant.workspace.serverID == grant.spec.ServerID && grant.endpoint.User == grant.spec.Account) &&
		!grant.workspace.disconnected && (grant.database == nil || grant.database.lifetime.Err() == nil)
}

func (grant *toolGrant) allows(tool registeredTool) bool {
	return grant.spec.Kind == tool.kind && grant.permissions&tool.need == tool.need &&
		(tool.need&changePermissions == 0 || tool.change != nil)
}

func (grant *toolGrant) resource(handle string) ToolResource {
	return ToolResource{
		Handle: handle, ServerID: grant.spec.ServerID, Account: grant.spec.Account,
		Kind: grant.spec.Kind, ResourceID: grant.spec.ResourceID,
	}
}

// Paired operations need a live, sufficiently privileged peer in this session.
// A resource granted to another entry cannot satisfy that requirement.
func (s *Service) hasToolPeer(state *toolSessionState, handle string, tool registeredTool, now time.Time) bool {
	if _, ok := s.releasePermission(state, state.grants[handle], tool, nil); !ok {
		return false
	}
	if tool.peerKind == "" {
		return true
	}
	for _, peer := range state.grants {
		if s.liveToolGrant(peer, now) && tool.acceptsPeer(state.grants[handle], handle, peer) {
			return true
		}
	}
	return false
}

func (session *ToolSession) ListResources() ([]ToolResource, error) {
	if session == nil || session.service == nil {
		return nil, ErrToolDenied
	}
	s := session.service
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state := s.tools.sessions[session.key()]
	if state == nil {
		return nil, ErrToolDenied
	}
	resources := make([]ToolResource, 0, len(state.grants))
	now := time.Now()
	for handle, grant := range state.grants {
		if !s.liveToolGrant(grant, now) {
			continue
		}
		resource := grant.resource(handle)
		if session.caller.entry == "mcp" {
			resource.PairedWith = grant.spec.localFor
			resource.ExpiresAt = grant.expiresAt.Format(time.RFC3339Nano)
			resource.Writable = grant.permissions&ToolWrite != 0
			resource.Release = grant.permissions&toolRelease != 0
			if grant.spec.Kind == mcpShellResource || grant.spec.Kind == mcpJobResource {
				resource.Elevate = grant.permissions&ToolElevate != 0
				resource.Tools = append(resource.Tools, mcpProcessTool)
			}
		}
		for name, tool := range s.tools.registry {
			if grant.allows(tool) && s.hasToolPeer(state, handle, tool, now) {
				resource.Tools = append(resource.Tools, name)
			}
		}
		slices.Sort(resource.Tools)
		resources = append(resources, resource)
	}
	slices.SortFunc(resources, func(a, b ToolResource) int { return strings.Compare(a.Handle, b.Handle) })
	return resources, nil
}
