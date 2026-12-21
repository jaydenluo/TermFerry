package automation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"termferry/internal/localmcp"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
)

// The installed client and STDIO bridge are separate processes. Only the
// desktop approval decision is scripted, using the real event adapter.
func TestF05CodexProcess(t *testing.T) {
	if !*testMCPClients {
		t.Skip("opt-in installed Codex CLI")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	svc, err := service.New(base)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	app := New(svc, t.Context, nil)
	defer app.SetMCPEnabled(false)
	status := func() MCPStatus {
		t.Helper()
		view, err := app.GetMCPStatus()
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	if status().Enabled {
		t.Fatal("enabled by default")
	}
	password := uuid.NewString()
	port, key, disconnect := startToolSSHFixtureWithExec(t, password, func(home string, ch ssh.Channel, command string) uint32 {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
		if err := cmd.Run(); err != nil {
			return 1
		}
		return 0
	})
	sshx.SetHostKeyVerifier(func(_ string, actual string) error {
		if actual != key {
			return fmt.Errorf("unexpected host key")
		}
		return nil
	})
	defer sshx.SetHostKeyVerifier(nil)
	server, err := svc.AddServer(service.ServerInput{Alias: "F05", Host: "127.0.0.1", Port: port, User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "password"}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := svc.OpenWorkspaceSession(server.ID, password)
	if err != nil {
		t.Fatal(err)
	}
	defer disconnect()
	defer svc.CloseWorkspace(ws.WorkspaceID)
	if err = app.SetMCPEnabled(true); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	const command = "printf firstsecond; printf diagnostic >&2; sleep 45"
	approvals := make(chan service.ToolApproval, 8)
	svc.SetToolApprovalHandler(func(ctx context.Context, a service.ToolApproval) bool {
		var reply func(...interface{})
		return awaitToolApproval(ctx, a, func(_ string, f func(...interface{})) func() { reply = f; return func() {} }, func(event string, _ ...interface{}) {
			if event == "tool:approval" {
				approvals <- a
				reply(a.Destination == "mcp" && a.Target.ServerID == server.ID && a.Target.Account == "fixture" && a.Protected && (a.Command == command || a.Command == "cancel "+id))
			}
		})
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	connect := func() (string, func(string, any) json.RawMessage, func()) {
		t.Helper()
		dir := t.TempDir()
		config := localmcp.ClientConfig{Command: exe, Args: []string{"-test.run=^TestMCPClientProbeBridge$", "--", "--mcp-stdio", base}}
		path := filepath.Join(dir, "config.toml")
		preview, err := localmcp.PreviewConfig("codex", path, config, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = localmcp.ApplyConfig("codex", path, config, false, preview.Revision); err != nil {
			t.Fatal(err)
		}
		call, stop := startCodexMCPProbe(t, func(args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "CODEX_HOME=" + dir, "PATH=" + os.Getenv("PATH"), "DISABLE_TELEMETRY=1"}
			return cmd
		}, dir)
		sessions := status().Sessions
		if len(sessions) != 1 || len(sessions[0].Resources) != 0 {
			t.Fatal(sessions)
		}
		return sessions[0].ID, call, stop
	}
	sid, call, stop := connect()
	defer stop()
	grant := func(job string) string {
		t.Helper()
		if err := app.GrantMCPProcess(sid, ws.WorkspaceID, job, job == ""); err != nil {
			t.Fatal(err)
		}
		resources := status().Sessions[0].Resources
		if len(resources) != 1 || !strings.Contains(string(call("termferry_resources", map[string]any{})), "shell.process") {
			t.Fatal(resources)
		}
		return resources[0].Handle
	}
	handle := grant("")
	process := func(args map[string]any, denied bool) sshx.AgentProcessResult {
		t.Helper()
		raw := call("termferry_call", map[string]any{"name": "shell.process", "resource": handle, "arguments": args})
		var response struct {
			IsError bool
			Content []struct{ Text string }
		}
		if json.Unmarshal(raw, &response) != nil || response.IsError != denied || len(response.Content) != 1 {
			t.Fatal(string(raw))
		}
		var result struct{ Content sshx.AgentProcessResult }
		if denied {
			if !strings.Contains(response.Content[0].Text, "tool access denied") {
				t.Fatal(string(raw))
			}
		} else if json.Unmarshal([]byte(response.Content[0].Text), &result) != nil || result.Content.Status == "" {
			t.Fatal(string(raw))
		}
		return result.Content
	}
	wait := func(want string, offset int) sshx.AgentProcessResult {
		t.Helper()
		for range 40 {
			r := process(map[string]any{"operation": "status", "id": id, "stdoutOffset": offset, "outputLimit": 6}, false)
			if r.Status == want && r.Stdout != "" {
				return r
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("job never reached ", want)
		return sshx.AgentProcessResult{}
	}
	job := map[string]any{"operation": "job", "id": id, "command": command}
	if process(job, false).Status != "starting" {
		t.Fatal("start")
	}
	process(job, true)
	first := wait("running", 0)
	if first.Stdout != "firsts" || !first.Truncated || first.Stderr != "diagno" {
		t.Fatal(first)
	}
	stop()
	for range 60 {
		if len(status().Sessions) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(status().Sessions) != 0 {
		t.Fatal("disconnect failed")
	}
	old := sid
	sid, call, stop = connect()
	defer stop()
	if sid == old {
		t.Fatal("session reused")
	}
	query := map[string]any{"id": id, "operation": "status"}
	process(query, true)
	handle = grant(id)
	if next := wait("running", int(first.StdoutOffset)); next.Stdout != "econd" {
		t.Fatal(next)
	}
	cancelJob := map[string]any{"operation": "cancel", "id": id, "requestId": uuid.NewString()}
	if r := process(cancelJob, false); r.Status != "cancel_requested" {
		t.Fatal(r)
	}
	wait("canceled", 0)
	process(cancelJob, true)
	if err := app.RevokeMCPResource(sid, handle); err != nil {
		t.Fatal(err)
	}
	process(query, true)
	if len(approvals) != 3 {
		t.Fatal("approval count", len(approvals))
	}
	for _, tool := range []string{"shell.process.job", "shell.process.elevate", "shell.process.cancel"} {
		a := <-approvals
		if a.Tool != tool {
			t.Fatal(a)
		}
		var started, approved, finished bool
		for _, row := range status().Audit {
			if strings.Contains(row.Detail, "firstsecond") {
				t.Fatal("raw command logged")
			}
			var entry struct{ TaskID, CallID, Tool, Caller string }
			if json.Unmarshal([]byte(row.Detail), &entry) != nil || entry.CallID != a.Version {
				continue
			}
			if entry.TaskID != id || entry.Caller != a.Caller {
				t.Fatal(row.Detail)
			}
			switch row.Action {
			case model.ActionToolCall:
				started = row.Result == model.ResultAllowed
			case model.ActionToolApproval:
				approved = approved || entry.Tool == tool && row.Result == model.ResultAllowed
			case model.ActionToolResult:
				finished = row.Result == model.ResultSuccess
			}
		}
		if !started || !approved || !finished {
			t.Fatal("incomplete audit", tool)
		}
	}
	t.Log("Codex STDIO: isolated SSH job, separate command/elevation previews, reconnect with exact job regrant, paged logs, confirmed cancellation, replay and revocation denied, correlated audit")
}
