package automation

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"termferry/internal/service"
)

type AgentResourceSelection struct {
	WorkspaceID   string                        `json:"workspaceId"`
	ServerID      string                        `json:"serverId"`
	Account       string                        `json:"account"`
	Kind          string                        `json:"kind"`
	ResourceID    string                        `json:"resourceId"`
	Connection    string                        `json:"connectionId"`
	Database      string                        `json:"database"`
	Schema        string                        `json:"schema"`
	Authorization *service.DesktopAuthorization `json:"authorization,omitempty"`
}

// RunAgent uses fresh grants for the explicit selections in this run.
func (a *Automation) RunAgent(runID string, input service.AgentInput, selections []AgentResourceSelection) (service.AgentRunResult, error) {
	if input.Mode != service.AgentExecute {
		return a.withAgentRun(runID, nil, func(ctx context.Context) (service.AgentRunResult, error) {
			return a.runAgent(ctx, runID, input, selections, nil)
		})
	}
	if len(selections) > 16 {
		return service.AgentRunResult{}, errors.New("无效的 Agent 资源范围")
	}
	var task *service.AgentTask
	return a.withAgentRun(runID, &task, func(ctx context.Context) (service.AgentRunResult, error) {
		return task.Finish(a.runAgent(ctx, runID, input, selections, task))
	}, func() error {
		var err error
		task, err = a.svc.CreateAgentTask(runID, input, agentServiceSelections(selections))
		return err
	})
}

func (a *Automation) runAgent(ctx context.Context, runID string, input service.AgentInput, selections []AgentResourceSelection, task *service.AgentTask) (service.AgentRunResult, error) {
	if len(selections) > 16 {
		return service.AgentRunResult{}, errors.New("无效的 Agent 资源范围")
	}

	var update func(service.AgentUpdate)
	if a.ctx().Value("events") != nil {
		update = func(event service.AgentUpdate) {
			runtime.EventsEmit(a.ctx(), "agent:update", runID, event)
		}
	}
	if input.Mode != service.AgentDiagnose && input.Mode != service.AgentExecute {
		return a.svc.RunAgentStream(ctx, input, nil, nil, update)
	}
	session, err := a.openAgentToolSession("desktop-agent")
	if err != nil {
		return service.AgentRunResult{}, err
	}
	defer a.svc.CloseToolSession(session)
	handles := make([]string, 0, len(selections))
	for _, selection := range selections {
		if err := ctx.Err(); err != nil {
			return service.AgentRunResult{}, err
		}
		var authorization *service.DesktopAuthorization
		if input.Mode == service.AgentExecute {
			authorization = selection.Authorization
		}
		handle, err := a.svc.GrantDesktopResource(session, selection.resource(), authorization)
		if err != nil {
			return service.AgentRunResult{}, err
		}
		handles = append(handles, handle)
	}
	if task == nil {
		return a.svc.RunAgentStream(ctx, input, session, handles, update)
	}
	if err := task.BindResources(session, handles); err != nil {
		return service.AgentRunResult{}, err
	}
	result, err := a.svc.RunAgentTask(ctx, task, input, session, handles, update)
	if ctx.Err() != nil && task.View(true).CancelRequested {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
		defer cancel()
		err = errors.Join(err, task.ReconcileCancellation(stopCtx, session, handles))
	}
	return result, err
}

// CancelAgentRun matches the ID so a delayed stop cannot cancel the next run.
func (a *Automation) CancelAgentRun(runID string) bool {
	a.agentMu.Lock()
	defer a.agentMu.Unlock()
	if a.agentCancel == nil || a.agentRunID != runID {
		return false
	}
	if a.agentTask != nil && a.agentTask.RequestCancel(true) != nil {
		return false
	}
	a.agentCancel()
	return true
}

func (selection AgentResourceSelection) resource() service.AgentResourceSelection {
	return service.AgentResourceSelection{WorkspaceID: selection.WorkspaceID, ServerID: selection.ServerID, Account: selection.Account,
		Kind: selection.Kind, ResourceID: selection.ResourceID, Connection: selection.Connection, Database: selection.Database, Schema: selection.Schema}
}

func agentServiceSelections(selections []AgentResourceSelection) []service.AgentResourceSelection {
	converted := make([]service.AgentResourceSelection, len(selections))
	for i, selection := range selections {
		converted[i] = selection.resource()
	}
	return converted
}

func (a *Automation) withAgentRun(id string, task **service.AgentTask, run func(context.Context) (service.AgentRunResult, error), prepare ...func() error) (service.AgentRunResult, error) {
	if a.ctx() == nil || uuid.Validate(id) != nil {
		return service.AgentRunResult{}, errors.New("无效的 Agent 运行标识")
	}
	a.agentMu.Lock()
	if a.agentCancel != nil {
		a.agentMu.Unlock()
		return service.AgentRunResult{}, errors.New("请先停止当前 Agent 运行")
	}
	if len(prepare) != 0 {
		release, err := a.svc.LockAgentTask(id)
		if err != nil {
			a.agentMu.Unlock()
			return service.AgentRunResult{}, err
		}
		defer release()
		if err := prepare[0](); err != nil {
			a.agentMu.Unlock()
			return service.AgentRunResult{}, err
		}
	}
	ctx, cancel := context.WithCancel(a.ctx())
	a.agentRunID, a.agentCancel = id, cancel
	if task != nil {
		a.agentTask = *task
	}
	a.agentMu.Unlock()
	defer func() {
		cancel()
		a.agentMu.Lock()
		a.agentRunID, a.agentCancel, a.agentTask = "", nil, nil
		a.agentMu.Unlock()
	}()
	return run(ctx)
}

func (a *Automation) ListAgentTasks() ([]service.AgentTaskView, error) {
	a.agentMu.Lock()
	defer a.agentMu.Unlock()
	views, err := a.svc.ListAgentTasks()
	if a.agentTask != nil {
		active := a.agentTask.View(true)
		if i := slices.IndexFunc(views, func(view service.AgentTaskView) bool { return view.ID == active.ID }); i >= 0 {
			views[i] = active
		} else {
			views = append([]service.AgentTaskView{active}, views...)
		}
	}
	return views, err
}

func (a *Automation) ControlAgentTask(id, command, plan string) error {
	a.agentMu.Lock()
	defer a.agentMu.Unlock()
	if a.agentRunID == id && a.agentTask != nil {
		switch command {
		case "pause":
			return a.agentTask.Pause()
		case "cancel":
			if err := a.agentTask.RequestCancel(true); err != nil {
				return err
			}
			a.agentCancel()
			return nil
		default:
			return errors.New("请等待在途步骤结束")
		}
	}
	if uuid.Validate(id) != nil {
		return errors.New("无效的 Agent 任务标识")
	}
	release, err := a.svc.LockAgentTask(id)
	if err != nil {
		return err
	}
	defer release()
	task, err := a.svc.LoadAgentTask(id)
	if err != nil {
		return err
	}
	switch command {
	case "edit":
		return task.EditPlan(plan)
	case "cancel":
		return task.RequestCancel(false)
	default:
		return errors.New("无效的任务操作")
	}
}

func (a *Automation) ResumeAgentTask(id string, selections []AgentResourceSelection) (service.AgentRunResult, error) {
	var task *service.AgentTask
	var input service.AgentInput
	return a.withAgentRun(id, &task, func(ctx context.Context) (service.AgentRunResult, error) {
		return task.Finish(a.runAgent(ctx, id, input, selections, task))
	}, func() error {
		var err error
		task, err = a.svc.LoadAgentTask(id)
		if err != nil {
			return err
		}
		input, err = task.RebindSelections(agentServiceSelections(selections))
		if err != nil {
			return err
		}
		return task.Resume()
	})
}
