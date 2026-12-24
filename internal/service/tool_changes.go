package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"termferry/internal/model"
)

var ErrToolRecoveryRequired = errors.New("manual recovery required")

// ToolChangePreview is produced by the trusted tool handler from the current
// target state. Version must cover every affected object, including peers.
type ToolChangePreview struct {
	Version      string `json:"version"`
	Command      string `json:"command"`
	Difference   string `json:"difference"`
	Impact       string `json:"impact"`
	Verification string `json:"verification"`
	Recovery     string `json:"recovery"`
	Risk         string `json:"risk"` // low, medium, high
	Prohibited   bool   `json:"-"`
}

type ToolApproval struct {
	TaskID      string        `json:"taskId,omitempty"`
	Caller      string        `json:"caller"`
	Destination string        `json:"destination"`
	Tool        string        `json:"tool"`
	Target      ToolResource  `json:"target"`
	Host        string        `json:"host"`
	Peer        *ToolResource `json:"peer,omitempty"`
	PeerHost    string        `json:"peerHost,omitempty"`
	ExpiresAt   time.Time     `json:"expiresAt"`
	Protected   bool          `json:"protected"`
	ToolChangePreview
}

// Only trusted local Go entry points configure this callback, never a
// ToolSession or its invocation protocol. Each invocation is a single decision.
func (s *Service) SetToolApprovalHandler(handler func(context.Context, ToolApproval) bool) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	s.tools.approve = handler
}

// ToolActionAuthorization permits an exact tool, peer and validated argument
// payload in a time-limited autonomous grant issued by trusted controls.
type ToolActionAuthorization struct {
	Name      string
	Peer      string
	Arguments json.RawMessage
}

func authorizedAction(actions []ToolActionAuthorization, request ToolRequest) bool {
	for _, action := range actions {
		if action.Name == request.Name && action.Peer == request.Peer && bytes.Equal(action.Arguments, request.Arguments) {
			return true
		}
	}
	return false
}

func cloneActions(actions []ToolActionAuthorization) []ToolActionAuthorization {
	result := make([]ToolActionAuthorization, 0, len(actions))
	for _, action := range actions {
		action.Arguments = bytes.Clone(action.Arguments)
		result = append(result, action)
	}
	return result
}

// The handler owns resource-specific consistency: inspect is read-only,
// backup must produce a verified recovery artifact, apply must conditionally
// mutate the approved version, and restore must refuse unrelated changes.
// Every hook receives the same service-resolved target and immutable arguments.
type toolChangePolicy struct {
	manual         bool
	reconcile      func(context.Context, ToolTarget, json.RawMessage) (any, error)
	inspect        func(context.Context, ToolTarget, json.RawMessage) (ToolChangePreview, error)
	backup         func(context.Context, ToolTarget, json.RawMessage, string) (string, error)
	verifyBackup   func(context.Context, ToolTarget, json.RawMessage, string, string) error
	verify         func(context.Context, ToolTarget, json.RawMessage) error
	restore        func(context.Context, ToolTarget, json.RawMessage, string) error
	verifyRestored func(context.Context, ToolTarget, json.RawMessage, string) error
}

func (s *Service) configureToolChange(name string, policy toolChangePolicy) error {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	tool, ok := s.tools.registry[name]
	if !ok || tool.need&changePermissions == 0 || tool.change != nil ||
		policy.inspect == nil || (!policy.manual && (policy.backup == nil || policy.verifyBackup == nil || policy.verify == nil || policy.restore == nil || policy.verifyRestored == nil)) {
		return ErrToolArguments
	}
	tool.change = &policy
	s.tools.registry[name] = tool
	return nil
}

func validChangePreview(p ToolChangePreview) bool {
	return !p.Prohibited && strings.TrimSpace(p.Version) != "" && (strings.TrimSpace(p.Command) != "" || strings.TrimSpace(p.Difference) != "") &&
		strings.TrimSpace(p.Impact) != "" && strings.TrimSpace(p.Verification) != "" && strings.TrimSpace(p.Recovery) != "" &&
		(p.Risk == "low" || p.Risk == "medium" || p.Risk == "high")
}

func (target ToolTarget) approvalHost() string {
	host := target.workspace.transferTarget.Host
	if db := target.grant.database; db != nil {
		switch p := db.profile; p.Transport {
		case "unix":
			return fmt.Sprintf("%s (%s)", host, p.SocketPath)
		case "docker":
			container := strings.Join(strings.Fields(strings.Join([]string{p.ContainerID, p.ContainerName, p.ComposeProject, p.ComposeService}, " ")), " ")
			return fmt.Sprintf("%s (%s)", host, container)
		default:
			return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
		}
	}
	return host
}

func (grant *toolGrant) requiresInteractiveChange() bool {
	if !grant.nonProduction {
		return true
	}
	if db := grant.database; db != nil {
		switch db.profile.Environment {
		case "development", "local", "test":
			return false
		default:
			return true
		}
	}
	return false
}

// The executor records only reached checkpoints. An approval, a model
// response or a successful backup alone cannot confirm a write.
type changeEventKey struct{}

func (session *ToolSession) executeChange(ctx context.Context, state *toolSessionState, id string, request ToolRequest, target ToolTarget, execute toolExecution, tool registeredTool, outcome *string) (ToolOutput, error) {
	stage := func(phase string) {
		*outcome = phase
		if emit, ok := ctx.Value(changeEventKey{}).(func(string)); ok {
			emit(phase)
		}
	}
	s := session.service
	policy := tool.change
	if policy == nil {
		return ToolOutput{}, ErrToolDenied
	}

	// Serialize managed mutations, including inspection and recovery. Waiting
	// callers can cancel and cannot reuse another call's approval.
	s.wsMu.Lock()
	if s.tools.changeSlot == nil {
		s.tools.changeSlot = make(chan struct{}, 1)
	}
	slot := s.tools.changeSlot
	s.wsMu.Unlock()
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return ToolOutput{}, ctx.Err()
	}

	checkAccess := func() (bool, bool, error) {
		s.wsMu.Lock()
		defer s.wsMu.Unlock()
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		grant := state.grants[request.Resource]
		peer := state.grants[request.Peer]
		if s.tools.sessions[session.key()] != state || grant != target.grant ||
			!s.liveToolGrant(grant, time.Now()) || !grant.allows(tool) || !s.validToolPeer(tool, grant, request.Resource, request.Peer, peer) ||
			(target.peer != nil && target.peer.grant != peer) {
			return false, false, ErrToolDenied
		}
		if host, ok := s.releasePermission(state, grant, tool, nil); !ok || host != state.calls[id].releaseHost {
			return false, false, ErrToolDenied
		}
		if s.tools.recoveryBlocked[target.ServerID] || target.peer != nil && s.tools.recoveryBlocked[target.peer.ServerID] {
			return false, false, ErrToolRecoveryRequired
		}
		protected := session.caller.entry == "mcp" || grant.requiresInteractiveChange() || peer != nil && peer.requiresInteractiveChange()
		if !protected && grant.desktop && !s.desktopNonProduction(grant) {
			protected = true
		}
		action := request
		if grant.desktop && request.Name == "files.write" {
			// Match the same typed input used by the handler, independent of
			// JSON key order, escaping and formatting.
			var input managedFileInput
			if json.Unmarshal(request.Arguments, &input) != nil {
				return false, false, ErrToolArguments
			}
			action.Arguments, _ = json.Marshal(input)
		}
		autonomous := !protected && authorizedAction(grant.actions, action) && (peer == nil || authorizedAction(peer.actions, request))
		return protected, autonomous, nil
	}
	protected, autonomous, err := checkAccess()
	if err != nil {
		return ToolOutput{}, err
	}
	approvePreview := func(preview ToolChangePreview) error {
		s.wsMu.Lock()
		approve := s.tools.approve
		s.wsMu.Unlock()
		deadline, _ := ctx.Deadline()
		approval := ToolApproval{Caller: session.caller.clientID, Destination: session.caller.entry,
			Tool: request.Name, Target: target.ToolResource, Host: target.approvalHost(),
			ExpiresAt: deadline, Protected: protected, ToolChangePreview: preview}
		if target.peer != nil {
			approval.Peer = &target.peer.ToolResource
			approval.PeerHost = target.peer.approvalHost()
		}
		stage("approval")
		if !taskToolApproval(ctx, approve, approval) || ctx.Err() != nil {
			s.auditToolEvent(session.caller, request, id, target.ToolResource, model.ActionToolApproval, model.ResultDenied, ErrToolDenied)
			return ErrToolDenied
		}
		_, _, err := checkAccess()
		if err != nil {
			s.auditToolEvent(session.caller, request, id, target.ToolResource, model.ActionToolApproval, model.ResultDenied, err)
			return err
		}
		s.auditToolEvent(session.caller, request, id, target.ToolResource, model.ActionToolApproval, model.ResultAllowed, nil)
		return nil
	}
	if request.Name == "files.release" {
		stage("building")
		target.releaseBuild, err = s.prepareReleaseBuild(ctx, target, request.Arguments, approvePreview)
		if err != nil {
			return ToolOutput{}, err
		}
		if _, _, err = checkAccess(); err != nil {
			return ToolOutput{}, err
		}
	}
	stage("inspecting")
	preview, err := policy.inspect(ctx, target, request.Arguments)
	if err != nil {
		if policy.manual {
			if target.grant.database == nil {
				return ToolOutput{}, err
			}
			return target.databaseOutput(nil), err
		}
		return ToolOutput{}, ErrToolDenied
	}
	if !validChangePreview(preview) {
		return ToolOutput{}, ErrToolDenied
	}
	if policy.manual || !autonomous || preview.Risk == "high" {
		if err := approvePreview(preview); err != nil {
			return ToolOutput{}, err
		}
	} else {
		request.automatic = true
		s.auditToolEvent(session.caller, request, id, target.ToolResource, model.ActionToolApproval, model.ResultAllowed, nil)
	}

	recheck := func() error {
		p, a, err := checkAccess()
		if err != nil {
			return err
		}
		if protected != p || autonomous != a {
			return ErrToolDenied
		}
		current, err := policy.inspect(ctx, target, request.Arguments)
		if err != nil || current != preview || !validChangePreview(current) {
			return fmt.Errorf("%w: change preview or target version changed", ErrToolDenied)
		}
		p, a, err = checkAccess()
		if err != nil {
			return err
		}
		if p != protected || a != autonomous {
			return ErrToolDenied
		}
		return nil
	}
	stage("rechecking")
	if err := recheck(); err != nil {
		return ToolOutput{}, err
	}
	if policy.manual {
		target.changeVersion = preview.Version
		if err := checkpointAgentMutation(ctx, request.Arguments, preview.Version, ""); err != nil {
			return ToolOutput{}, err
		}
		if _, _, err := checkAccess(); err != nil {
			return ToolOutput{}, err
		}
		stage("applying")
		output, err := execute(ctx, target)
		if err == nil {
			stage("applied")
		}
		return output, err
	}
	if err := agentStepBoundary(ctx); err != nil {
		return ToolOutput{}, err
	}
	stage("backing_up")
	backup, err := policy.backup(ctx, target, request.Arguments, preview.Version)
	if err != nil || strings.TrimSpace(backup) == "" {
		return ToolOutput{}, errors.New("required backup unavailable")
	}
	if err := recheck(); err != nil {
		return ToolOutput{}, err
	}
	if err := policy.verifyBackup(ctx, target, request.Arguments, preview.Version, backup); err != nil {
		return ToolOutput{}, errors.New("required backup unavailable")
	}
	if err := recheck(); err != nil {
		return ToolOutput{}, err
	}
	target.changeVersion, target.changeBackup = preview.Version, backup
	target.changeBackupVerified = true
	if err := checkpointAgentMutation(ctx, request.Arguments, preview.Version, backup); err != nil {
		return ToolOutput{}, err
	}
	if p, a, err := checkAccess(); err != nil || p != protected || a != autonomous {
		return ToolOutput{}, ErrToolDenied
	}
	stage("applying")
	output, err := execute(ctx, target)
	if err == nil {
		stage("verifying")
		err = policy.verify(ctx, target, request.Arguments)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		stage("verified")
		return output, nil
	}

	// A failed or interrupted write may already have taken effect. Recovery
	// has a bounded independent deadline, even when the caller disconnected.
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	stage("restoring")
	restoreErr := policy.restore(recoveryCtx, target, request.Arguments, backup)
	verifyErr := policy.verifyRestored(recoveryCtx, target, request.Arguments, preview.Version)
	if restoreErr == nil && verifyErr == nil && recoveryCtx.Err() == nil {
		stage("restored")
		recordAgentRollback(ctx)
		return ToolOutput{}, fmt.Errorf("change failed; recovery verified: %w", err)
	}
	stage("recovery_required")
	s.wsMu.Lock()
	if s.tools.recoveryBlocked == nil {
		s.tools.recoveryBlocked = make(map[string]bool)
	}
	s.tools.recoveryBlocked[target.ServerID] = true
	if target.peer != nil {
		s.tools.recoveryBlocked[target.peer.ServerID] = true
	}
	s.wsMu.Unlock()
	return ToolOutput{}, fmt.Errorf("%w: %s; backup %s; %s", ErrToolRecoveryRequired, target.ResourceID, SanitizeText(backup), SanitizeText(preview.Recovery))
}
