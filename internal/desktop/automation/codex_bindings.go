package automation

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"termferry/internal/service"
)

type hostRun struct {
	cancel context.CancelFunc
	steer  chan string
	target string
}

func (a *Automation) CheckCodexCLI(workspaceID string) (string, error) {
	return a.svc.CodexVersion(a.ctx(), workspaceID)
}

func (a *Automation) RunCodexProject(id string, in service.CodexProject) (service.CodexResult, error) {
	var empty service.CodexResult
	if uuid.Validate(id) != nil || a.ctx() == nil {
		return empty, errors.New("无效的 Codex 任务")
	}
	// One project writer per host. Separate hosts may progress concurrently.
	target := "local"
	if in.WorkspaceID != "" {
		remote, err := a.svc.WorkspaceTransferTarget(in.WorkspaceID)
		if err != nil {
			return empty, err
		}
		target = "ssh:" + remote.HostKey
	}
	steer := make(chan string, 4)
	ctx, release, err := a.reserveHostRun(id, target, steer)
	if err != nil {
		return empty, err
	}
	defer release()
	return a.svc.RunCodexProject(ctx, id, in, service.CodexControl{Steer: steer, Approve: a.requestToolApproval, Emit: func(event service.CodexEvent) {
		if ctx.Err() == nil && a.ctx().Value("events") != nil {
			runtime.EventsEmit(a.ctx(), "codex:project", id, event)
		}
	}})
}

func (a *Automation) SteerCodexProject(id, text string) bool {
	if len(text) > 16384 || strings.TrimSpace(text) == "" || service.SanitizeText(text) != text {
		return false
	}
	a.agentMu.Lock()
	defer a.agentMu.Unlock()
	run, ok := a.hostRuns[id]
	if !ok || run.steer == nil {
		return false
	}
	select {
	case run.steer <- text:
		return true
	default:
		return false
	}
}
