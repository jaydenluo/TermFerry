package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/localmcp"
	"termferry/internal/model"
)

// MCPWorkspace is derived from live desktop SSH connections; credentials are
// never included in the settings view.
type MCPWorkspace struct {
	ID       string `json:"id"`
	ServerID string `json:"serverId"`
	Alias    string `json:"alias"`
	Account  string `json:"account"`
}

func (s *Service) MCPWorkspaces() []MCPWorkspace {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	workspaces := []MCPWorkspace{}
	for id, ws := range s.workspaces {
		if ws.disconnected || s.localOnlyLocked(ws) || strings.HasPrefix(id, "db-tunnel-") {
			continue
		}
		workspaces = append(workspaces, MCPWorkspace{id, ws.serverID, ws.transferTarget.Alias, ws.transferTarget.User})
	}
	slices.SortFunc(workspaces, func(a, b MCPWorkspace) int { return strings.Compare(a.ID, b.ID) })
	return workspaces
}

// MCPDatabase describes one already open pool. The nonce changes when the
// desktop reconnects, even when reusing the same saved profile.
type MCPDatabase struct {
	ID           string `json:"id"`
	WorkspaceID  string `json:"workspaceId"`
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	Account      string `json:"account"`
	Engine       string `json:"engine"`
	Database     string `json:"database"`
	ReadOnly     bool   `json:"readOnly"`
}

func (s *Service) MCPDatabases() []MCPDatabase {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	result := []MCPDatabase{}
	collect := func(id string, ws *workspace) {
		if ws.disconnected || s.localOnlyLocked(ws) {
			return
		}
		ws.database.mu.Lock()
		defer ws.database.mu.Unlock()
		for connectionID, bound := range ws.database.sessions {
			p := bound.profile
			if bound.ctx.Err() != nil || (p.Engine != DatabasePostgres && p.Engine != DatabaseMySQL) {
				continue
			}
			if bound.mcpID == "" {
				bound.mcpID = uuid.NewString()
			}
			for db, pool := range bound.pools {
				if pool != nil && toolDatabaseIdentifier.MatchString(db) {
					result = append(result, MCPDatabase{bound.mcpID, id, connectionID, p.Name, p.Username, p.Engine, db, p.ReadOnly})
				}
			}
		}
	}
	collect(directDatabaseWorkspaceID, &s.directDatabaseWorkspace)
	for id, ws := range s.workspaces {
		collect(id, ws)
	}
	slices.SortFunc(result, func(a, b MCPDatabase) int {
		return strings.Compare(a.ID+"/"+a.Database, b.ID+"/"+b.Database)
	})
	return result
}

func mcpRule(write, release bool) ToolRule {
	rule := ToolRule{ExpiresAt: time.Now().Add(time.Hour)}
	if write {
		rule.Mode, rule.Permissions = ToolAutonomous, ToolWrite
		if release {
			rule.Permissions |= toolRelease
		}
	}
	return rule
}

func (s *Service) GrantMCPDatabase(session *ToolSession, workspaceID, connectionID, id, database, schema string, write bool) (string, error) {
	if session == nil || session.caller.entry != "mcp" || id == "" {
		return "", ErrToolDenied
	}
	return s.grantDatabaseToolResource(session, workspaceID, connectionID, database, schema, mcpRule(write, false), id)
}

func (s *Service) GrantMCPWorkspace(session *ToolSession, workspaceID, directory string, write bool) (string, error) {
	return s.GrantMCPDirectory(session, workspaceID, directory, write, false)
}

func (s *Service) GrantMCPDirectory(session *ToolSession, workspaceID, directory string, write, release bool) (string, error) {
	if session == nil || session.caller.entry != "mcp" || strings.HasPrefix(workspaceID, "db-tunnel-") ||
		(write && (directory == "" || directory == "/")) || (release && !write) {
		return "", ErrToolDenied
	}
	target, err := s.WorkspaceTransferTarget(workspaceID)
	if err != nil {
		return "", ErrToolDenied
	}
	spec := ToolResourceSpec{WorkspaceID: workspaceID, ServerID: target.ServerID, Account: target.User, Kind: ToolWorkspaceResource, ResourceID: workspaceID}
	if directory != "" {
		spec.Kind = ToolDirectoryResource
		spec.ResourceID = directory
	}
	return s.GrantToolResource(session, spec, mcpRule(write, release))
}

// The desktop supplies its native picker result. No client-provided path is
// accepted by the protocol. GrantToolResource rechecks the exact pair under lock.
func (s *Service) GrantMCPLocalDirectory(session *ToolSession, handle, directory string, write, release bool) (string, error) {
	if session == nil || session.caller.entry != "mcp" || (release && !write) {
		return "", ErrToolDenied
	}
	s.wsMu.Lock()
	state := s.tools.sessions[session.key()]
	if state == nil || state.grants[handle] == nil {
		s.wsMu.Unlock()
		return "", ErrToolDenied
	}
	spec := state.grants[handle].spec
	s.wsMu.Unlock()
	spec.Kind, spec.ResourceID, spec.localFor = ToolLocalDirectoryResource, directory, handle
	return s.GrantToolResource(session, spec, mcpRule(write, release))
}

func (s *Service) MCPAudit() ([]model.AuditLog, error) {
	rows, err := s.RecentAudit(500)
	if err != nil {
		return nil, err
	}
	result := []model.AuditLog{}
	for _, row := range rows {
		var detail struct {
			Destination string `json:"destination"`
		}
		if json.Unmarshal([]byte(row.Detail), &detail) == nil && detail.Destination == "mcp" {
			result = append(result, row)
		}
	}
	return result, nil
}

func (session *ToolSession) AuditMCPRevocation(handle string) bool {
	if !session.service.RevokeToolResource(session, handle) {
		return false
	}
	session.service.auditToolEvent(session.caller, ToolRequest{Resource: handle}, "", ToolResource{}, model.ActionToolGrant, model.ResultCanceled, nil)
	return true
}

type MCPHandler struct{ Session *ToolSession }

// Stable entry names let clients enumerate tools before the user grants access;
// the resource listing contains the exact available registered tool names.
func (h MCPHandler) ListTools() (any, error) {
	if _, err := h.Session.ListResources(); err != nil {
		return nil, err
	}
	object := func(props map[string]any, required []string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	}
	stringField := map[string]string{"type": "string"}
	return []map[string]any{
		{"name": "termferry_resources", "description": "List authorized TermFerry resources, available tools and their argument descriptions. Ask the user to grant the active MCP session access in TermFerry Settings if empty.", "inputSchema": object(map[string]any{}, nil)},
		{"name": "termferry_call", "description": "Call a registered TermFerry tool on an authorized resource using the exact tool name, resource handle and arguments from termferry_resources. Managed changes require desktop approval.", "inputSchema": object(map[string]any{"name": stringField, "resource": stringField, "peer": stringField, "arguments": map[string]any{"type": "object"}}, []string{"name", "resource", "arguments"})},
	}, nil
}

func (h MCPHandler) CallTool(ctx context.Context, name string, raw json.RawMessage) (any, error) {
	switch name {
	case "termferry_resources":
		if err := decodeAgentJSON(string(raw), &struct{}{}); err != nil {
			return nil, ErrToolArguments
		}
		resources, err := h.Session.ListResources()
		if err != nil {
			return nil, err
		}
		type describedResource struct {
			ToolResource
			Inputs map[string]string `json:"inputs"`
		}
		result := make([]describedResource, 0, len(resources))
		for _, resource := range resources {
			if resource.Kind == ToolLocalDirectoryResource {
				// Relative paths and the paired handle suffice for external clients.
				resource.ResourceID = "local"
			}
			inputs := map[string]string{}
			for _, tool := range resource.Tools {
				inputs[tool] = agentToolInputs[tool]
				if tool == mcpProcessTool {
					inputs[tool] = mcpProcessInputs(resource)
				}
			}
			result = append(result, describedResource{resource, inputs})
		}
		return localmcp.Result(SanitizeValue(result), false), nil
	case "termferry_call":
		var input struct {
			Name      string          `json:"name"`
			Resource  string          `json:"resource"`
			Peer      string          `json:"peer"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := decodeAgentJSON(string(raw), &input); err != nil {
			return nil, ErrToolArguments
		}
		call, err := h.Session.Start(ctx, ToolRequest{TaskID: uuid.NewString(), Name: input.Name, Resource: input.Resource, Peer: input.Peer, Arguments: input.Arguments})
		if err != nil {
			return nil, err
		}
		result := <-call.Done
		if result.localOnly {
			return nil, ErrToolDenied
		}
		return localmcp.Result(SanitizeValue(struct {
			ToolResult
			Error string `json:"error,omitempty"`
		}{result, toolError(result.Err)}), result.Status != ToolSucceeded), nil
	default:
		return nil, ErrToolDenied
	}
}

func toolError(err error) string {
	if err == nil {
		return ""
	}
	return SanitizeText(err.Error())
}
