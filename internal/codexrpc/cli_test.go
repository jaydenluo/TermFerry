package codexrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Opt in to exercising the installed CLI. A fresh HOME and an explicit
// loopback provider exclude the real model account and all user settings.
func TestLocalCLI(t *testing.T) {
	if os.Getenv("TERMFERRY_CODEX_RPC_TEST") != "1" {
		t.Skip("set TERMFERRY_CODEX_RPC_TEST=1 with a compatible local Codex CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(home, "repo")
	for _, dir := range []string{cwd, filepath.Join(home, ".codex")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Input json.RawMessage
			Tools []struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		if n <= 2 && (len(body.Tools) != 1 || body.Tools[0].Name != "termferry_call") {
			t.Errorf("unexpected isolated tools: %v", body.Tools)
		}
		if n == 2 && !strings.Contains(string(body.Input), "fixture-observation") {
			t.Error("tool response missing")
		}
		if n == 5 && !strings.Contains(string(body.Input), "project greeting") {
			t.Error("resume lost history")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(data object) {
			raw, _ := json.Marshal(data)
			fmt.Fprintf(w, "data: %s\n\n", raw)
		}
		responseID := fmt.Sprintf("r%d", n)
		event(object{"type": "response.created", "response": object{"id": responseID, "status": "in_progress"}})
		item := object{"type": "message", "role": "assistant", "id": "msg_1", "phase": "final_answer", "content": []object{}}
		if n == 1 {
			item = object{"type": "function_call", "id": "fc_1", "name": "termferry_call", "call_id": "call_1", "arguments": `{"name":"workspace.info"}`}
		}
		// Exercise the native shell in a disposable project. The same write
		// must fail under read-only and succeed under workspace-write.
		if n == 3 || n == 6 {
			item = object{"type": "function_call", "id": "fc_2", "name": "exec_command", "call_id": "call_2", "arguments": `{"cmd":"printf codex-fixture > proof.txt && cat proof.txt","login":false}`}
		}
		event(object{"type": "response.output_item.added", "output_index": 0, "item": item})
		if item["type"] == "message" {
			event(object{"type": "response.output_text.delta", "item_id": "msg_1", "delta": "fixture answer", "content_index": 0, "output_index": 0})
			item["content"] = []object{{"type": "output_text", "text": "fixture answer", "annotations": []string{}}}
		}
		event(object{"type": "response.output_item.done", "output_index": 0, "item": item})
		event(object{"type": "response.completed", "response": object{"id": responseID, "status": "completed", "output": []object{item}}})
	}))
	defer server.Close()
	run := func(opts Options) Result {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "app-server", "--listen", "stdio://",
			"-c", "features.plugins=false", "-c", "features.multi_agent=false", "-c", `model_provider="fixture"`, "-c", `model_providers.fixture.name="fixture"`,
			"-c", `model_providers.fixture.base_url="`+server.URL+`/v1"`,
			"-c", `model_providers.fixture.wire_api="responses"`, "-c", `model="gpt-5.4"`,
			"-c", "check_for_update_on_startup=false", "-c", `web_search="disabled"`)
		cmd.Dir = cwd
		cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + filepath.Join(home, ".codex"), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home}
		in, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var events []string
		opts.OnEvent = func(e Event) { events = append(events, e.Kind) }
		result, err := Run(ctx, in, out, opts)
		out.Close()
		wait := cmd.Wait()
		if err != nil || wait != nil || result.Answer != "fixture answer" || result.ThreadID == "" || !slices.Contains(events, "delta") {
			t.Fatalf("run=%v wait=%v result=%+v events=%v", err, wait, result, events)
		}
		if !opts.Isolated && opts.ThreadID == "" && !slices.Contains(events, "command") {
			t.Fatalf("missing native command event: %v", events)
		}
		return result
	}
	tools := []map[string]any{{"type": "function", "name": "termferry_call", "description": "Fixture only", "inputSchema": object{"type": "object", "properties": object{"name": object{"type": "string"}}}}}
	var invoked int
	run(Options{Prompt: "test dynamic tools", Isolated: true, DynamicTools: tools, Tool: func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		if name != "termferry_call" || !strings.Contains(string(args), "workspace.info") {
			t.Errorf("unexpected tool %s %s", name, args)
		}
		invoked++
		return "fixture-observation", nil
	}})
	if invoked != 1 {
		t.Fatalf("tool calls: %d", invoked)
	}
	first := run(Options{Prompt: "project greeting", Cwd: cwd})
	proof := filepath.Join(cwd, "proof.txt")
	if _, err := os.Stat(proof); !os.IsNotExist(err) {
		t.Fatalf("read-only sandbox allowed write: %v", err)
	}
	second := run(Options{Prompt: "follow up", Cwd: cwd, ThreadID: first.ThreadID})
	if first.ThreadID != second.ThreadID || calls.Load() != 5 {
		t.Fatal("unexpected thread or model request count")
	}
	run(Options{Prompt: "workspace write policy check", Cwd: cwd, Writable: true})
	if data, err := os.ReadFile(proof); err != nil || string(data) != "codex-fixture" || calls.Load() != 7 {
		t.Fatalf("workspace-write fixture: %q %v, requests=%d", data, err, calls.Load())
	}
}
