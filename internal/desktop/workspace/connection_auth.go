package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/service"
)

type connectionChallenge struct {
	ID          string   `json:"id"`
	Host        string   `json:"host"`
	Instruction string   `json:"instruction"`
	Questions   []string `json:"questions"`
	Echo        []bool   `json:"echo"`
}

func (a *Workspace) authPrompt(flow string, timeout time.Duration) service.AuthPrompt {
	return a.authPromptContext(a.ctx(), flow, timeout)
}

func (a *Workspace) authPromptContext(parent context.Context, flow string, timeout time.Duration) service.AuthPrompt {
	if flow == "" || a.ctx() == nil {
		return nil
	}
	return func(host, instruction string, questions []string, echo []bool) ([]string, error) {
		if len(questions) == 0 {
			return nil, nil
		}
		id := uuid.NewString()
		reply := make(chan []string, 1)
		a.authReplies.Store(id, reply)
		defer a.authReplies.Delete(id)
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wailsruntime.EventsEmit(a.ctx(), "ssh:challenge:"+flow, connectionChallenge{id, host, instruction, questions, echo})
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("等待认证输入超时")
		case answers := <-reply:
			if len(answers) != len(questions) {
				return nil, fmt.Errorf("已取消认证")
			}
			return answers, nil
		}
	}
}

// AnswerConnectionChallenge 处理单次 SSH 登录提示，空数组取消认证。
func (a *Workspace) AnswerConnectionChallenge(id string, answers []string) {
	if reply, exists := a.authReplies.LoadAndDelete(id); exists {
		reply.(chan []string) <- answers
	}
}

// TestServerConnection 校验当前表单草稿能否通过 SSH 认证。
func (a *Workspace) TestServerConnection(in service.ServerInput, flow string) (service.ConnectionTestResult, error) {
	timeout := 60 * time.Second
	if in.Connection != nil && in.Connection.TimeoutMS > 0 && in.Connection.TimeoutMS <= 2147483647 {
		timeout = time.Duration(in.Connection.TimeoutMS) * time.Millisecond
	}
	if flow == "" {
		return a.svc.TestServerConnectionContext(context.Background(), in, nil)
	}
	if len(flow) > 100 {
		return service.ConnectionTestResult{}, fmt.Errorf("invalid connection test ID")
	}
	ctx, cancel := context.WithCancel(a.ctx())
	defer cancel()
	test := &connectionTest{cancel: cancel}
	if existing, loaded := a.connectionTests.LoadOrStore(flow, test); loaded {
		if existing.(*connectionTest).cancel == nil {
			a.connectionTests.CompareAndDelete(flow, existing)
		}
		return service.ConnectionTestResult{}, context.Canceled
	}
	defer a.connectionTests.CompareAndDelete(flow, test)
	return a.svc.TestServerConnectionContext(ctx, in, a.authPromptContext(ctx, flow, timeout))
}

type connectionTest struct{ cancel context.CancelFunc }

// CancelServerConnectionTest also handles cancellation arriving before the test call.
func (a *Workspace) CancelServerConnectionTest(flow string) {
	if flow == "" || len(flow) > 100 {
		return
	}
	canceled := &connectionTest{}
	if existing, loaded := a.connectionTests.LoadOrStore(flow, canceled); loaded {
		if cancel := existing.(*connectionTest).cancel; cancel != nil {
			cancel()
		}
		return
	}
	time.AfterFunc(30*time.Second, func() { a.connectionTests.CompareAndDelete(flow, canceled) })
}

// OpenWorkspaceAuthenticated 创建一个支持 SSH 认证提示的独立工作台。
func (a *Workspace) OpenWorkspaceAuthenticated(serverID, password, flow string) (*service.WorkspaceInfo, error) {
	return a.OpenWorkspaceForUser(serverID, password, "", "", flow)
}

func (a *Workspace) OpenWorkspaceForUser(serverID, password, username, keyID, flow string) (*service.WorkspaceInfo, error) {
	return a.openSSHSession(serverID, password, username, keyID, flow, false)
}

func (a *Workspace) OpenDatabaseTunnel(serverID, password, flow string) (*service.WorkspaceInfo, error) {
	return a.openSSHSession(serverID, password, "", "", flow, true)
}

func (a *Workspace) openSSHSession(serverID, password, username, keyID, flow string, databaseOnly bool) (*service.WorkspaceInfo, error) {
	srv, err := a.svc.GetServer(serverID)
	if err != nil {
		return nil, err
	}
	timeout := 60 * time.Second
	if srv.Connection.TimeoutMS > 0 {
		timeout = time.Duration(srv.Connection.TimeoutMS) * time.Millisecond
	}
	var info *service.WorkspaceInfo
	if databaseOnly {
		info, err = a.svc.OpenDatabaseTunnel(serverID, password, a.authPrompt(flow, timeout))
	} else if strings.HasPrefix(flow, "list-") && a.ctx() != nil {
		ctx, cancel := context.WithCancel(a.ctx())
		defer cancel()
		attempt := &connectionTest{cancel: cancel}
		if existing, loaded := a.connectionTests.LoadOrStore(flow, attempt); loaded {
			if existing.(*connectionTest).cancel == nil {
				a.connectionTests.CompareAndDelete(flow, existing)
			}
			return nil, context.Canceled
		}
		defer a.connectionTests.CompareAndDelete(flow, attempt)
		stage := "config"
		info, err = a.svc.OpenWorkspaceContext(ctx, serverID, password, username, keyID, a.authPromptContext(ctx, flow, timeout), func(next string) {
			stage = next
			wailsruntime.EventsEmit(a.ctx(), "ssh:progress:"+flow, next)
		})
		// Return the stage with errors too, even when the event arrives after the RPC.
		if err != nil {
			return nil, fmt.Errorf("[step=%s] %w", stage, err)
		}
	} else {
		info, err = a.svc.OpenWorkspaceForUser(serverID, password, username, keyID, a.authPrompt(flow, timeout))
	}
	if err == nil && flow != "" && a.ctx() != nil {
		go func() {
			reason, disconnected := a.svc.WaitForWorkspaceDisconnect(info.WorkspaceID)
			if !disconnected {
				return
			}
			message := ""
			if reason != nil && !errors.Is(reason, io.EOF) {
				message = reason.Error()
			}
			wailsruntime.EventsEmit(a.ctx(), "ssh:disconnected:"+flow, message)
		}()
	}
	return info, err
}

func (a *Workspace) ListServerUsers(serverID string) ([]service.ServerUser, error) {
	return a.svc.ListServerUsers(serverID)
}

func (a *Workspace) ApplyServerUser(input service.ServerUserInput, flow string) ([]string, error) {
	return a.svc.ApplyServerUser(input, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) SetServerPasswordLogin(serverID string, enabled bool, flow string) (*service.ProvisionResult, error) {
	return a.svc.SetServerPasswordLogin(serverID, enabled, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) ClearDefaultServerUser(serverID string) error {
	return a.svc.ClearDefaultServerUser(serverID)
}
