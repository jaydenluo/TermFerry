package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func mcpTestInvoke(t *testing.T, session *ToolSession, name, resource, peer string, args any, want string) string {
	t.Helper()
	input, _ := json.Marshal(map[string]any{"name": name, "resource": resource, "peer": peer, "arguments": args})
	result, err := (MCPHandler{Session: session}).CallTool(t.Context(), "termferry_call", input)
	if want == "denied" && errors.Is(err, ErrToolDenied) {
		return ""
	}
	if err != nil || want == "denied" {
		t.Fatalf("%s expected %s: %v %v", name, want, result, err)
	}
	value := result.(map[string]any)
	body := value["content"].([]map[string]string)[0]["text"]
	if value["isError"] != (want == "failed") {
		t.Fatalf("%s expected %s: %s", name, want, body)
	}
	return body
}

func mcpTestResources(t *testing.T, session *ToolSession) string {
	t.Helper()
	result, err := (MCPHandler{Session: session}).CallTool(t.Context(), "termferry_resources", json.RawMessage("{}"))
	if err != nil {
		t.Fatal(err)
	}
	return result.(map[string]any)["content"].([]map[string]string)[0]["text"]
}

func TestMCPDirectoryPairs(t *testing.T) {
	s, _ := c03Service(t)
	if err := s.registerFileReadTools(); err != nil {
		t.Fatal(err)
	}
	local, remote, bin := c03Root(t), c03Root(t), c03Root(t)
	c03Write(t, bin, "nginx", "#!/bin/sh\nexit 0\n", 0700)
	ws := s.workspaces["ws"]
	ws.transferTarget.ServerID = ws.serverID
	ws.conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin"}, nil)
	other, _ := s.OpenMCPToolSession("other")
	m, _ := s.OpenMCPToolSession("client")
	if _, err := s.GrantMCPDirectory(m, "ws", remote, false, true); err == nil {
		t.Fatal("release without write")
	}
	dst, err := s.GrantMCPDirectory(m, "ws", remote, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.GrantMCPLocalDirectory(other, dst, local, false, false); err == nil {
		t.Fatal("foreign grant")
	}
	if _, err = s.GrantMCPLocalDirectory(m, dst, "/", false, false); err == nil {
		t.Fatal("filesystem root")
	}
	second, err := s.GrantMCPDirectory(m, "ws", c03Root(t), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.GrantMCPLocalDirectory(m, second, local, true, true); err == nil {
		t.Fatal("release without remote consent")
	}
	src, err := s.GrantMCPLocalDirectory(m, dst, local, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.GrantMCPLocalDirectory(m, dst, local, true, true); err != nil {
		t.Fatal(err)
	}
	catalog := mcpTestResources(t, m)
	if strings.Contains(catalog, local) || strings.Contains(catalog, "files.sync") || strings.Contains(catalog, `"files.release"`) || !strings.Contains(catalog, "files.compare") || !strings.Contains(catalog, dst) {
		t.Fatal(catalog)
	}
	mcpTestInvoke(t, m, "files.compare", dst, src, struct{}{}, "ok")
	mcpTestInvoke(t, m, "files.compare", second, src, struct{}{}, "denied")
	mcpTestInvoke(t, m, "files.sync", dst, src, struct{}{}, "denied")
	mcpTestInvoke(t, m, "files.release", dst, src, struct{}{}, "denied")
	mcpTestInvoke(t, m, "shell.process", dst, "", struct{}{}, "denied")
	if !m.AuditMCPRevocation(src) {
		t.Fatal("revoke")
	}
	src, err = s.GrantMCPLocalDirectory(m, dst, local, true, true)
	if err != nil {
		t.Fatal(err)
	}
	catalog = mcpTestResources(t, m)
	if !strings.Contains(catalog, `"files.release"`) || !strings.Contains(catalog, "files.sync") || strings.Contains(catalog, "shell.process") {
		t.Fatal(catalog)
	}
	s.wsMu.Lock()
	permissions := s.tools.sessions[m.key()].grants[dst].permissions | s.tools.sessions[m.key()].grants[src].permissions
	s.wsMu.Unlock()
	if permissions&(ToolShell|ToolElevate) != 0 {
		t.Fatal("overprivileged grant")
	}
	c03Write(t, remote, "app", "old", 0600)
	c03Write(t, local, "app", "new", 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	release := managedRelease{ID: uuid.NewString(), Nginx: true, HealthPort: server.Listener.Addr().(*net.TCPAddr).Port, HealthPath: "/", Files: []managedTransfer{{LocalPath: "app", RemotePath: "app"}}}
	approvals := 0
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		approvals++
		if !a.Protected || a.Destination != "mcp" || a.Target.Handle != dst || a.Peer.Handle != src {
			t.Error("incorrect approval")
		}
		return approvals > 1
	})
	mcpTestInvoke(t, m, "files.release", dst, src, release, "failed")
	c03File(t, remote, "app", "old")
	mcpTestInvoke(t, m, "files.release", dst, src, release, "ok")
	c03File(t, remote, "app", "new")
	mcpTestInvoke(t, m, "files.release", dst, src, release, "failed")
	if approvals != 2 {
		t.Fatal(approvals)
	}
	if !m.AuditMCPRevocation(dst) || strings.Contains(mcpTestResources(t, m), src) {
		t.Fatal("orphan pairing")
	}
	mcpTestInvoke(t, m, "files.release", dst, src, release, "denied")
}

func TestMCPDatabaseSelection(t *testing.T) {
	s, _ := toolTestService(t)
	if err := s.registerDataReadTools(); err != nil {
		t.Fatal(err)
	}
	m, _ := s.OpenMCPToolSession("client")
	const ws = directDatabaseWorkspaceID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bound := &databaseSession{profile: DatabaseProfile{ID: "profile", Engine: DatabaseMySQL, Username: "reader", ReadOnly: true}, ctx: ctx, password: "hidden-password", pools: map[string]*sql.DB{"sample": {}}}
	s.directDatabaseWorkspace.database.sessions = map[string]*databaseSession{"profile": bound}
	choices := s.MCPDatabases()
	raw, _ := json.Marshal(choices)
	if len(choices) != 1 || strings.Contains(string(raw), bound.password) || mcpTestResources(t, m) != "[]" {
		t.Fatal(string(raw))
	}
	id := choices[0].ID
	for _, test := range []struct {
		id, db, schema string
		write          bool
	}{
		{"", "sample", "sample", false}, {"stale", "sample", "sample", false}, {id, "unknown", "unknown", false}, {id, "sample", "", false}, {id, "sample", "outside", false}, {id, "sample", "sample", true},
	} {
		if _, err := s.GrantMCPDatabase(m, ws, "profile", test.id, test.db, test.schema, test.write); err == nil {
			t.Fatal(test)
		}
	}
	if len(bound.pools) != 1 || mcpTestResources(t, m) != "[]" {
		t.Fatal("denial created pool or grant")
	}
	handle, err := s.GrantMCPDatabase(m, ws, "profile", id, "sample", "sample", false)
	if err != nil {
		t.Fatal(err)
	}
	catalog := mcpTestResources(t, m)
	if !strings.Contains(catalog, "database.query") || strings.Contains(catalog, `"database.backup"`) || strings.Contains(catalog, bound.password) {
		t.Fatal(catalog)
	}
	toolTestDenied(t, m, handle, "database.backup")
	s.tools.sessions[m.key()].grants[handle].expiresAt = time.Now().Add(-time.Second)
	toolTestDenied(t, m, handle, "database.query")
	handle, err = s.GrantMCPDatabase(m, ws, "profile", id, "sample", "sample", false)
	if err != nil || mcpTestResources(t, m) == "[]" {
		t.Fatal(err)
	}
	cancel()
	toolTestDenied(t, m, handle, "database.query")
	if mcpTestResources(t, m) != "[]" || len(s.MCPDatabases()) != 0 {
		t.Fatal("closed database visible")
	}
}
