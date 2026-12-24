package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"termferry/internal/model"
)

type ToolRequest struct {
	automatic bool
	Name      string          `json:"name"`
	Peer      string          `json:"peer,omitempty"`
	Resource  string          `json:"resource"`
	Arguments json.RawMessage `json:"arguments"`
	TaskID    string          `json:"taskId,omitempty"`
}

type ToolStatus string

const (
	ToolSucceeded ToolStatus = "succeeded"
	ToolFailed    ToolStatus = "failed"
	ToolCanceled  ToolStatus = "canceled"
)

type ToolOutput struct {
	Content    any    `json:"content,omitempty"`
	NextCursor string `json:"nextCursor,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
	// Known credentials supplied by the trusted handler are removed at the boundary.
	secrets []string
}

// ToolTextFragments are consecutive pieces of one output. The boundary joins
// them before filtering, so a credential split across pieces is still removed.
type ToolTextFragments []string

type ToolResult struct {
	changeState string
	Status      ToolStatus   `json:"status"`
	Source      ToolResource `json:"source"`
	StartedAt   time.Time    `json:"startedAt"`
	ToolOutput
	Err error `json:"-"`
	// Preserve the data policy at collection time for later model turns.
	workspaceID, peerWorkspaceID string
	localOnly                    bool
}

type ToolCall struct {
	ID            string
	Done          <-chan ToolResult
	managedChange bool
}

// ToolTarget contains the exact resource and connection selected by the
// service. Handlers must use this binding and honor the execution context.
type ToolTarget struct {
	releaseBuild *releaseBuild
	ToolResource
	workspace                   *workspace
	grant                       *toolGrant
	peer                        *ToolTarget
	changeVersion, changeBackup string
	changeBackupVerified        bool
}

type toolExecution func(context.Context, ToolTarget) (ToolOutput, error)

type registeredTool struct {
	parameters    map[string]any
	kind          string
	peerKind      string
	readPeer      bool
	need          ToolPermission
	partialOnStop bool
	agentProcess  bool
	prepare       func(json.RawMessage) (toolExecution, error)
	verification  *toolVerification
	change        *toolChangePolicy
}

// toolVerification pairs an effectful operation with a read-only observation
// and checks that the result confirms the operation's expected state.
type toolVerification struct {
	name    string
	matches func(changeArgs, observationArgs json.RawMessage, observed any) bool
}

// registerTool is a trusted Go registration API. Validation must be pure.
// Handlers receive only validated parameters and the service-resolved target.
// Declare every reachable capability. An unrestricted shell can also write
// and attempt elevation, so it would require all three permissions.
func registerTool[P any](
	s *Service, name, kind string, need ToolPermission,
	validate func(P) error, execute func(context.Context, ToolTarget, P) (ToolOutput, error),
	verification ...toolVerification,
) error {
	return registerPairedTool(s, name, kind, "", need, validate, execute, verification...)
}

func registerPairedTool[P any](
	s *Service, name, kind, peerKind string, need ToolPermission,
	validate func(P) error, execute func(context.Context, ToolTarget, P) (ToolOutput, error),
	verification ...toolVerification,
) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(kind) == "" ||
		need & ^toolPermissions != 0 || validate == nil || execute == nil {
		return ErrToolArguments
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if s.tools.closed {
		return ErrToolDenied
	}
	if _, exists := s.tools.registry[name]; exists {
		return fmt.Errorf("tool already registered: %s", name)
	}
	var check *toolVerification
	if len(verification) != 0 {
		if len(verification) != 1 || need == 0 || verification[0].matches == nil {
			return ErrToolArguments
		}
		verifier, ok := s.tools.registry[verification[0].name]
		if !ok || verifier.kind != kind || verifier.peerKind != peerKind || verifier.need != 0 {
			return ErrToolArguments
		}
		selected := verification[0]
		check = &selected
	}
	if s.tools.registry == nil {
		s.tools.registry = make(map[string]registeredTool)
	}
	s.tools.registry[name] = registeredTool{
		parameters:    parameterSchema(reflect.TypeFor[P](), 0),
		kind:          kind,
		peerKind:      peerKind,
		need:          need,
		partialOnStop: kind == ToolDirectoryResource && name == diagnosticDiskTool,
		verification:  check,
		prepare: func(raw json.RawMessage) (toolExecution, error) {
			raw = bytes.TrimSpace(raw)
			if len(raw) == 0 || raw[0] != '{' || !utf8.Valid(raw) || !json.Valid(raw) {
				return nil, ErrToolArguments
			}
			var params P
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&params); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrToolArguments, err)
			}
			if err := validate(params); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrToolArguments, err)
			}
			return func(ctx context.Context, target ToolTarget) (ToolOutput, error) {
				return execute(ctx, target, params)
			}, nil
		},
	}
	return nil
}

// Start authorizes, validates and queues a call. Authorization is checked
// again at dispatch, after validation and any scheduling delay.
func (session *ToolSession) Start(ctx context.Context, request ToolRequest) (ToolCall, error) {
	if session == nil || session.service == nil {
		return ToolCall{}, ErrToolDenied
	}
	s := session.service
	if session.caller.entry == "mcp" && request.Name == mcpProcessTool {
		return session.startMCPProcess(ctx, request)
	}
	if err := ctx.Err(); err != nil {
		s.auditToolEvent(session.caller, request, "", ToolResource{}, model.ActionToolCall, model.ResultCanceled, err)
		return ToolCall{}, err
	}
	s.wsMu.Lock()
	state := s.tools.sessions[session.key()]
	tool := s.tools.registry[request.Name]
	var grant, peer *toolGrant
	if state != nil {
		grant = state.grants[request.Resource]
		peer = state.grants[request.Peer]
	}
	allowed := tool.prepare != nil && s.liveToolGrant(grant, time.Now()) && grant.allows(tool) && s.validToolPeer(tool, grant, request.Resource, request.Peer, peer)
	var resource ToolResource
	if grant != nil {
		resource = grant.resource(request.Resource)
	}
	s.wsMu.Unlock()
	if !allowed {
		s.auditToolEvent(session.caller, request, "", resource, model.ActionToolCall, model.ResultDenied, ErrToolDenied)
		return ToolCall{}, ErrToolDenied
	}
	request.Arguments = bytes.Clone(request.Arguments)
	execute, err := tool.prepare(request.Arguments)
	if err != nil {
		s.auditToolEvent(session.caller, request, "", resource, model.ActionToolCall, model.ResultFailure, ErrToolArguments)
		return ToolCall{}, ErrToolArguments
	}

	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if s.tools.sessions[session.key()] != state || state.grants[request.Resource] != grant ||
		!s.liveToolGrant(grant, time.Now()) || !grant.allows(tool) || state.grants[request.Peer] != peer || !s.validToolPeer(tool, grant, request.Resource, request.Peer, peer) {
		s.auditToolEvent(session.caller, request, "", resource, model.ActionToolCall, model.ResultDenied, ErrToolDenied)
		return ToolCall{}, ErrToolDenied
	}
	if err := ctx.Err(); err != nil {
		s.auditToolEvent(session.caller, request, "", resource, model.ActionToolCall, model.ResultCanceled, err)
		return ToolCall{}, err
	}
	return session.queueToolLocked(ctx, state, uuid.NewString(), request, grant, peer, execute, tool)
}

// Caller holds wsMu and has validated the request against these live grants.
func (session *ToolSession) queueToolLocked(ctx context.Context, state *toolSessionState, id string, request ToolRequest, grant, peer *toolGrant, execute toolExecution, tool registeredTool) (ToolCall, error) {
	s := session.service
	resource := grant.resource(request.Resource)
	releaseHost, ok := s.releasePermission(state, grant, tool, nil)
	if !ok {
		s.auditToolEvent(session.caller, request, "", resource, model.ActionToolCall, model.ResultDenied, ErrToolDenied)
		return ToolCall{}, ErrToolDenied
	}
	deadline := grant.expiresAt
	if releaseHost != nil && releaseHost.expiresAt.Before(deadline) {
		deadline = releaseHost.expiresAt
	}
	if peer != nil && peer.expiresAt.Before(deadline) {
		deadline = peer.expiresAt
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	call := activeToolCall{releaseHost: releaseHost, grant: grant, peer: peer, need: tool.need, peerNeed: tool.peerPermission(), cancel: cancel}
	executionCtx := ctx
	if tool.partialOnStop {
		executionCtx, call.stop = context.WithCancel(ctx)
	}
	state.calls[id] = call
	target := ToolTarget{ToolResource: resource, workspace: grant.workspace, grant: grant}
	if peer != nil {
		target.peer = &ToolTarget{ToolResource: peer.resource(request.Peer), workspace: peer.workspace, grant: peer}
	}
	stopDatabase := func() {}
	if grant.database != nil {
		stop := context.AfterFunc(grant.database.lifetime, cancel)
		stopDatabase = func() { stop() }
	}
	if peer != nil && peer.database != nil {
		stopPrimary := stopDatabase
		stop := context.AfterFunc(peer.database.lifetime, cancel)
		stopDatabase = func() { stopPrimary(); stop() }
	}
	done := make(chan ToolResult, 1)
	s.auditToolEvent(session.caller, request, id, resource, model.ActionToolCall, model.ResultAllowed, nil)
	go func() {
		defer stopDatabase()
		session.run(ctx, executionCtx, state, id, request, target, execute, tool, done)
	}()
	return ToolCall{ID: id, Done: done, managedChange: tool.change != nil}, nil
}

func (tool registeredTool) peerPermission() ToolPermission {
	if tool.readPeer {
		return 0
	}
	return tool.need
}

func (tool registeredTool) acceptsPeer(grant *toolGrant, resource string, peer *toolGrant) bool {
	if grant.desktop && tool.peerKind == ToolLocalDirectoryResource && grant.workspace != peer.workspace {
		return false
	}
	return (peer.spec.localFor == "" || peer.spec.localFor == resource) && peer.spec.Kind == tool.peerKind && peer.permissions&tool.peerPermission() == tool.peerPermission()
}

func (s *Service) validToolPeer(tool registeredTool, grant *toolGrant, resource, handle string, peer *toolGrant) bool {
	if tool.peerKind == "" {
		return handle == ""
	}
	return s.liveToolGrant(peer, time.Now()) && tool.acceptsPeer(grant, resource, peer)
}

func (s *Service) auditToolEvent(caller toolCaller, request ToolRequest, callID string, resource ToolResource, action model.ActionType, status model.ResultType, err error) {
	target := resource.ResourceID
	if target == "" {
		target = request.Resource
	}
	fields := map[string]string{
		"taskId":      SanitizeText(request.TaskID),
		"caller":      SanitizeText(caller.clientID),
		"destination": caller.entry,
		"target":      SanitizeText(target),
		"peer":        SanitizeText(request.Peer),
		"tool":        SanitizeText(request.Name),
		"callId":      callID,
	}
	if resource.Handle != "" {
		fields["grantId"] = resource.Handle
	}
	if len(request.Arguments) != 0 && action == model.ActionToolApproval {
		fields["decision"] = "interactive"
		if request.automatic {
			fields["decision"] = "automatic"
		}
		fields["actionDigest"] = fmt.Sprintf("%x", sha256.Sum256(request.Arguments))
	}
	if err != nil {
		fields["error"] = SanitizeText(err.Error())
	}
	detail, _ := json.Marshal(fields)
	s.appendAudit(resource.ServerID, resource.Account, action, status, "", string(detail))
}

func (session *ToolSession) run(ctx, executionCtx context.Context, state *toolSessionState, id string, request ToolRequest, target ToolTarget, execute toolExecution, tool registeredTool, done chan<- ToolResult) {
	s := session.service
	result := ToolResult{Source: target.ToolResource}
	var changeState string
	s.wsMu.Lock()
	call := state.calls[id]
	now := time.Now()
	if ctx.Err() == nil && s.liveToolGrant(call.grant, now) && (call.peer == nil || s.liveToolGrant(call.peer, now)) {
		result.StartedAt = now
		result.workspaceID = call.grant.spec.WorkspaceID
		if call.peer != nil {
			result.peerWorkspaceID = call.peer.spec.WorkspaceID
		}
		result.localOnly = s.localOnlyLocked(call.grant.workspace) || call.peer != nil && s.localOnlyLocked(call.peer.workspace)
	}
	s.wsMu.Unlock()

	if !result.StartedAt.IsZero() && ctx.Err() == nil {
		if tool.agentProcess {
			// Arbitrary processes use interactive approvals and have no automatic rollback.
			result.ToolOutput, result.Err = execute(executionCtx, target)
		} else if tool.need&changePermissions != 0 {
			result.ToolOutput, result.Err = session.executeChange(executionCtx, state, id, request, target, execute, tool, &changeState)
		} else {
			if result.Err = agentStepBoundary(executionCtx); result.Err == nil {
				result.ToolOutput, result.Err = execute(executionCtx, target)
			}
		}
		secrets := result.secrets
		result.secrets = nil
		result.Content = SanitizeValue(result.Content, secrets...)
		if SanitizeText(result.NextCursor, secrets...) != result.NextCursor {
			result.NextCursor = ""
		}
		if result.Err != nil {
			if clean := SanitizeText(result.Err.Error(), secrets...); clean != result.Err.Error() {
				if errors.Is(result.Err, ErrToolRecoveryRequired) {
					result.Err = fmt.Errorf("%w: %s", ErrToolRecoveryRequired, clean)
				} else {
					result.Err = fmt.Errorf("%s", clean)
				}
			}
		}
	}

	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	defer close(done)
	defer call.cancel()
	delete(state.calls, id)
	result.localOnly = result.localOnly || s.localOnlyLocked(call.grant.workspace) || call.peer != nil && s.localOnlyLocked(call.peer.workspace)
	if errors.Is(result.Err, ErrToolRecoveryRequired) || (tool.change != nil && tool.change.manual && result.Content != nil && result.Err != nil) {
		result.Status = ToolFailed
	} else if tool.change != nil && tool.change.manual && result.Content != nil {
		result.Status = ToolSucceeded
	} else if err := ctx.Err(); err != nil {
		result = ToolResult{Status: ToolCanceled, Source: result.Source, StartedAt: result.StartedAt, Err: err}
	} else if !time.Now().Before(call.grant.expiresAt) {
		result = ToolResult{Status: ToolCanceled, Source: result.Source, StartedAt: result.StartedAt, Err: context.DeadlineExceeded}
	} else if !s.liveToolGrant(call.grant, time.Now()) || (call.peer != nil && !s.liveToolGrant(call.peer, time.Now())) {
		result = ToolResult{Status: ToolCanceled, Source: result.Source, StartedAt: result.StartedAt, Err: ErrToolDenied}
	} else if call.stop != nil && executionCtx.Err() != nil {
		result.Status = ToolCanceled
		result.Err = executionCtx.Err()
	} else if result.Err != nil {
		result.Status = ToolFailed
	} else {
		result.Status = ToolSucceeded
	}
	result.changeState = changeState
	auditResult := model.ResultSuccess
	switch result.Status {
	case ToolCanceled:
		auditResult = model.ResultCanceled
	case ToolFailed:
		auditResult = model.ResultFailure
		if tool.agentProcess && errors.Is(result.Err, ErrToolDenied) {
			auditResult = model.ResultDenied
		}
	}
	s.auditToolEvent(session.caller, request, id, target.ToolResource, model.ActionToolResult, auditResult, result.Err)
	done <- result
}

// Cancel only affects an active call owned by this session.
func (session *ToolSession) Cancel(id string) bool {
	if session == nil || session.service == nil {
		return false
	}
	s := session.service
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	state := s.tools.sessions[session.key()]
	if state == nil {
		return false
	}
	call, ok := state.calls[id]
	if ok {
		if call.stop != nil {
			call.stop()
		} else {
			call.cancel()
		}
	}
	return ok
}

func (s *Service) registerWorkspaceTool() error {
	return registerTool(s, "workspace.info", ToolWorkspaceResource, 0,
		func(struct{}) error { return nil },
		func(ctx context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
			if err := ctx.Err(); err != nil {
				return ToolOutput{}, err
			}
			return ToolOutput{Content: struct {
				Alias       string    `json:"alias"`
				ConnectedAt time.Time `json:"connectedAt"`
			}{Alias: target.workspace.transferTarget.Alias, ConnectedAt: target.workspace.connected}}, nil
		})
}
