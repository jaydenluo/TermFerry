package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestCodexBoundaries(t *testing.T) {
	s, _ := modelFixture(t)
	in := CodexProject{Prompt: "read project", Cwd: t.TempDir()}
	if _, err := s.RunCodexProject(t.Context(), uuid.NewString(), in, CodexControl{}); !errors.Is(err, ErrToolDenied) {
		t.Fatal("no approval", err)
	}
	token := uuid.NewString()
	thread := codexThread{Cwd: in.Cwd, Target: WorkspaceTransferTarget{HostKey: "host-a", User: "user"}, ID: "private-thread"}
	if err := s.saveCodexThread(token, thread); err != nil {
		t.Fatal(err)
	}
	thread.Target.HostKey = "host-b"
	if _, err := s.loadCodexThread(token, thread); err == nil {
		t.Fatal("resumed a foreign thread")
	}
	approvals := 0
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { approvals++; return false })
	for _, in := range []AgentInput{
		{Goal: "private", Mode: AgentAsk, Sensitive: true, Engine: "codex"},
		{Goal: "password=secret-value", Mode: AgentAsk, Engine: "codex"},
		{Goal: "private", Mode: AgentAsk, SourceWorkspaces: []string{"missing"}, Engine: "codex"},
	} {
		r, err := s.RunAgent(t.Context(), in, nil, nil)
		if err != nil || r.Status != "access_denied" || approvals != 0 {
			t.Fatalf("privacy check: %+v %v", r, err)
		}
	}
	if limitsForAgent(AgentInput{MaxTurns: 64}).run <= 5*time.Minute {
		t.Fatal("extended task not activated")
	}
}

// Real CLI, private model transport, actual ToolSession dispatcher, and a
// loopback SSH account. No real account, cloud endpoint or host is needed.
func TestCodexServiceLoopback(t *testing.T) {
	if os.Getenv("TERMFERRY_CODEX_RPC_TEST") != "1" || runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root POSIX Codex CLI fixture")
	}
	bin, err := codexCLI()
	if err != nil {
		t.Fatal(err)
	}
	root := c03Root(t)
	if err := os.Mkdir(filepath.Join(root, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "project with ' spaces")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	s, session, handle, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected built-in inference")
		w.WriteHeader(400)
	})
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool { return a.Tool == "codex.managed" })
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Input json.RawMessage
			Tools []struct{ Name string }
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid request")
			http.Error(w, "bad request", 400)
			return
		}
		i := n.Add(1)
		if i <= 2 && (len(body.Tools) != 1 || body.Tools[0].Name != "run_tool") {
			t.Errorf("unexpected tools: %+v", body.Tools)
		}
		if i == 2 && !strings.Contains(string(body.Input), "fixture-server") {
			t.Error("missing live tool result")
		}
		if (i == 4 || i == 6) && !strings.Contains(string(body.Input), "project greeting") {
			t.Error("missing resumed conversation")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		type obj = map[string]any
		event := func(e obj) { raw, _ := json.Marshal(e); fmt.Fprintf(w, "data: %s\n\n", raw) }
		responseID := fmt.Sprintf("r%d", i)
		event(obj{"type": "response.created", "response": obj{"id": responseID, "status": "in_progress"}})
		answer := "checked"
		if i == 2 {
			answer = `{"answer":"fixture confirmed","evidence":["E1"],"remaining":[]}`
		}
		item := obj{"type": "message", "role": "assistant", "id": "m", "phase": "final_answer", "content": []obj{}}
		if i == 1 {
			item = obj{"type": "function_call", "id": "fc", "name": "run_tool", "call_id": "call", "arguments": fmt.Sprintf(`{"name":"workspace.info","resource":%q,"arguments":{}}`, handle)}
		}
		event(obj{"type": "response.output_item.added", "output_index": 0, "item": item})
		if i > 1 {
			event(obj{"type": "response.output_text.delta", "item_id": "m", "delta": answer, "content_index": 0, "output_index": 0})
			item["content"] = []obj{{"type": "output_text", "text": answer, "annotations": []string{}}}
		}
		event(obj{"type": "response.output_item.done", "output_index": 0, "item": item})
		event(obj{"type": "response.completed", "response": obj{"id": responseID, "status": "completed", "output": []obj{item}}})
	}))
	defer server.Close()
	// Use a short-lived launcher to exclude inherited credentials and config.
	launcher := "#!/bin/sh\nexec /usr/bin/env -i HOME=" + quoteUserCommand(root) + " CODEX_HOME=" + quoteUserCommand(filepath.Join(root, ".codex")) + " PATH=/usr/bin:/bin TMPDIR=" + quoteUserCommand(root) + " " + quoteUserCommand(bin) + ` "$@" -c 'model_provider="fixture"' -c 'model_providers.fixture.name="fixture"' -c 'model_providers.fixture.base_url="` + server.URL + `/v1"' -c 'model_providers.fixture.wire_api="responses"' -c 'model="gpt-5.4"' -c 'check_for_update_on_startup=false'`
	if err := os.WriteFile(filepath.Join(root, "codex"), []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":/usr/bin:/bin")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	result, err := s.RunAgent(ctx, AgentInput{Mode: AgentDiagnose, Engine: "codex", Goal: "identify fixture", Selected: "{}"}, session, []string{handle})
	if err != nil || result.Status != "completed" || result.Answer != "fixture confirmed" || len(result.Evidence) != 1 || result.Evidence[0].Status != ToolSucceeded {
		t.Fatalf("managed: %+v %v", result, err)
	}
	sshClient := diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
		cmd.Env = []string{"HOME=" + root, "PATH=" + root + ":/usr/bin:/bin"}
		cmd.Dir = root
		cmd.Stdin, cmd.Stdout, cmd.Stderr = channel, channel, channel.Stderr()
		if err := cmd.Run(); err != nil {
			return 1
		}
		return 0
	})
	ws := &workspace{serverID: "fixture", conn: sshClient, transferTarget: WorkspaceTransferTarget{ServerID: "fixture", Host: "loopback", HostKey: "fixture", User: "alice"}}
	s.workspaces["codex"] = ws
	for _, id := range []string{"", "codex"} {
		control := CodexControl{Approve: func(_ context.Context, a ToolApproval) bool { return a.Tool == "codex.project" && !a.Target.Writable }}
		in := CodexProject{Cwd: repo, Prompt: "project greeting", WorkspaceID: id}
		r, err := s.RunCodexProject(ctx, uuid.NewString(), in, control)
		if err != nil || r.Resume == "" || r.Answer != "checked" {
			t.Fatalf("start %q: %+v %v", id, r, err)
		}
		in.Resume, in.Prompt = r.Resume, "continue"
		follow, err := s.RunCodexProject(ctx, uuid.NewString(), in, control)
		if err != nil || follow.Resume != r.Resume || follow.Answer != "checked" {
			t.Fatalf("resume %q: %+v %v", id, follow, err)
		}
	}
	if n.Load() != 6 {
		t.Fatal(n.Load())
	}
}
