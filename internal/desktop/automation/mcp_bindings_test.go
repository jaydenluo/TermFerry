package automation

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"termferry/internal/localmcp"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
	"termferry/internal/store"
	"testing"
	"time"
)

func TestDesktopMCPBridgeLifecycle(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	app := New(svc, t.Context, nil)
	defer app.SetMCPEnabled(false)
	status, err := app.GetMCPStatus()
	if err != nil || status.Enabled {
		t.Fatal(status, err)
	}
	if err = localmcp.Bridge(svc.DataDir(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("disabled bridge connected")
	}
	port, fingerprint, disconnect := startToolSSHFixture(t)
	defer disconnect()
	sshx.SetHostKeyVerifier(func(_ string, actual string) error {
		if actual != fingerprint {
			return fmt.Errorf("wrong fingerprint")
		}
		return nil
	})
	defer sshx.SetHostKeyVerifier(nil)
	const secret = "sk-testBridgeSecret123"
	srv, err := svc.AddServer(service.ServerInput{Alias: "MCP fixture " + secret, Host: "127.0.0.1", Port: port, User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "password"}})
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
	if !strings.HasPrefix(app.mcp.endpoint.Address, "127.0.0.1:") {
		t.Fatal("nonlocal listener")
	}
	bad, err := net.Dial("tcp4", app.mcp.endpoint.Address)
	if err != nil {
		t.Fatal(err)
	}
	_ = bad.SetDeadline(time.Now().Add(time.Second))
	badReader := bufio.NewReader(bad)
	if _, err = badReader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintln(bad, "invalid")
	if _, err = badReader.ReadString('\n'); err == nil {
		t.Fatal("invalid auth accepted")
	}
	bad.Close()
	client, bridge := net.Pipe()
	defer client.Close()
	defer bridge.Close()
	_ = client.SetDeadline(time.Now().Add(4 * time.Second))
	finished := make(chan error, 1)
	go func() { finished <- localmcp.Bridge(svc.DataDir(), bridge, bridge); _ = bridge.Close() }()
	reader := bufio.NewReader(client)
	rpc := func(id int, method string, params any) string {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := fmt.Fprintln(client, string(req)); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	if line := rpc(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"}); !strings.Contains(line, "TermFerry") {
		t.Fatal(line)
	}
	if _, err = fmt.Fprintln(client, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
		t.Fatal(err)
	}
	if line := rpc(2, "tools/list", nil); !strings.Contains(line, "termferry_call") {
		t.Fatal(line)
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Sessions) != 1 {
		t.Fatal(status, err)
	}
	id := status.Sessions[0].ID
	call := func(handle string) any {
		return map[string]any{"name": "termferry_call", "arguments": map[string]any{"name": "workspace.info", "resource": handle, "arguments": map[string]any{}}}
	}
	if line := rpc(3, "tools/call", call("forged")); !strings.Contains(line, "tool access denied") {
		t.Fatal(line)
	}
	if err = app.GrantMCPDirectory(id, ws.WorkspaceID, "/fixture", true, true); err != nil {
		t.Fatal(err)
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Sessions[0].Resources) != 1 {
		t.Fatal(status, err)
	}
	remote := status.Sessions[0].Resources[0].Handle
	list := map[string]any{"name": "termferry_resources", "arguments": map[string]any{}}
	if err = app.pickAndGrantMCPLocalDirectory(id, remote, true, true, func(string) (string, error) { return "", nil }); err != nil {
		t.Fatal(err)
	}
	if line := rpc(30, "tools/call", list); strings.Contains(line, "files.sync") {
		t.Fatal(line)
	}
	local, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = app.pickAndGrantMCPLocalDirectory(id, remote, true, true, func(string) (string, error) { return local, nil }); err != nil {
		t.Fatal(err)
	}
	if line := rpc(31, "tools/call", list); !strings.Contains(line, "files.sync") || !strings.Contains(line, "one UUID per rollout") || strings.Contains(line, local) || strings.Contains(line, "shell.process") {
		t.Fatal(line)
	}
	if err = app.pickAndGrantMCPLocalDirectory(id, remote, false, false, func(string) (string, error) {
		return local, app.RevokeMCPResource(id, remote)
	}); err == nil {
		t.Fatal("grant revived after revocation while picking")
	}
	if line := rpc(32, "tools/call", list); strings.Contains(line, "files.") || strings.Contains(line, "local_directory") {
		t.Fatal(line)
	}
	if err = app.GrantMCPResource(id, ws.WorkspaceID, "", false); err != nil {
		t.Fatal(err)
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Sessions[0].Resources) != 1 {
		t.Fatal(status, err)
	}
	handle := status.Sessions[0].Resources[0].Handle
	if line := rpc(4, "tools/call", call(handle)); !strings.Contains(line, "MCP fixture [redacted]") || strings.Contains(line, secret) || !strings.Contains(line, `"isError":false`) {
		t.Fatal(line)
	}
	if err = app.RevokeMCPResource(id, handle); err != nil {
		t.Fatal(err)
	}
	if line := rpc(5, "tools/call", call(handle)); !strings.Contains(line, "tool access denied") {
		t.Fatal(line)
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Audit) < 3 {
		t.Fatal(status, err)
	}
	if err = app.GrantMCPResource(id, ws.WorkspaceID, "", false); err != nil {
		t.Fatal(err)
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Sessions[0].Resources) != 1 {
		t.Fatal(status, err)
	}
	handle = status.Sessions[0].Resources[0].Handle
	scope := store.OpsMemoryScope{ServerID: srv.ID, Project: "fixture"}
	if err := app.SetProjectLocalOnly(scope, true); err != nil {
		t.Fatal(err)
	}
	if line := rpc(6, "tools/call", call(handle)); !strings.Contains(line, "tool access denied") || strings.Contains(line, "MCP fixture") {
		t.Fatal(line)
	}
	if err := app.GrantMCPResource(id, ws.WorkspaceID, "", false); err == nil {
		t.Fatal("locked host was granted to external client")
	}
	if err = app.RevokeMCPSession(id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("revoked session remained connected")
	}
	status, err = app.GetMCPStatus()
	if err != nil || len(status.Sessions) != 0 {
		t.Fatal(status, err)
	}
	Close(app)
	if err = localmcp.Bridge(svc.DataDir(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("disabled bridge connected")
	}
}
