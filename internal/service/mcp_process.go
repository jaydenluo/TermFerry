package service

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/model"
	"termferry/internal/sshx"
)

const (
	mcpProcessTool   = "shell.process"
	mcpShellResource = "mcp_shell"
	mcpJobResource   = "mcp_job"
)

func mcpProcessInputs(resource ToolResource) string {
	const follow = "status (id, optional stdoutOffset, stderrOffset, outputLimit in bytes up to 32768), cancel (id, fresh requestId). Use status after uncertain delivery and to confirm cancellation. IDs are lowercase UUIDs."
	if resource.Kind == mcpJobResource {
		return "Only for job id " + resource.ResourceID + ". operation: " + follow
	}
	commands := "Only exact commands pwd, /usr/bin/id or /usr/bin/uname -a."
	if resource.Elevate {
		commands = "Arbitrary commands require separate elevation approval. Also shell (fresh id), submit (id, fresh commandId, command, optional interactive), input (id, commandId, fresh inputId, input up to 512 bytes or endInput=true when inputReady). Include commandId for shell command status."
	}
	return "Every command requires desktop approval. operation: exec or job (fresh id, command), " + follow + " " + commands + " Disconnected jobs require a new desktop grant for the exact job id."
}

// A reconnect is an explicit desktop delegation of one detached job. Neither
// the clientInfo string nor possession of a process ID authenticates a client.
func (s *Service) GrantMCPProcess(session *ToolSession, workspaceID, jobID string, elevate bool) (handle string, err error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state, ws := s.tools.sessions[session.key()], s.workspaces[workspaceID]
	if state == nil || session.caller.entry != "mcp" || ws == nil || ws.disconnected || ws.conn == nil ||
		ws.serverID == "" || ws.transferTarget.User == "" || ws.transferTarget.HostKey == "" ||
		strings.HasPrefix(workspaceID, "db-tunnel-") || s.localOnlyLocked(ws) || s.tools.recoveryBlocked[ws.serverID] {
		return "", ErrToolDenied
	}
	spec := ToolResourceSpec{WorkspaceID: workspaceID, ServerID: ws.serverID, Account: ws.transferTarget.User, Kind: mcpShellResource, ResourceID: workspaceID}
	rule := ToolRule{desktop: true, Mode: ToolCollaborative, Permissions: ToolShell, ExpiresAt: time.Now().Add(time.Hour)}
	if elevate {
		rule.Permissions = agentShellPermissions
	}
	defer func() {
		status := model.ResultAllowed
		if err != nil {
			status = model.ResultDenied
		}
		resource := ToolResource{Handle: handle, ServerID: spec.ServerID, Account: spec.Account, ResourceID: spec.ResourceID}
		name := mcpProcessTool
		if elevate {
			name += ".elevate"
		}
		s.auditToolEvent(session.caller, ToolRequest{Name: name}, "", resource, model.ActionToolGrant, status, err)
	}()
	if jobID == "" && spec.Account == "root" && !elevate {
		return "", ErrToolDenied
	}
	if jobID != "" {
		if elevate || !validProcessID(jobID) {
			return "", ErrToolDenied
		}
		spec.Kind, spec.ResourceID = mcpJobResource, jobID
		record, readErr := s.readAgentProcess(jobID)
		if readErr != nil || record.ID != jobID || !validProcessID(record.MCPRemoteID) || record.Kind != "job" || !record.matchesTarget(ws) {
			return "", ErrToolDenied
		}
		for _, other := range s.tools.sessions {
			for key, grant := range other.grants {
				if (key == record.Grant || grant.spec.Kind == mcpJobResource && grant.spec.ResourceID == jobID) && s.liveToolGrant(grant, time.Now()) {
					return "", ErrToolDenied
				}
			}
		}
	}
	for _, grant := range state.grants {
		if grant.spec == spec && s.liveToolGrant(grant, time.Now()) {
			return "", ErrToolDenied // require explicit revoke before changing privileges
		}
	}
	return s.grantToolLocked(state, ws, spec, rule, nil, nil)
}

type mcpProcessRequest struct {
	sshx.AgentProcessRequest
	RequestID string `json:"requestId,omitempty"`
}

func (p mcpProcessRequest) valid() bool {
	r := p.AgentProcessRequest
	if r.Operation == "cancel" {
		if !validProcessID(p.RequestID) {
			return false
		}
	} else if p.RequestID != "" {
		return false
	}
	if r.Operation == "exec" {
		if !validProcessID(r.ID) {
			return false
		}
		r.ID = ""
	}
	return validAgentProcessRequest(r)
}

func (p mcpProcessRequest) permissions(account string) ToolPermission {
	r := p.AgentProcessRequest
	switch r.Operation {
	case "status", "cancel":
		return ToolShell
	case "job":
		// Only complete, fixed commands qualify, even for a background job.
		r.Operation = "exec"
	}
	if account == "root" {
		return agentShellPermissions
	}
	return processPermissions(r)
}

func (session *ToolSession) startMCPProcess(ctx context.Context, request ToolRequest) (ToolCall, error) {
	s := session.service
	id := uuid.NewString()
	request.Arguments = bytes.Clone(request.Arguments)
	var p mcpProcessRequest
	valid := decodeAgentJSON(string(request.Arguments), &p) == nil && p.valid()
	if valid {
		request.TaskID, request.Name = p.ID, mcpProcessTool+"."+p.Operation
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state := s.tools.sessions[session.key()]
	var grant *toolGrant
	var resource ToolResource
	if state != nil {
		grant = state.grants[request.Resource]
		if grant != nil {
			resource = grant.resource(request.Resource)
		}
	}
	deny := func(err error) (ToolCall, error) {
		s.auditToolEvent(session.caller, request, id, resource, model.ActionToolCall, model.ResultDenied, err)
		return ToolCall{}, err
	}
	if !s.liveToolGrant(grant, time.Now()) || request.Peer != "" ||
		(grant.spec.Kind != mcpShellResource && grant.spec.Kind != mcpJobResource) {
		return deny(ErrToolDenied)
	}
	if !valid {
		return deny(ErrToolArguments)
	}
	need := p.permissions(resource.Account)
	if grant.permissions&need != need || grant.spec.Kind == mcpJobResource && (grant.spec.ResourceID != p.ID || p.Operation != "status" && p.Operation != "cancel") {
		return deny(ErrToolDenied)
	}
	if err := ctx.Err(); err != nil {
		return deny(err)
	}
	execute := func(ctx context.Context, target ToolTarget) (ToolOutput, error) {
		return session.executeMCPProcess(ctx, id, request, target, p)
	}
	return session.queueToolLocked(ctx, state, id, request, grant, nil, execute, registeredTool{kind: grant.spec.Kind, need: need, agentProcess: true})
}

// Validate ownership both before prompting and at the dispatch boundary.
// Only server-generated IDs ever address a remote process directory.
func (session *ToolSession) checkMCPProcess(target ToolTarget, p mcpProcessRequest) (AgentProcessRecord, error) {
	s := session.service
	g := target.grant
	state := s.tools.sessions[session.key()]
	var record AgentProcessRecord
	need := p.permissions(target.Account)
	if state == nil || state.grants[target.Handle] != g || !s.liveToolGrant(g, time.Now()) || s.localOnlyLocked(g.workspace) ||
		g.permissions&need != need || s.tools.recoveryBlocked[g.spec.ServerID] {
		return record, ErrToolDenied
	}
	if err := s.checkOpsAgentShell(target.ServerID, p.Operation); err != nil {
		return record, err
	}
	if p.Operation == "exec" {
		return record, nil
	}
	record, err := s.readAgentProcess(p.ID)
	if p.Operation == "job" || p.Operation == "shell" {
		if !os.IsNotExist(err) {
			return record, ErrToolDenied
		}
		return AgentProcessRecord{ID: p.ID, Kind: p.Operation, ClientID: session.caller.clientID, Grant: target.Handle, ServerID: target.ServerID,
			Account: target.Account, Host: g.endpoint.Host, Port: g.endpoint.Port, HostKey: g.endpoint.HostKey}, nil
	}
	if err != nil || record.ID != p.ID || !validProcessID(record.MCPRemoteID) || !record.matchesTarget(g.workspace) ||
		(g.spec.Kind == mcpJobResource && record.Kind != "job") ||
		(g.spec.Kind == mcpShellResource && (record.Grant != target.Handle || record.ClientID != session.caller.clientID)) ||
		(p.CommandID != "" && record.Kind != "shell") {
		return record, ErrToolDenied
	}
	if p.Operation == "submit" || p.Operation == "input" {
		if _, err := os.Stat(filepath.Join(s.processDirectory(), p.ID+".closed")); !os.IsNotExist(err) {
			return record, ErrToolDenied
		}
	}
	return record, nil
}

func (p mcpProcessRequest) nonce() string {
	switch p.Operation {
	case "cancel":
		return p.RequestID
	case "submit":
		return p.CommandID
	case "input":
		return p.InputID
	default:
		return p.ID
	}
}

func (session *ToolSession) executeMCPProcess(ctx context.Context, id string, request ToolRequest, target ToolTarget, p mcpProcessRequest) (ToolOutput, error) {
	s, g := session.service, target.grant
	s.wsMu.Lock()
	_, err := session.checkMCPProcess(target, p)
	approve, expires := s.tools.approve, g.expiresAt
	s.wsMu.Unlock()
	if err != nil {
		return ToolOutput{}, err
	}
	if p.Operation != "status" {
		// Consume one-shot identifiers before approval, including concurrent
		// duplicates and requests whose response was lost.
		if err := os.MkdirAll(s.processDirectory(), 0700); err != nil {
			return ToolOutput{}, fmt.Errorf("process storage unavailable")
		}
		if err := s.reserveProcessMarker("mcp-" + p.nonce() + ".request"); err != nil {
			if os.IsExist(err) {
				return ToolOutput{}, ErrToolDenied
			}
			return ToolOutput{}, fmt.Errorf("cannot persist process request")
		}
		command := p.Command
		if command == "" {
			command = p.Operation + " " + p.ID
		}
		if p.Operation == "input" {
			command = fmt.Sprintf("stdin %q EOF=%t", p.Input, p.EndInput)
		}
		approval := ToolApproval{Caller: session.caller.clientID, Destination: "mcp", Tool: request.Name, Target: target.ToolResource,
			Host: g.endpoint.Host, ExpiresAt: expires, Protected: true, ToolChangePreview: ToolChangePreview{
				Version: id, Command: command, Difference: fmt.Sprintf("Process %s · command %s · input %s · interactive=%t", p.ID, p.CommandID, p.InputID, p.Interactive),
				Impact: "Run as the selected SSH account. Background jobs can outlive this grant.", Risk: "high",
				Verification: "Check status and output streams.", Recovery: "Cancel the process group. Changes have no automatic rollback."}}
		decide := func() bool {
			accepted := ctx.Err() == nil && taskToolApproval(ctx, approve, approval) && ctx.Err() == nil
			decision := request
			decision.Name = approval.Tool
			if !accepted {
				s.auditToolEvent(session.caller, decision, id, target.ToolResource, model.ActionToolApproval, model.ResultDenied, ErrToolDenied)
				return false
			}
			s.auditToolEvent(session.caller, decision, id, target.ToolResource, model.ActionToolApproval, model.ResultAllowed, nil)
			return true
		}
		if !decide() {
			return ToolOutput{}, ErrToolDenied
		}
		if p.permissions(target.Account)&ToolElevate != 0 {
			approval.Tool = mcpProcessTool + ".elevate"
			approval.Impact = "单独批准提权风险 / Allow arbitrary commands, writes and possible privilege escalation for this request only."
			if !decide() {
				return ToolOutput{}, ErrToolDenied
			}
		}
	}
	s.wsMu.Lock()
	record, err := session.checkMCPProcess(target, p)
	r := p.AgentProcessRequest
	if err == nil && ctx.Err() == nil {
		switch p.Operation {
		case "shell", "job":
			record.MCPRemoteID = uuid.NewString()
			err = s.reserveAgentProcess(record)
			if p.Operation == "shell" {
				r.TTL = max(1, int64(time.Until(expires).Seconds()))
			}
		case "cancel":
			if record.Kind == "shell" {
				err = s.reserveProcessMarker(p.ID + ".closed")
				if os.IsExist(err) {
					err = nil
				}
			}
		}
	}
	s.wsMu.Unlock()
	if err != nil || ctx.Err() != nil {
		return ToolOutput{}, ErrToolDenied
	}
	var result sshx.AgentProcessResult
	if p.Operation == "exec" {
		result, err = sshx.RunAgentCommand(ctx, g.conn, r.Command, r.OutputLimit)
	} else {
		r.ID = record.MCPRemoteID
		result, err = sshx.AgentProcess(ctx, g.conn, r)
	}
	if err != nil {
		return ToolOutput{}, fmt.Errorf("remote result uncertain: %w", err)
	}
	return ToolOutput{Content: result, Truncated: result.Truncated}, nil
}
