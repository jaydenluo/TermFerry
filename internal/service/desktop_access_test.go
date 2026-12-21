package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"termferry/internal/model"
	"termferry/internal/sshx"
	"termferry/internal/store"
)

func TestF02DesktopPermissionMatrix(t *testing.T) {
	now := time.Unix(1000, 0)
	sel := AgentResourceSelection{Kind: ToolWorkspaceResource, Account: "alice"}
	r, err := desktopRule(sel, nil, now)
	if err != nil || r.Mode != ToolReadOnly || r.effectivePermissions() != 0 {
		t.Fatal(r, err)
	}
	for mask := 0; mask < 8; mask++ {
		for _, mode := range []string{"collaborative", "autonomous"} {
			auth := DesktopAuthorization{Mode: mode, ExpiresAt: now.Add(time.Minute).UnixMilli(), Write: mask&1 != 0, Shell: mask&2 != 0, Elevate: mask&4 != 0}
			r, err := desktopRule(sel, &auth, now)
			if err != nil || r.effectivePermissions() != ToolPermission(mask<<1) || r.NonProduction {
				t.Fatalf("%+v gave %+v %v", auth, r, err)
			}
		}
	}
	for _, auth := range []DesktopAuthorization{
		{Mode: "read", ExpiresAt: now.UnixMilli()},
		{Mode: "read", ExpiresAt: now.Add(5*time.Minute + time.Millisecond).UnixMilli()},
		{Mode: "read", Write: true, ExpiresAt: now.Add(time.Minute).UnixMilli()},
		{Mode: "other", ExpiresAt: now.Add(time.Minute).UnixMilli()},
		{Mode: "collaborative", Release: true, Write: true, ExpiresAt: now.Add(time.Minute).UnixMilli()},
	} {
		if _, err := desktopRule(sel, &auth, now); err == nil {
			t.Fatal("accepted", auth)
		}
	}
	sel.Account = "root"
	if _, err := desktopRule(sel, &DesktopAuthorization{Shell: true, Mode: "collaborative", ExpiresAt: now.Add(time.Minute).UnixMilli()}, now); err == nil {
		t.Fatal("implicit elevation")
	}
}

func TestF02ShellAndRevocationOverSSH(t *testing.T) {
	home := c03Root(t)
	s, session, old := processService(t, t.TempDir(), home, "desktop-agent")
	s.RevokeToolResource(session, old)
	sel := AgentResourceSelection{WorkspaceID: "ws", ServerID: "server", Account: "alice", Kind: ToolWorkspaceResource, ResourceID: "ws"}
	auth := DesktopAuthorization{Shell: true, Mode: "collaborative", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	grant := func() string {
		handle, err := s.GrantDesktopResource(session, sel, &auth)
		if err != nil {
			t.Fatal(err)
		}
		return handle
	}
	for _, bad := range []AgentResourceSelection{
		{WorkspaceID: "ws", ServerID: "other", Account: "alice", Kind: ToolWorkspaceResource, ResourceID: "ws"},
		{WorkspaceID: "ws", ServerID: "server", Account: "bob", Kind: ToolWorkspaceResource, ResourceID: "ws"},
	} {
		if _, err := s.GrantDesktopResource(session, bad, &auth); !errors.Is(err, ErrToolDenied) {
			t.Fatal(err)
		}
	}
	handle := grant()
	if result := processCall(t, session, handle, sshx.AgentProcessRequest{Operation: "exec", Command: "pwd"}); strings.TrimSpace(result.Stdout) != home {
		t.Fatal(result)
	}
	request := sshx.AgentProcessRequest{Operation: "exec", Command: "pwd; touch forbidden"}
	other, err := s.OpenAgentToolSession("desktop-agent")
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseToolSession(other)
	for _, caller := range []*ToolSession{session, other} {
		if _, err := caller.AgentProcess(t.Context(), handle, request); !errors.Is(err, ErrToolDenied) {
			t.Fatal(err)
		}
	}
	s.RevokeToolResource(session, handle)
	auth.Write = true
	handle = grant()
	if _, err := session.AgentProcess(t.Context(), handle, request); !errors.Is(err, ErrToolDenied) {
		t.Fatal(err)
	}
	s.RevokeToolResource(session, handle)
	auth.Elevate = true
	handle = grant()
	started := make(chan struct{})
	s.SetToolApprovalHandler(func(ctx context.Context, a ToolApproval) bool {
		close(started)
		<-ctx.Done()
		return true
	})
	done := make(chan error, 1)
	go func() { _, err := session.AgentProcess(t.Context(), handle, request); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no approval")
	}
	if !s.RevokeToolResource(session, handle) {
		t.Fatal("revoke failed")
	}
	if err := <-done; !errors.Is(err, ErrToolDenied) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "forbidden")); !os.IsNotExist(err) {
		t.Fatal("unapproved command ran", err)
	}
}

func TestF02ManagedProductionAndAudit(t *testing.T) {
	for _, scenario := range []string{"test", "production", "unknown", "different-content", "target-changed", "preview-changed", "revoke", "collaborative"} {
		t.Run(scenario, func(t *testing.T) {
			s, session := c03Service(t)
			s.auditRepo = store.NewAuditRepo(s.db)
			ws := s.workspaces["ws"]
			ws.conn = c03SSH(t, nil, nil)
			ws.transferTarget.Host, ws.transferTarget.Port, ws.transferTarget.HostKey = "server.invalid", 22, "fixture-key"
			server, err := s.servers.Get("server")
			if err != nil {
				t.Fatal(err)
			}
			server.User, server.Group, server.HostKeyFingerprint = "alice", "production", "fixture-key"
			switch scenario {
			case "test", "different-content", "collaborative":
				server.Group = "test"
			case "unknown":
				server.Group = ""
			}
			if err = s.servers.Update(server); err != nil {
				t.Fatal(err)
			}
			root := c03Root(t)
			path := filepath.Join(root, "config")
			if err = os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			sel := AgentResourceSelection{WorkspaceID: "ws", ServerID: "server", Account: "alice", Kind: ToolDirectoryResource, ResourceID: root}
			auth := DesktopAuthorization{Write: true, Mode: "autonomous", ExpiresAt: time.Now().Add(time.Minute).UnixMilli(), Path: "config", Content: "authorized-value"}
			if scenario == "collaborative" {
				auth.Mode, auth.Path, auth.Content = "collaborative", "", ""
			}
			handle, err := s.GrantDesktopResource(session, sel, &auth)
			if err != nil {
				t.Fatal(err)
			}
			approvals := 0
			s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
				approvals++
				if a.Target.Handle != handle || a.Target.Account != "alice" || a.Host != "server.invalid" || scenario != "different-content" && !a.Protected {
					t.Error("approval identity", a)
				}
				switch scenario {
				case "target-changed":
					s.wsMu.Lock()
					ws.transferTarget.HostKey = "replacement"
					s.wsMu.Unlock()
					return true
				case "preview-changed":
					if err := os.WriteFile(path, []byte("external"), 0600); err != nil {
						t.Error(err)
					}
					return true
				case "revoke":
					s.RevokeToolResource(session, handle)
					return true
				}
				return false
			})
			args := json.RawMessage(`{"path":"config","content":"authorized-value"}`)
			if scenario == "different-content" {
				args = json.RawMessage(`{"path":"config","content":"other-value"}`)
			}
			call, err := session.Start(t.Context(), ToolRequest{Name: "files.write", TaskID: "f02-fixture", Resource: handle, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			result := <-call.Done
			want := "original"
			if scenario == "test" {
				if result.Status != ToolSucceeded || approvals != 0 {
					t.Fatal(result, approvals)
				}
				want = "authorized-value"
			} else {
				if result.Status == ToolSucceeded || approvals != 1 {
					t.Fatal(result, approvals)
				}
				if scenario == "preview-changed" {
					want = "external"
				}
				if files, err := os.ReadDir(root); err != nil || len(files) != 1 {
					t.Fatal("unexpected backup", files, err)
				}
			}
			c03File(t, root, "config", want)
			logs, err := s.auditRepo.List(20)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[model.ActionType]bool{}
			for _, row := range logs {
				var detail map[string]string
				if json.Unmarshal([]byte(row.Detail), &detail) != nil || strings.Contains(row.Detail, "authorized-value") || detail["grantId"] != handle {
					t.Fatal("audit detail", row)
				}
				if row.Action != model.ActionToolGrant && (detail["callId"] != call.ID || detail["taskId"] != "f02-fixture" || detail["tool"] != "files.write") {
					t.Fatal("correlation", row)
				}
				if row.Action == model.ActionToolApproval && (len(detail["actionDigest"]) != 64 || (detail["decision"] == "automatic") != (scenario == "test")) {
					t.Fatal("approval digest", row)
				}
				seen[row.Action] = true
			}
			if !seen[model.ActionToolApproval] || !seen[model.ActionToolCall] || !seen[model.ActionToolGrant] || !seen[model.ActionToolResult] {
				t.Fatal("missing audit", seen)
			}
		})
	}
}

func TestF02ExpiryAndDatabaseScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := toolTestService(t)
		session, _ := s.OpenAgentToolSession("desktop-agent")
		defer s.CloseToolSession(session)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		bound := &databaseSession{profile: DatabaseProfile{ID: "db", Engine: DatabaseMySQL, Username: "reader", ReadOnly: true},
			ctx: ctx, pools: map[string]*sql.DB{"sample": {}}}
		s.directDatabaseWorkspace.database.sessions = map[string]*databaseSession{"db": bound}
		db := AgentResourceSelection{WorkspaceID: directDatabaseWorkspaceID, Kind: ToolDatabaseResource, Connection: "db", Database: "sample", Schema: "sample", ResourceID: "db/sample/sample", Account: "reader"}
		expires := time.Now().Add(time.Minute)
		auth := DesktopAuthorization{Mode: "collaborative", ExpiresAt: expires.UnixMilli(), Write: true}
		if _, err := s.GrantDesktopResource(session, db, &auth); !errors.Is(err, ErrToolDenied) {
			t.Fatal(err)
		}
		auth.Write = false
		other := db
		other.Account = "different"
		if _, err := s.GrantDesktopResource(session, other, &auth); !errors.Is(err, ErrToolDenied) {
			t.Fatal(err)
		}
		if _, err := s.GrantDesktopResource(session, db, &auth); err != nil {
			t.Fatal(err)
		}
		if got, _ := session.ListResources(); len(got) != 1 {
			t.Fatal(got)
		}
		time.Sleep(time.Minute)
		if got, _ := session.ListResources(); len(got) != 0 {
			t.Fatal(got)
		}
		if _, err := s.GrantDesktopResource(session, db, &auth); !errors.Is(err, ErrToolDenied) {
			t.Fatal("expired authorization replayed")
		}
	})
}

func TestF02ReleaseRequiresSameLiveHost(t *testing.T) {
	s, session := c03Service(t)
	auth := DesktopAuthorization{Mode: "collaborative", Write: true, Release: true, ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	grant := func(kind, resource string) string {
		h, err := s.GrantDesktopResource(session, AgentResourceSelection{Kind: kind, ResourceID: resource, WorkspaceID: "ws", ServerID: "server", Account: "alice"}, &auth)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	remote := grant(ToolDirectoryResource, "/fixture")
	local := grant(ToolLocalDirectoryResource, c03Root(t))
	check := func(want bool, handles ...string) {
		t.Helper()
		scope, err := s.agentScope(AgentExecute, session, handles)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := scope.resources[remote].tools["files.release"]; ok != want {
			t.Fatal("release availability", ok)
		}
	}
	check(false, remote, local)
	auth.Write, auth.Release, auth.Shell = false, false, true
	host := grant(ToolWorkspaceResource, "ws")
	check(false, remote, local)
	check(true, remote, local, host)
	s.RevokeToolResource(session, host)
	check(false, remote, local)
}
