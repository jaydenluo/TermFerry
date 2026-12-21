package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"termferry/internal/sshx"
)

func f05Grant(t *testing.T, s *Service, m *ToolSession, job string, elevate bool) string {
	t.Helper()
	h, err := s.GrantMCPProcess(m, "ws", job, elevate)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestF05PermissionsReplayAndRevocation(t *testing.T) {
	home := t.TempDir()
	s, agent, _ := processService(t, t.TempDir(), home, "same-name")
	m, _ := s.OpenMCPToolSession("same-name")
	if _, err := s.GrantMCPProcess(agent, "ws", "", true); !errors.Is(err, ErrToolDenied) {
		t.Fatal(err)
	}
	if strings.Contains(mcpTestResources(t, m), mcpProcessTool) {
		t.Fatal("implicit grant")
	}
	h := f05Grant(t, s, m, "", false)
	if _, err := s.GrantMCPProcess(m, "ws", "", true); !errors.Is(err, ErrToolDenied) {
		t.Fatal("implicit upgrade")
	}
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		if a.Tool != "shell.process.exec" || a.Command != "pwd" || a.Target.Handle != h || !a.Protected {
			t.Error(a)
			return false
		}
		return true
	})
	exec := sshx.AgentProcessRequest{Operation: "exec", ID: uuid.NewString(), Command: "pwd"}
	mcpTestInvoke(t, m, mcpProcessTool, h, "", exec, "ok")
	mcpTestInvoke(t, m, mcpProcessTool, h, "", exec, "failed")
	for _, op := range []string{"exec", "job"} {
		for _, command := range []string{"sudo -n true", "pwd; touch invalid", "/bin/sh -c pwd"} {
			mcpTestInvoke(t, m, mcpProcessTool, h, "", sshx.AgentProcessRequest{Operation: op, ID: uuid.NewString(), Command: command}, "denied")
		}
	}
	mcpTestInvoke(t, m, mcpProcessTool, h, "", sshx.AgentProcessRequest{Operation: "shell", ID: uuid.NewString()}, "denied")
	if !m.AuditMCPRevocation(h) {
		t.Fatal("revoke")
	}
	h = f05Grant(t, s, m, "", true)
	job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "touch invalid"}
	var previews []ToolApproval
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		previews = append(previews, a)
		return a.Tool != "shell.process.elevate"
	})
	mcpTestInvoke(t, m, mcpProcessTool, h, "", job, "failed")
	mcpTestInvoke(t, m, mcpProcessTool, h, "", job, "failed")
	if len(previews) != 2 || previews[0].Tool != "shell.process.job" || previews[1].Tool != "shell.process.elevate" ||
		previews[0].Version != previews[1].Version || previews[1].Command != job.Command {
		t.Fatal(previews)
	}
	if _, err := s.readAgentProcess(job.ID); !os.IsNotExist(err) {
		t.Fatal("unapproved job reserved")
	}
	entered := make(chan struct{})
	s.SetToolApprovalHandler(func(ctx context.Context, a ToolApproval) bool {
		if a.Tool == "shell.process.elevate" {
			close(entered)
			<-ctx.Done()
		}
		return true
	})
	job.ID = uuid.NewString()
	raw, _ := json.Marshal(job)
	req := ToolRequest{Name: mcpProcessTool, Resource: h, Arguments: raw}
	call, err := m.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("missing preview")
	}
	mcpTestInvoke(t, m, mcpProcessTool, h, "", job, "failed")
	if !m.AuditMCPRevocation(h) {
		t.Fatal("revoke during approval")
	}
	if result := <-call.Done; result.Status != ToolCanceled || result.Content != nil {
		t.Fatal(result)
	}
	if _, err := os.Stat(filepath.Join(home, "invalid")); !os.IsNotExist(err) {
		t.Fatal("unapproved execution")
	}
	h = f05Grant(t, s, m, "", false)
	s.wsMu.Lock()
	s.tools.sessions[m.key()].grants[h].expiresAt = time.Now().Add(-time.Second)
	s.wsMu.Unlock()
	exec.ID = uuid.NewString()
	mcpTestInvoke(t, m, mcpProcessTool, h, "", exec, "denied")
	if strings.Contains(mcpTestResources(t, m), mcpProcessTool) {
		t.Fatal("expired")
	}
}

func TestF05ReconnectRequiresExactTargetAndJob(t *testing.T) {
	data, home := t.TempDir(), t.TempDir()
	s, agent, agentHandle := processService(t, data, home, "same")
	m, _ := s.OpenMCPToolSession("same")
	other, _ := s.OpenMCPToolSession("same")
	h := f05Grant(t, s, m, "", false)
	h2 := f05Grant(t, s, other, "", false)
	job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "pwd"}
	mcpTestInvoke(t, m, mcpProcessTool, h, "", job, "ok")
	query := sshx.AgentProcessRequest{Operation: "status", ID: job.ID}
	mcpTestInvoke(t, other, mcpProcessTool, h, "", query, "denied")
	mcpTestInvoke(t, other, mcpProcessTool, h2, "", query, "failed")
	if _, err := s.GrantMCPProcess(other, "ws", job.ID, false); err == nil {
		t.Fatal("second owner")
	}
	if _, err := agent.AgentProcess(t.Context(), agentHandle, query); !errors.Is(err, ErrToolDenied) {
		t.Fatal("cross-entry access", err)
	}
	s.CloseToolSession(m)
	if err := s.CloseWorkspace("ws"); err != nil {
		t.Fatal(err)
	}
	next, _, _ := processService(t, data, home, "agent")
	client, _ := next.OpenMCPToolSession("reconnected")
	workspace := next.workspaces["ws"]
	target := workspace.transferTarget
	for _, change := range []func(*WorkspaceTransferTarget){
		func(w *WorkspaceTransferTarget) { w.HostKey = "different" },
		func(w *WorkspaceTransferTarget) { w.Host = "different" },
		func(w *WorkspaceTransferTarget) { w.Port++ },
		func(w *WorkspaceTransferTarget) { w.User = "different" },
	} {
		next.wsMu.Lock()
		workspace.transferTarget = target
		change(&workspace.transferTarget)
		next.wsMu.Unlock()
		if _, err := next.GrantMCPProcess(client, "ws", job.ID, false); !errors.Is(err, ErrToolDenied) {
			t.Fatal("different SSH identity", err)
		}
	}
	next.wsMu.Lock()
	workspace.transferTarget = target
	next.wsMu.Unlock()
	if _, err := next.GrantMCPProcess(client, "ws", job.ID, true); err == nil {
		t.Fatal("elevated recovery")
	}
	h = f05Grant(t, next, client, job.ID, false)
	mcpTestInvoke(t, client, mcpProcessTool, h, "", job, "denied")
	mcpTestInvoke(t, client, mcpProcessTool, h, "", sshx.AgentProcessRequest{Operation: "status", ID: uuid.NewString()}, "denied")
	for range 40 {
		if strings.Contains(mcpTestInvoke(t, client, mcpProcessTool, h, "", query, "ok"), filepath.Base(home)) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("missing logs after SSH reconnect")
}

func TestF05PersistentShell(t *testing.T) {
	s, _, _ := processService(t, t.TempDir(), t.TempDir(), "agent")
	m, _ := s.OpenMCPToolSession("client")
	h := f05Grant(t, s, m, "", true)
	id := uuid.NewString()
	call := func(r sshx.AgentProcessRequest, want string) string {
		t.Helper()
		r.ID = id
		return mcpTestInvoke(t, m, mcpProcessTool, h, "", r, want)
	}
	wait := func(commandID, want string) {
		t.Helper()
		for range 40 {
			result := call(sshx.AgentProcessRequest{Operation: "status", CommandID: commandID}, "ok")
			if strings.Contains(result, want) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("missing", want)
	}
	call(sshx.AgentProcessRequest{Operation: "shell"}, "ok")
	wait("", "running")
	cmd := sshx.AgentProcessRequest{Operation: "submit", CommandID: uuid.NewString(), Command: "printf shell-output"}
	call(cmd, "ok")
	call(cmd, "failed")
	wait(cmd.CommandID, "shell-output")
	mcpTestInvoke(t, m, mcpProcessTool, h, "", map[string]string{"operation": "cancel", "id": id, "requestId": uuid.NewString()}, "ok")
	wait("", "canceled")
	cmd.CommandID = uuid.NewString()
	call(cmd, "failed")
}

func TestF05RootAlwaysRequiresElevation(t *testing.T) {
	s, _, _ := processService(t, t.TempDir(), t.TempDir(), "agent")
	s.wsMu.Lock()
	s.workspaces["ws"].transferTarget.User = "root"
	s.wsMu.Unlock()
	m, _ := s.OpenMCPToolSession("client")
	if _, err := s.GrantMCPProcess(m, "ws", "", false); !errors.Is(err, ErrToolDenied) {
		t.Fatal("restricted root grant", err)
	}
	h := f05Grant(t, s, m, "", true)
	var decisions []string
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		decisions = append(decisions, a.Tool)
		return a.Tool != "shell.process.elevate"
	})
	mcpTestInvoke(t, m, mcpProcessTool, h, "", sshx.AgentProcessRequest{Operation: "exec", ID: uuid.NewString(), Command: "pwd"}, "failed")
	if strings.Join(decisions, ",") != "shell.process.exec,shell.process.elevate" {
		t.Fatal(decisions)
	}
}
