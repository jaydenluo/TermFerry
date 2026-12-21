package service

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"termferry/internal/sshx"
)

// Real loopback SSH exec channels run POSIX processes in a disposable home.
func processService(t *testing.T, data, home, client string) (*Service, *ToolSession, string) {
	t.Helper()
	s, spec := toolTestService(t)
	openOpsFixture(t, s, filepath.Join(t.TempDir(), "ops.db"), spec.ServerID)
	s.dataDir = data
	ws := s.workspaces[spec.WorkspaceID]
	ws.conn = startProcessSSH(t, home)
	ws.transferTarget.Host = "isolated-fixture"
	ws.transferTarget.Port = 22
	ws.transferTarget.HostKey = "isolated-fixture-key"
	session, err := s.OpenAgentToolSession(client)
	if err != nil {
		t.Fatal(err)
	}
	handle := toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: agentShellPermissions, ExpiresAt: time.Now().Add(time.Minute)})
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
	t.Cleanup(func() { s.CloseToolSession(session); ws.conn.Close() })
	return s, session, handle
}

func startProcessSSH(t *testing.T, home string) *ssh.Client {
	t.Helper()
	return diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Dir = home
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "HOME=") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		cmd.Env = append(cmd.Env, "HOME="+home)
		cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
		err := cmd.Run()
		if err == nil {
			return 0
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return uint32(exit.ExitCode())
		}
		return 255
	})
}

func processCall(t *testing.T, session *ToolSession, handle string, request sshx.AgentProcessRequest) sshx.AgentProcessResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result, err := session.AgentProcess(ctx, handle, request)
	if err != nil {
		t.Fatalf("%s: %v", request.Operation, err)
	}
	return result
}

func processWait(t *testing.T, session *ToolSession, handle string, request sshx.AgentProcessRequest, want string) sshx.AgentProcessResult {
	t.Helper()
	request.Operation = "status"
	request.Command = ""
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		result := processCall(t, session, handle, request)
		if result.Status == want {
			return result
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s did not become %s", request.ID, want)
	return sshx.AgentProcessResult{}
}

func TestC02PersistentShellIsolatedSSH(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	s, session, handle := processService(t, t.TempDir(), t.TempDir(), "operator")
	execResult := processCall(t, session, handle, sshx.AgentProcessRequest{Operation: "exec", Command: "printf out; printf err >&2; exit 7"})
	if execResult.ExitCode == nil || *execResult.ExitCode != 7 || execResult.Stdout != "out" || execResult.Stderr != "err" {
		t.Fatalf("exec: %+v", execResult)
	}
	shell := sshx.AgentProcessRequest{Operation: "shell", ID: uuid.NewString()}
	processCall(t, session, handle, shell)
	processWait(t, session, handle, shell, "running")
	first := sshx.AgentProcessRequest{Operation: "submit", ID: shell.ID, CommandID: uuid.NewString(), Command: "mkdir fixture; cd fixture; export C02_TEST=retained"}
	if result := processCall(t, session, handle, first); result.Status != "submitted" {
		t.Fatalf("submit: %+v", result)
	}
	processWait(t, session, handle, first, "exited")
	second := sshx.AgentProcessRequest{Operation: "submit", ID: shell.ID, CommandID: uuid.NewString(), Command: "printf '%s\\n' \"$PWD:$C02_TEST\"; printf error >&2; head -c 40000 /dev/zero | tr '\\000' x; false"}
	processCall(t, session, handle, second)
	result := processWait(t, session, handle, second, "exited")
	if result.ExitCode == nil || *result.ExitCode != 1 || !strings.Contains(result.Stdout, "fixture:retained") || result.Stderr != "error" || !result.Truncated || result.StdoutOffset != 32768 {
		t.Fatalf("persistent state: code=%v, stdout=%q, stderr=%q, truncated=%v, offset=%d", result.ExitCode, result.Stdout[:min(100, len(result.Stdout))], result.Stderr, result.Truncated, result.StdoutOffset)
	}
	next := second
	next.Operation = "status"
	next.Command = ""
	next.StdoutOffset = result.StdoutOffset
	next.StderrOffset = result.StderrOffset
	delta := processCall(t, session, handle, next)
	if delta.Truncated || delta.Stderr != "" || len(delta.Stdout) == 0 {
		t.Fatalf("delta: %+v", delta)
	}
	interactive := sshx.AgentProcessRequest{Operation: "submit", ID: shell.ID, CommandID: uuid.NewString(), Command: "printf ready; IFS= read -r value; printf '<%s>' \"$value\"; cat", Interactive: true}
	processCall(t, session, handle, interactive)
	query := sshx.AgentProcessRequest{Operation: "status", ID: shell.ID, CommandID: interactive.CommandID}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		result = processCall(t, session, handle, query)
		if result.InputReady && result.Stdout == "ready" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !result.InputReady || result.Stdout != "ready" {
		t.Fatalf("interactive ready: %+v", result)
	}
	input := sshx.AgentProcessRequest{Operation: "input", ID: shell.ID, CommandID: interactive.CommandID, InputID: uuid.NewString(), Input: "first\n"}
	if result = processCall(t, session, handle, input); result.Status != "input_sent" {
		t.Fatalf("first input: %+v", result)
	}
	input.InputID = uuid.NewString()
	input.Input = "second\n"
	if result = processCall(t, session, handle, input); result.Status != "input_sent" {
		t.Fatalf("second input: %+v", result)
	}
	input.InputID = uuid.NewString()
	input.Input = ""
	input.EndInput = true
	if result = processCall(t, session, handle, input); result.Status != "input_ended" {
		t.Fatalf("end input: %+v", result)
	}
	result = processWait(t, session, handle, query, "exited")
	if result.Stdout != "ready<first>second\n" || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("interactive result: %+v", result)
	}
	processCall(t, session, handle, sshx.AgentProcessRequest{Operation: "cancel", ID: shell.ID})
	processWait(t, session, handle, shell, "canceled")
	closed := second
	closed.CommandID = uuid.NewString()
	if _, err := session.AgentProcess(t.Context(), handle, closed); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("closed append: %v", err)
	}
	s.RevokeToolResource(session, handle)
	if _, err := session.AgentProcess(t.Context(), handle, second); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("revoked append: %v", err)
	}
	t.Log("SSH exec, directory/export, stderr/exit code, truncation, incremental output, closed and revoked input verified")
}

func TestC02JobReconnectIsolatedSSH(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	home, data := t.TempDir(), t.TempDir()
	s, session, handle := processService(t, data, home, "operator")
	job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "printf first; sleep 2; printf second; sleep 1900"}
	processCall(t, session, handle, job)
	result := processWait(t, session, handle, job, "running")
	if result.Stdout != "first" {
		t.Fatalf("job start: %+v", result)
	}
	s.CloseToolSession(session)
	if err := s.CloseWorkspace("ws"); err != nil {
		t.Fatal(err)
	}
	_, reconnected, newHandle := processService(t, data, home, "operator")
	records, err := reconnected.ListAgentProcesses(newHandle)
	if err != nil || len(records) != 1 || records[0].ID != job.ID {
		t.Fatalf("reconciliation: %+v %v", records, err)
	}
	query := sshx.AgentProcessRequest{Operation: "status", ID: job.ID, StdoutOffset: result.StdoutOffset}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		result = processCall(t, reconnected, newHandle, query)
		if result.Stdout == "second" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if result.Stdout != "second" || result.Status != "running" {
		t.Fatalf("delta: %+v", result)
	}
	repeated := processCall(t, reconnected, newHandle, job)
	if repeated.Stdout != "firstsecond" || repeated.Status != "running" {
		t.Fatalf("repeated start: %+v", repeated)
	}
	_, other, otherHandle := processService(t, data, home, "other-client")
	if _, err = other.AgentProcess(t.Context(), otherHandle, query); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("foreign client: %v", err)
	}
	cancel := sshx.AgentProcessRequest{Operation: "cancel", ID: job.ID}
	if result = processCall(t, reconnected, newHandle, cancel); result.Status != "cancel_requested" {
		t.Fatalf("cancel request: %+v", result)
	}
	processWait(t, reconnected, newHandle, cancel, "canceled")
	t.Log("SSH disconnected; recreated service reconciled 1900-second job, read delta, refused other client, avoided replay and confirmed cancellation")
}

var c02LongTest = flag.Bool("c02-long", false, "run the 30-minute isolated SSH job test")

// Opt-in wall-clock test for the acceptance threshold. Run with
// go test ./internal/service -run '^TestC02LongJobIsolatedSSH$' -timeout=35m -v -args -c02-long
func TestC02LongJobIsolatedSSH(t *testing.T) {
	if !*c02LongTest {
		t.Skip("opt-in 30-minute remote job test")
	}
	home, data := t.TempDir(), t.TempDir()
	s, session, handle := processService(t, data, home, "operator")
	job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "printf started; sleep 1810; printf survived; sleep 120"}
	processCall(t, session, handle, job)
	first := processWait(t, session, handle, job, "running")
	if first.Stdout != "started" {
		t.Fatalf("initial output: %+v", first)
	}
	started := time.Now()
	s.CloseToolSession(session)
	if err := s.CloseWorkspace("ws"); err != nil {
		t.Fatal(err)
	}
	t.Logf("SSH disconnected at %s; waiting for remote job to pass 30 minutes", started.UTC())
	time.Sleep(1815 * time.Second)
	_, reconnected, newHandle := processService(t, data, home, "operator")
	records, err := reconnected.ListAgentProcesses(newHandle)
	if err != nil || len(records) != 1 || records[0].ID != job.ID {
		t.Fatalf("reconciliation: %+v %v", records, err)
	}
	query := sshx.AgentProcessRequest{Operation: "status", ID: job.ID, StdoutOffset: first.StdoutOffset}
	result := processCall(t, reconnected, newHandle, query)
	if result.Status != "running" || result.Stdout != "survived" {
		t.Fatalf("remote job after %s: %+v", time.Since(started), result)
	}
	cancel := sshx.AgentProcessRequest{Operation: "cancel", ID: job.ID}
	processCall(t, reconnected, newHandle, cancel)
	processWait(t, reconnected, newHandle, cancel, "canceled")
	t.Logf("remote job stayed alive without SSH for %s, incremental output and cancellation verified", time.Since(started))
}

func TestC02AuthorizationAndUnknown(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	s, session, handle := processService(t, data, home, "operator")
	job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "touch unexpected"}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return false })
	if _, err := session.AgentProcess(t.Context(), handle, job); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("rejected approval: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "unexpected")); !os.IsNotExist(err) {
		t.Fatalf("unexpected side effect: %v", err)
	}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
	// Simulate a durable local reservation whose remote request outcome is unknown.
	grant := s.tools.sessions[session.key()].grants[handle]
	target := grant.workspace.transferTarget
	record := AgentProcessRecord{ID: job.ID, Kind: "job", ClientID: "operator", ServerID: grant.spec.ServerID, Account: grant.spec.Account, Host: target.Host, Port: target.Port, HostKey: target.HostKey, Grant: handle}
	if err := s.reserveAgentProcess(record); err != nil {
		t.Fatal(err)
	}
	result := processCall(t, session, handle, job)
	if result.Status != "unknown" {
		t.Fatalf("unknown launch: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(home, "unexpected")); !os.IsNotExist(err) {
		t.Fatalf("replayed command: %v", err)
	}
	// A different SSH account must not be able to access the existing record.
	s.wsMu.Lock()
	grant.spec.Account = "another-account"
	s.wsMu.Unlock()
	if _, err := session.AgentProcess(t.Context(), handle, sshx.AgentProcessRequest{Operation: "status", ID: job.ID}); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("foreign account: %v", err)
	}
}

func TestC02MissingPersistence(t *testing.T) {
	conn := diagnosticFixture(t, func(string, ssh.Channel) uint32 { return 127 })
	result, err := sshx.AgentProcess(t.Context(), conn, sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "true"})
	if result.Status != "unknown" || !errors.Is(err, sshx.ErrAgentPersistenceUnavailable) {
		t.Fatalf("missing persistence: %+v, %v", result, err)
	}
}

func TestC02ReconcileAfterLocalProcessRestart(t *testing.T) {
	if home := os.Getenv("TERMFERRY_C02_RESTART_HOME"); home != "" {
		s, session, handle := processService(t, os.Getenv("TERMFERRY_C02_RESTART_DATA"), home, "operator")
		if os.Getenv("TERMFERRY_C02_RESTART_PHASE") == "start" {
			job := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: "printf restart-marker; sleep 1900"}
			processCall(t, session, handle, job)
			processWait(t, session, handle, job, "running")
			s.CloseToolSession(session)
			if err := s.CloseWorkspace("ws"); err != nil {
				t.Fatal(err)
			}
			return
		}
		records, err := session.ListAgentProcesses(handle)
		if err != nil || len(records) != 1 {
			t.Fatalf("reconcile in restarted process: %+v, %v", records, err)
		}
		query := sshx.AgentProcessRequest{Operation: "status", ID: records[0].ID}
		result := processWait(t, session, handle, query, "running")
		if result.Stdout != "restart-marker" {
			t.Fatalf("restarted output: %+v", result)
		}
		query.Operation = "cancel"
		processCall(t, session, handle, query)
		processWait(t, session, handle, query, "canceled")
		return
	}
	home, data := t.TempDir(), t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"start", "recover"} {
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestC02ReconcileAfterLocalProcessRestart$", "-test.v")
		cmd.Env = append(os.Environ(), "TERMFERRY_C02_RESTART_HOME="+home, "TERMFERRY_C02_RESTART_DATA="+data, "TERMFERRY_C02_RESTART_PHASE="+phase)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("local process %s: %v\n%s", phase, err, output)
		}
		t.Logf("local process %s exited successfully:\n%s", phase, output)
	}
}

func TestC02AgentExecutionPath(t *testing.T) {
	var handle string
	var steps atomic.Int32
	var approved atomic.Int32
	s, session, oldHandle, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := agentRequestBody(t, r)
		if steps.Add(1) == 1 {
			if !strings.Contains(body, "shell.process") {
				t.Error("shell process tool missing from model scope")
			}
			agentFixtureCall(w, 1, "shell.process", handle, `{"operation":"exec","command":"printf agent-executed; exit 3"}`, "")
		} else {
			if !strings.Contains(body, "agent-executed") || !strings.Contains(body, "exitCode") {
				t.Error("missing shell result evidence")
			}
			agentFixtureAnswer(w, "command returned exit three", `["E1"]`)
		}
	})
	s.RevokeToolResource(session, oldHandle)
	ws := s.workspaces["ws"]
	ws.conn = startProcessSSH(t, t.TempDir())
	spec := ToolResourceSpec{WorkspaceID: "ws", ServerID: "fixture-server", Account: "fixture", Kind: ToolWorkspaceResource, ResourceID: "ws"}
	handle = toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: agentShellPermissions, ExpiresAt: time.Now().Add(time.Minute)})
	scope, err := s.agentScope(AgentDiagnose, session, []string{handle})
	if err != nil || scope.allows(agentAction{Name: "shell.process", Resource: handle}) {
		t.Fatalf("diagnose shell scope: %v", err)
	}
	s.SetToolApprovalHandler(func(_ context.Context, approval ToolApproval) bool {
		if approval.Command != "printf agent-executed; exit 3" || approval.Target.Account != "fixture" {
			t.Errorf("approval: %+v", approval)
			return false
		}
		approved.Add(1)
		return true
	})
	result, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentExecute, Goal: "execute a fixture command"}, session, []string{handle})
	if err != nil || result.Status != "completed" || approved.Load() != 1 || len(result.Evidence) != 1 || !strings.Contains(result.Evidence[0].Content, `"exitCode":3`) {
		t.Fatalf("Agent execution: %+v, approvals=%d, err=%v", result, approved.Load(), err)
	}
}
