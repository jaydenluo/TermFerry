package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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

func (a *App) authPrompt(flow string, timeout time.Duration) service.AuthPrompt {
	if flow == "" || a.ctx == nil {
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
		ctx, cancel := context.WithTimeout(a.ctx, timeout)
		defer cancel()
		wailsruntime.EventsEmit(a.ctx, "ssh:challenge:"+flow, connectionChallenge{id, host, instruction, questions, echo})
		select {
		case <-ctx.Done():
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
func (a *App) AnswerConnectionChallenge(id string, answers []string) {
	if reply, exists := a.authReplies.LoadAndDelete(id); exists {
		reply.(chan []string) <- answers
	}
}

// TestServerConnection 校验当前表单草稿能否通过 SSH 认证。
func (a *App) TestServerConnection(in service.ServerInput, flow string) error {
	timeout := 60 * time.Second
	if in.Connection != nil && in.Connection.TimeoutMS > 0 && in.Connection.TimeoutMS <= 2147483647 {
		timeout = time.Duration(in.Connection.TimeoutMS) * time.Millisecond
	}
	return a.svc.TestServerConnection(in, a.authPrompt(flow, timeout))
}

// OpenWorkspaceAuthenticated 创建一个支持 SSH 认证提示的独立工作台。
func (a *App) OpenWorkspaceAuthenticated(serverID, password, flow string) (*service.WorkspaceInfo, error) {
	return a.OpenWorkspaceForUser(serverID, password, "", "", flow)
}

func (a *App) OpenWorkspaceForUser(serverID, password, username, keyID, flow string) (*service.WorkspaceInfo, error) {
	srv, err := a.svc.GetServer(serverID)
	if err != nil {
		return nil, err
	}
	timeout := 60 * time.Second
	if srv.Connection.TimeoutMS > 0 {
		timeout = time.Duration(srv.Connection.TimeoutMS) * time.Millisecond
	}
	info, err := a.svc.OpenWorkspaceForUser(serverID, password, username, keyID, a.authPrompt(flow, timeout))
	if err == nil && flow != "" && a.ctx != nil {
		go func() {
			reason, disconnected := a.svc.WaitForWorkspaceDisconnect(info.WorkspaceID)
			if !disconnected {
				return
			}
			message := ""
			if reason != nil && !errors.Is(reason, io.EOF) {
				message = reason.Error()
			}
			wailsruntime.EventsEmit(a.ctx, "ssh:disconnected:"+flow, message)
		}()
	}
	return info, err
}

func (a *App) ListServerUsers(serverID string) ([]service.ServerUser, error) {
	return a.svc.ListServerUsers(serverID)
}

func (a *App) ApplyServerUser(input service.ServerUserInput, flow string) ([]string, error) {
	return a.svc.ApplyServerUser(input, a.authPrompt(flow, 60*time.Second))
}

func (a *App) SetServerPasswordLogin(serverID string, enabled bool, flow string) (*service.ProvisionResult, error) {
	return a.svc.SetServerPasswordLogin(serverID, enabled, a.authPrompt(flow, 60*time.Second))
}

func (a *App) ClearDefaultServerUser(serverID string) error {
	return a.svc.ClearDefaultServerUser(serverID)
}
