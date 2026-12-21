package automation

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"termferry/internal/localmcp"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
)

func TestMCPClientProbeBridge(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-2] != "--mcp-stdio" {
		return
	}
	if err := localmcp.Bridge(os.Args[len(os.Args)-1], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

var testMCPClients = flag.Bool("termferry-mcp-clients", false, "verify installed MCP clients using isolated configurations")

func TestMCPInstalledClients(t *testing.T) {
	if !*testMCPClients {
		t.Skip("opt-in to installed local CLI tests")
	}
	base := t.TempDir()
	svc, err := service.New(base)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	app := New(svc, t.Context, nil)
	defer app.SetMCPEnabled(false)
	port, fingerprint, disconnect := startToolSSHFixture(t)
	defer disconnect()
	sshx.SetHostKeyVerifier(func(_ string, actual string) error {
		if actual != fingerprint {
			return fmt.Errorf("wrong fingerprint")
		}
		return nil
	})
	defer sshx.SetHostKeyVerifier(nil)
	srv, err := svc.AddServer(service.ServerInput{Alias: "MCP client fixture", Host: "127.0.0.1", Port: port, User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "password"}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := svc.OpenWorkspaceSession(srv.ID, "test-password")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.CloseWorkspace(ws.WorkspaceID)
	if err = app.SetMCPEnabled(true); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config := localmcp.ClientConfig{Command: exe, Args: []string{"-test.run=^TestMCPClientProbeBridge$", "--", "--mcp-stdio", base}}
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			binary, err := exec.LookPath(client)
			if err != nil {
				t.Skip(err)
			}
			dir := t.TempDir()
			path, env := "config.toml", "CODEX_HOME"
			if client == "claude" {
				path, env = ".claude.json", "CLAUDE_CONFIG_DIR"
			}
			path = filepath.Join(dir, path)
			preview, err := localmcp.PreviewConfig(client, path, config, false)
			if err != nil {
				t.Fatal(err)
			}
			if err = localmcp.ApplyConfig(client, path, config, false, preview.Revision); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			command := func(args ...string) *exec.Cmd {
				cmd := exec.CommandContext(ctx, binary, args...)
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), env + "=" + dir, "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
				return cmd
			}
			if client == "claude" {
				cmd := command("mcp", "list")
				data, err := cmd.CombinedOutput()
				t.Logf("Claude Code mcp list: %s", data)
				if err != nil || !strings.Contains(string(data), "Connected") {
					t.Fatalf("Claude health check: %v", err)
				}
				verifyClaudeMCPCall(t, command)
				return
			}
			call, stop := startCodexMCPProbe(t, command, dir)
			defer stop()
			var session MCPSessionInfo
			live, err := app.GetMCPStatus()
			if err != nil || len(live.Sessions) == 0 {
				t.Fatal(live, err)
			}
			session = live.Sessions[len(live.Sessions)-1]
			if err = app.GrantMCPResource(session.ID, ws.WorkspaceID, "", false); err != nil {
				t.Fatal(err)
			}
			result := call("termferry_resources", map[string]any{})
			if !strings.Contains(string(result), "workspace.info") {
				t.Fatal(string(result))
			}
			live, err = app.GetMCPStatus()
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range live.Sessions {
				if item.ID == session.ID {
					session = item
					break
				}
			}
			result = call("termferry_call", map[string]any{"name": "workspace.info", "resource": session.Resources[0].Handle, "arguments": map[string]any{}})
			if !strings.Contains(string(result), "MCP client fixture") {
				t.Fatal(string(result))
			}
			t.Log("Codex called workspace.info with an isolated SSH grant")
		})
	}
}

// The real CLI drives MCP; a loopback Anthropic response selects the tool so
// the probe needs neither an account nor model network access.
func verifyClaudeMCPCall(t *testing.T, command func(...string) *exec.Cmd) {
	t.Helper()
	const tool = "mcp__termferry__termferry_resources"
	called := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || !strings.Contains(string(payload), tool) {
			http.Error(w, "MCP tool unavailable", 400)
			return
		}
		hasResult := strings.Contains(string(payload), `"tool_use_id":"toolu_termferry_fixture"`) && strings.Contains(string(payload), `"text":"[]"`)
		if hasResult {
			select {
			case called <- true:
			default:
			}
		}
		block := map[string]any{"type": "tool_use", "id": "toolu_termferry_fixture", "name": tool, "input": map[string]any{}}
		stop := "tool_use"
		if hasResult {
			block = map[string]any{"type": "text", "text": "fixture complete"}
			stop = "end_turn"
		}
		message := map[string]any{"id": "msg_termferry_fixture", "type": "message", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(kind string, event map[string]any) {
			event["type"] = kind
			data, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
		}
		send("message_start", map[string]any{"message": message})
		send("content_block_start", map[string]any{"index": 0, "content_block": block})
		if !hasResult {
			send("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": "{}"}})
		}
		send("content_block_stop", map[string]any{"index": 0})
		send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 2}})
		send("message_stop", map[string]any{})
	}))
	defer server.Close()
	cmd := command("--print", "--no-session-persistence", "--model", "claude-sonnet-4-6", "--allowedTools", tool, "--", "Call the TermFerry resource list once.")
	cmd.Env = append(cmd.Env, "ANTHROPIC_BASE_URL="+server.URL, "ANTHROPIC_API_KEY=local-fixture", "ENABLE_TOOL_SEARCH=false")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Claude tool round trip: %v, %s", err, output)
	}
	select {
	case <-called:
		t.Log("Claude Code enumerated tools and received the empty resource list over MCP")
	default:
		t.Fatalf("Claude did not return the ungranted resource list: %s", output)
	}
}

func startCodexMCPProbe(t *testing.T, command func(...string) *exec.Cmd, dir string) (func(string, any) json.RawMessage, func()) {
	t.Helper()
	cmd := command("app-server", "-c", "analytics.enabled=false", "-c", "features.apps=false")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(stop)
	reader := bufio.NewReader(stdout)
	rpc := func(id int, method string, params any) json.RawMessage {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if _, err := fmt.Fprintln(stdin, string(req)); err != nil {
			t.Fatal(err)
		}
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			var response struct {
				ID     json.RawMessage
				Result json.RawMessage
				Error  json.RawMessage
			}
			if json.Unmarshal(line, &response) == nil && string(response.ID) == strconv.Itoa(id) {
				if len(response.Error) > 0 {
					t.Fatalf("%s: %s", method, response.Error)
				}
				return response.Result
			}
		}
	}
	rpc(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "termferry-test", "version": "1.0"}})
	_, _ = fmt.Fprintln(stdin, `{"method":"initialized"}`)
	thread := rpc(2, "thread/start", map[string]any{"cwd": dir, "ephemeral": true})
	var started struct{ Thread struct{ ID string } }
	if json.Unmarshal(thread, &started) != nil || started.Thread.ID == "" {
		t.Fatal(string(thread))
	}
	status := rpc(3, "mcpServerStatus/list", map[string]any{"serverName": "termferry", "threadId": started.Thread.ID, "detail": "toolsAndAuthOnly"})
	if !strings.Contains(string(status), "termferry_call") {
		t.Fatal(string(status))
	}
	t.Log("Codex initialized bridge and enumerated tools")

	id := 3
	return func(tool string, arguments any) json.RawMessage {
		id++
		return rpc(id, "mcpServer/tool/call", map[string]any{"threadId": started.Thread.ID, "server": "termferry", "tool": tool, "arguments": arguments})
	}, stop
}
