package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"termferry/internal/sshx"
)

func (s *Service) RunAgentTask(ctx context.Context, task *AgentTask, in AgentInput, session *ToolSession, handles []string, update func(AgentUpdate)) (AgentRunResult, error) {
	if original := task.Input(); original.Workflow != in.Workflow || in.Workflow != "" && (original.Selected != in.Selected || original.Mode != in.Mode || original.Goal != in.Goal) {
		return AgentRunResult{}, errAgentInput
	}
	if err := task.reconcile(ctx, session, handles); err != nil {
		return AgentRunResult{}, err
	}
	if err := task.canContinue(ctx); err != nil {
		return AgentRunResult{}, nil
	}
	return s.runAgent(context.WithValue(ctx, agentTaskContextKey{}, task), in, session, handles,
		limitsForAgent(in), update)
}

func (t *AgentTask) reconcile(ctx context.Context, session *ToolSession, handles []string) error {
	var unresolved error
	for i := 0; ; i++ {
		t.mu.Lock()
		if i == len(t.state.Steps) || t.state.Status == "paused" {
			t.mu.Unlock()
			return unresolved
		}
		entry, stopping := t.state.Steps[i], t.state.CancelRequested
		t.mu.Unlock()
		if !entry.Dispatched && !entry.Remote {
			continue
		}
		if session == nil || entry.Resource < 0 || entry.Resource >= len(handles) || entry.Peer >= len(handles) {
			return ErrToolDenied
		}
		reconcileCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		status, evidence, err := session.reconcileAgentStep(reconcileCtx, entry, handles, stopping)
		cancel()
		t.mu.Lock()
		message := entry.Name
		if err != nil {
			message += ": " + SanitizeText(err.Error())
		}
		saveErr := (agentStepContext{t, i}).change(status, message, func(step *AgentTaskStep) {
			if err == nil {
				step.Dispatched, step.Remote = false, false
				if evidence != nil {
					evidence.ID = fmt.Sprintf("E%d", i+1)
					step.Evidence = evidence
				}
			}
		})
		t.mu.Unlock()
		if saveErr != nil {
			return errors.Join(err, saveErr)
		}
		unresolved = errors.Join(unresolved, err)
	}
}

type agentProcessReconcileKey struct{}
type agentProcessReconciliation struct {
	id     string
	cancel bool
}

func (s *Service) LockAgentTask(id string) (func() error, error) {
	if uuid.Validate(id) != nil {
		return nil, errAgentInput
	}
	dir := filepath.Join(s.dataDir, "agent-task-locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// Both platforms release this nonblocking advisory lock on process exit.
	if err := lockBackupManifest(file); err != nil {
		_ = file.Close()
		return nil, errors.New("任务正在另一个进程中执行")
	}
	return file.Close, nil
}

func (session *ToolSession) reconcileAgentStep(ctx context.Context, entry AgentTaskStep, handles []string, stopping bool) (string, *AgentEvidence, error) {
	action := entry.Action
	action.Resource, action.Peer = handles[entry.Resource], ""
	if entry.Peer >= 0 {
		action.Peer = handles[entry.Peer]
	}
	s := session.service
	s.wsMu.Lock()
	state := s.tools.sessions[session.key()]
	if state == nil {
		s.wsMu.Unlock()
		return "unknown", nil, ErrToolDenied
	}
	grant, peer := state.grants[action.Resource], state.grants[action.Peer]
	tool := s.tools.registry[entry.Name]
	if !s.liveToolGrant(grant, time.Now()) || !s.validToolPeer(tool, grant, action.Resource, action.Peer, peer) || (entry.Name != "shell.process" && !grant.allows(tool)) {
		s.wsMu.Unlock()
		return "unknown", nil, ErrToolDenied
	}
	target := ToolTarget{ToolResource: grant.resource(action.Resource), workspace: grant.workspace, grant: grant,
		changeVersion: entry.Version, changeBackup: entry.Backup}
	if peer != nil {
		target.peer = &ToolTarget{ToolResource: peer.resource(action.Peer), workspace: peer.workspace, grant: peer}
	}
	s.wsMu.Unlock()

	observed := ToolResult{Status: ToolSucceeded, Source: target.ToolResource, StartedAt: time.Now().UTC()}
	if entry.Name == "shell.process" {
		var request sshx.AgentProcessRequest
		if json.Unmarshal(action.Arguments, &request) != nil || request.ID == "" {
			return "unknown", nil, ErrToolRecoveryRequired
		}
		ctx = context.WithValue(ctx, agentProcessReconcileKey{}, agentProcessReconciliation{id: request.ID, cancel: stopping})
		probe := sshx.AgentProcessRequest{Operation: "status", ID: request.ID, CommandID: request.CommandID, OutputLimit: 512}
		if stopping {
			probe.CommandID = ""
		}
		result, err := session.AgentProcess(ctx, action.Resource, probe)
		if stopping && (result.Status != "exited" && result.Status != "canceled") {
			result, err = session.AgentProcess(ctx, action.Resource, sshx.AgentProcessRequest{Operation: "cancel", ID: request.ID, OutputLimit: 512})
			if err == nil && result.Status == "cancel_requested" {
				result, err = session.AgentProcess(ctx, action.Resource, probe)
			}
		}
		if err != nil || (result.Status != "exited" && result.Status != "canceled") {
			status := "unknown"
			if result.Status == "running" || result.Status == "starting" || result.Status == "cancel_requested" {
				status = "remote_running"
			}
			return status, nil, errors.Join(ErrToolRecoveryRequired, err)
		}
		observed.Content = result
	} else if tool.change != nil {
		policy := tool.change
		switch {
		case policy.reconcile != nil:
			content, err := policy.reconcile(ctx, target, action.Arguments)
			if errors.Is(err, errAgentMutationAbsent) {
				return "failed", nil, nil
			}
			if err != nil {
				return "unknown", nil, errors.Join(ErrToolRecoveryRequired, err)
			}
			observed.Content = content
		case policy.verify != nil && entry.Backup != "":
			if err := policy.verify(ctx, target, action.Arguments); err != nil {
				return "unknown", nil, errors.Join(ErrToolRecoveryRequired, err)
			}
			observed.Content = map[string]string{"result": "verified"}
		default:
			_, err := policy.inspect(ctx, target, action.Arguments)
			return "unknown", nil, errors.Join(ErrToolRecoveryRequired, err)
		}
	} else {
		return "unknown", nil, ErrToolRecoveryRequired
	}
	if entry.Name == "files.release" {
		observed.changeState = "verified"
	}
	id := ""
	evidence := makeAgentEvidence(id, "", action, observed, target.ToolResource)
	if process, ok := observed.Content.(sshx.AgentProcessResult); ok && process.Status == "canceled" {
		evidence.Status = ToolCanceled
		return "canceled", &evidence, nil
	}
	return "succeeded", &evidence, nil
}
