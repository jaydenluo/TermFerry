package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/model"
	"termferry/internal/sshx"
)

// AgentProcessRecord is the local reconciliation identity. It contains no
// command, credentials or output. Shells belong to the original grant; jobs
// can be recovered by the same trusted client with a fresh matching grant.
type AgentProcessRecord struct {
	ID          string `json:"id"`
	MCPRemoteID string `json:"mcpRemoteId,omitempty"`
	Kind        string `json:"kind"`
	ClientID    string `json:"clientId"`
	ServerID    string `json:"serverId"`
	Account     string `json:"account"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	HostKey     string `json:"hostKey"`
	Grant       string `json:"grant"`
}

const agentShellPermissions = ToolShell | ToolWrite | ToolElevate

func (s *Service) processDirectory() string { return filepath.Join(s.dataDir, "agent-processes") }

func (record AgentProcessRecord) matches(session *ToolSession, grant *toolGrant) bool {
	return record.MCPRemoteID == "" && record.ClientID == session.caller.clientID && record.matchesTarget(grant.workspace)
}

func (record AgentProcessRecord) matchesTarget(ws *workspace) bool {
	target := ws.transferTarget
	return record.ServerID == ws.serverID && record.Account == target.User && record.Host == target.Host && record.Port == target.Port && record.HostKey == target.HostKey
}

func (s *Service) readAgentProcess(id string) (AgentProcessRecord, error) {
	var record AgentProcessRecord
	data, err := os.ReadFile(filepath.Join(s.processDirectory(), id+".json"))
	if err != nil {
		return record, err
	}
	err = json.Unmarshal(data, &record)
	return record, err
}

// Reserve before dispatch. An interrupted remote launch is always reconciled
// through status, never repeated with the same identifier.
func (s *Service) reserveAgentProcess(record AgentProcessRecord) error {
	if err := os.MkdirAll(s.processDirectory(), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(s.processDirectory(), record.ID+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err = json.NewEncoder(file).Encode(record); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return syncProcessDirectory(s.processDirectory())
}

func syncProcessDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *Service) reserveProcessMarker(name string) error {
	file, err := os.OpenFile(filepath.Join(s.processDirectory(), name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return syncProcessDirectory(s.processDirectory())
}

func validProcessID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func validAgentProcessRequest(request sshx.AgentProcessRequest) bool {
	if request.TTL != 0 || request.OutputLimit < 0 || request.OutputLimit > sshx.AgentOutputLimit || request.StdoutOffset < 0 || request.StderrOffset < 0 || len(request.Command) > 16384 || strings.ContainsRune(request.Command, 0) {
		return false
	}
	if request.Operation != "submit" && request.Interactive || request.Operation != "input" && (request.InputID != "" || request.Input != "" || request.EndInput) {
		return false
	}
	switch request.Operation {
	case "exec":
		return request.ID == "" && request.CommandID == "" && strings.TrimSpace(request.Command) != ""
	case "job":
		return validProcessID(request.ID) && request.CommandID == "" && strings.TrimSpace(request.Command) != ""
	case "shell":
		return validProcessID(request.ID) && request.CommandID == "" && request.Command == ""
	case "submit":
		return validProcessID(request.ID) && validProcessID(request.CommandID) && strings.TrimSpace(request.Command) != ""
	case "input":
		return validProcessID(request.ID) && validProcessID(request.CommandID) && validProcessID(request.InputID) && request.Command == "" && len(request.Input) <= 512 && ((request.Input != "") != request.EndInput)
	case "status":
		return validProcessID(request.ID) && (request.CommandID == "" || validProcessID(request.CommandID)) && request.Command == ""
	case "cancel":
		return validProcessID(request.ID) && request.CommandID == "" && request.Command == ""
	default:
		return false
	}
}

// A restricted shell accepts only these complete, fixed commands. Never
// infer safety by looking for sudo, redirects or other shell syntax.
func processPermissions(request sshx.AgentProcessRequest) ToolPermission {
	if request.Operation == "exec" {
		switch request.Command {
		case "pwd", "/usr/bin/id", "/usr/bin/uname -a":
			return ToolShell
		}
	}
	return agentShellPermissions
}

func (session *ToolSession) agentProcessGrant(handle string, need ToolPermission) (*toolSessionState, *toolGrant, error) {
	if session == nil || session.service == nil || session.caller.entry != "agent" {
		return nil, nil, ErrToolDenied
	}
	s := session.service
	state := s.tools.sessions[session.key()]
	if state == nil {
		return nil, nil, ErrToolDenied
	}
	grant := state.grants[handle]
	if !s.liveToolGrant(grant, time.Now()) || grant.spec.Kind != ToolWorkspaceResource || grant.permissions&need != need || grant.workspace.conn == nil || s.tools.recoveryBlocked[grant.spec.ServerID] {
		return nil, nil, ErrToolDenied
	}
	return state, grant, nil
}

// ListAgentProcesses gives the trusted Agent entry the IDs to reconcile after
// reconnect or restart. Only records bound to the present SSH identity appear.
func (session *ToolSession) ListAgentProcesses(handle string) ([]AgentProcessRecord, error) {
	if session == nil || session.service == nil {
		return nil, ErrToolDenied
	}
	s := session.service
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	_, grant, err := session.agentProcessGrant(handle, agentShellPermissions)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.processDirectory())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []AgentProcessRecord
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		record, err := s.readAgentProcess(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		if record.matches(session, grant) && (record.Kind == "job" && !grant.desktop || record.Grant == handle) {
			records = append(records, record)
		}
	}
	return records, nil
}

// AgentProcess is the trusted Agent entry's explicit shell capability. Every
// effectful call requires a trusted interactive approval. Arbitrary commands
// do not have a generic rollback, so they are kept outside the automatic
// managed-change tool registry. Desktop shutdown stops Agent decisions; only
// a previously launched remote process may continue.
func (session *ToolSession) AgentProcess(ctx context.Context, handle string, request sshx.AgentProcessRequest) (sshx.AgentProcessResult, error) {
	return session.agentProcess(ctx, handle, request, uuid.NewString())
}

func (session *ToolSession) agentProcess(ctx context.Context, handle string, request sshx.AgentProcessRequest, callID string) (result sshx.AgentProcessResult, err error) {
	if session == nil || session.service == nil {
		return result, ErrToolDenied
	}
	if !validAgentProcessRequest(request) {
		return result, ErrToolArguments
	}
	s := session.service
	s.wsMu.Lock()
	state, grant, err := session.agentProcessGrant(handle, processPermissions(request))
	if err != nil {
		s.wsMu.Unlock()
		s.auditToolEvent(session.caller, ToolRequest{Name: "agent.process." + request.Operation, Resource: handle}, callID, ToolResource{}, model.ActionToolCall, model.ResultDenied, err)
		return result, err
	}
	target := grant.workspace.transferTarget
	resource := grant.resource(handle)
	ctx, cancel := context.WithDeadline(ctx, grant.expiresAt)
	defer cancel()
	state.calls[callID] = activeToolCall{grant: grant, need: processPermissions(request), cancel: cancel}
	approve := s.tools.approve
	expires := grant.expiresAt
	s.wsMu.Unlock()
	payload, _ := json.Marshal(request)
	auditRequest := ToolRequest{Arguments: payload, Name: "agent.process." + request.Operation, Resource: handle, TaskID: callID}
	if step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext); ok {
		step.task.mu.Lock()
		auditRequest.TaskID = step.task.state.ID
		step.task.mu.Unlock()
	}
	defer func() {
		s.wsMu.Lock()
		delete(state.calls, callID)
		s.wsMu.Unlock()
		outcome := model.ResultSuccess
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			outcome = model.ResultCanceled
		} else if err != nil {
			outcome = model.ResultFailure
		}
		s.auditToolEvent(session.caller, auditRequest, callID, resource, model.ActionToolResult, outcome, err)
	}()
	s.auditToolEvent(session.caller, auditRequest, callID, resource, model.ActionToolCall, model.ResultAllowed, nil)
	if err := s.checkOpsAgentShell(grant.spec.ServerID, request.Operation); err != nil {
		return result, err
	}
	recovery, _ := ctx.Value(agentProcessReconcileKey{}).(agentProcessReconciliation)
	taskCancel := recovery.cancel && recovery.id == request.ID && request.Operation == "cancel"
	if request.Operation != "status" && !taskCancel {
		command := request.Command
		if request.Operation == "input" && !request.EndInput {
			command = "stdin " + request.ID + "/" + request.CommandID + ": " + request.Input
		}
		if command == "" {
			command = request.Operation + " " + request.ID
		}
		approval := ToolApproval{Caller: session.caller.clientID, Destination: "agent", Tool: auditRequest.Name, Target: resource, Host: target.Host, ExpiresAt: expires, Protected: true, ToolChangePreview: ToolChangePreview{
			Version: callID, Command: command, Difference: "Process: " + request.ID + " Command: " + request.CommandID + " Input: " + request.InputID, Impact: "May execute arbitrary commands with the selected SSH account's privileges.", Risk: "high", Verification: "Inspect exit status and separate output streams.", Recovery: "Arbitrary commands require operator-defined recovery. Remote cancellation stops the process group."}}
		if !taskToolApproval(ctx, approve, approval) || ctx.Err() != nil {
			s.auditToolEvent(session.caller, auditRequest, callID, resource, model.ActionToolApproval, model.ResultDenied, ErrToolDenied)
			return result, ErrToolDenied
		}
		s.auditToolEvent(session.caller, auditRequest, callID, resource, model.ActionToolApproval, model.ResultAllowed, nil)
	}
	// Serialize validation and the dispatch reservation with grant revocation.
	s.wsMu.Lock()
	currentState, currentGrant, accessErr := session.agentProcessGrant(handle, processPermissions(request))
	if accessErr != nil || currentState != state || currentGrant != grant || ctx.Err() != nil {
		s.wsMu.Unlock()
		return result, ErrToolDenied
	}
	if err := s.checkOpsAgentShell(grant.spec.ServerID, request.Operation); err != nil {
		s.wsMu.Unlock()
		return result, err
	}
	if request.Operation != "status" {
		if err := checkpointAgentMutation(ctx, nil, "", ""); err != nil {
			s.wsMu.Unlock()
			return result, err
		}
	}
	if ctx.Err() != nil || !s.liveToolGrant(grant, time.Now()) {
		s.wsMu.Unlock()
		return result, ErrToolDenied
	}
	if request.Operation != "exec" {
		record, readErr := s.readAgentProcess(request.ID)
		switch {
		case os.IsNotExist(readErr) && (request.Operation == "job" || request.Operation == "shell"):
			record = AgentProcessRecord{ID: request.ID, Kind: request.Operation, ClientID: session.caller.clientID, ServerID: grant.spec.ServerID, Account: grant.spec.Account, Host: target.Host, Port: target.Port, HostKey: target.HostKey, Grant: handle}
			if target.HostKey == "" {
				s.wsMu.Unlock()
				return result, ErrToolDenied
			}
			if err = s.reserveAgentProcess(record); err != nil {
				s.wsMu.Unlock()
				return result, err
			}
		case readErr != nil:
			s.wsMu.Unlock()
			return result, readErr
		default:
			if !record.matches(session, grant) || (grant.desktop || record.Kind == "shell") && record.Grant != handle && !(recovery.id == request.ID && (request.Operation == "status" || request.Operation == "cancel")) || (request.Operation == "submit" || request.Operation == "input") && record.Kind != "shell" || request.CommandID != "" && record.Kind != "shell" || (request.Operation == "shell" || request.Operation == "job") && record.Kind != request.Operation {
				s.wsMu.Unlock()
				return result, ErrToolDenied
			}
			if request.Operation == "shell" || request.Operation == "job" {
				request.Operation = "status"
				request.Command = ""
			}
		}
		if request.Operation == "submit" || request.Operation == "input" {
			if _, statErr := os.Stat(filepath.Join(s.processDirectory(), request.ID+".closed")); !os.IsNotExist(statErr) {
				s.wsMu.Unlock()
				return result, ErrToolDenied
			}
			marker := request.ID + "." + request.CommandID + ".submitted"
			if request.Operation == "input" {
				marker = request.ID + "." + request.CommandID + "." + request.InputID + ".input"
			}
			markerErr := s.reserveProcessMarker(marker)
			if os.IsExist(markerErr) {
				request = sshx.AgentProcessRequest{Operation: "status", ID: request.ID, CommandID: request.CommandID, OutputLimit: request.OutputLimit, StdoutOffset: request.StdoutOffset, StderrOffset: request.StderrOffset}
			} else if markerErr != nil {
				s.wsMu.Unlock()
				return result, markerErr
			}
		}
		if request.Operation == "cancel" && record.Kind == "shell" {
			if markerErr := s.reserveProcessMarker(request.ID + ".closed"); markerErr != nil && !os.IsExist(markerErr) {
				s.wsMu.Unlock()
				return result, markerErr
			}
		}
		if request.Operation == "shell" {
			request.TTL = max(1, int64(time.Until(expires).Seconds()))
		}
	}
	conn := grant.workspace.conn
	s.wsMu.Unlock()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if request.Operation == "exec" {
		result, err = sshx.RunAgentCommand(ctx, conn, request.Command, request.OutputLimit)
	} else {
		result, err = sshx.AgentProcess(ctx, conn, request)
	}
	result.Stdout = SanitizeText(result.Stdout)
	result.Stderr = SanitizeText(result.Stderr)
	if err != nil {
		return result, fmt.Errorf("remote result uncertain: %w", err)
	}
	if ctx.Err() != nil {
		return sshx.AgentProcessResult{Status: "unknown"}, ctx.Err()
	}
	return result, nil
}

// startAgentProcessTool connects the explicit shell capability to the Agent
// run loop. It uses the same trusted approval handler and grant checks.
func (session *ToolSession) startAgentProcessTool(ctx context.Context, handle string, raw json.RawMessage) (ToolCall, error) {
	var request sshx.AgentProcessRequest
	if err := decodeAgentJSON(string(raw), &request); err != nil {
		return ToolCall{}, ErrToolArguments
	}
	if request.Operation != "list" && !validAgentProcessRequest(request) {
		return ToolCall{}, ErrToolArguments
	}
	if request.Operation == "list" && request != (sshx.AgentProcessRequest{Operation: "list"}) {
		return ToolCall{}, ErrToolArguments
	}
	s := session.service
	s.wsMu.Lock()
	_, grant, err := session.agentProcessGrant(handle, processPermissions(request))
	if err != nil {
		s.wsMu.Unlock()
		return ToolCall{}, err
	}
	resource := grant.resource(handle)
	localOnly := s.localOnlyLocked(grant.workspace)
	workspaceID := grant.spec.WorkspaceID
	s.wsMu.Unlock()
	done := make(chan ToolResult, 1)
	id := uuid.NewString()
	go func() {
		defer close(done)
		result := ToolResult{Source: resource, StartedAt: time.Now(), workspaceID: workspaceID, localOnly: localOnly}
		if request.Operation == "list" {
			records, err := session.ListAgentProcesses(handle)
			result.Content, result.Err = records, err
		} else {
			// Keep a full JSON page within the Agent evidence limit even for escaped
			// binary output. The offsets always address original remote bytes.
			request.OutputLimit = 512
			response, err := session.agentProcess(ctx, handle, request, id)
			result.Content, result.Err, result.Truncated = response, err, response.Truncated
		}
		s.wsMu.Lock()
		result.localOnly = result.localOnly || s.localOnlyLocked(grant.workspace)
		_, current, accessErr := session.agentProcessGrant(handle, processPermissions(request))
		s.wsMu.Unlock()
		if accessErr != nil || current != grant {
			result.Content, result.Err = nil, ErrToolDenied
		}
		result.Status = ToolSucceeded
		if result.Err != nil {
			result.Status = ToolFailed
		}
		if ctx.Err() != nil {
			result.Status, result.Err = ToolCanceled, ctx.Err()
		}
		done <- result
	}()
	return ToolCall{ID: id, Done: done, managedChange: request.Operation != "status" && request.Operation != "list"}, nil
}
