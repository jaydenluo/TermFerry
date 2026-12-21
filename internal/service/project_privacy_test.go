package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/store"
)

func privacyScope(t *testing.T, s *Service) store.OpsMemoryScope {
	t.Helper()
	host, err := s.AddServer(ServerInput{Alias: "privacy", Host: "127.0.0.1", Port: 22, User: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return store.OpsMemoryScope{ServerID: host.ID, Project: "payments"}
}

func TestA02ProjectLockSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	scope := privacyScope(t, s)
	if err := s.SetProjectLocalOnly(scope, true); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if locked, err := s.ProjectLocalOnly(scope); err != nil || !locked {
		t.Fatalf("lost project policy: %v %v", locked, err)
	}
	fixture, spec := toolTestService(t)
	s.workspaces = fixture.workspaces
	spec.ServerID = scope.ServerID
	s.workspaces[spec.WorkspaceID].serverID = spec.ServerID
	mcp, err := s.OpenMCPToolSession("client")
	if err != nil {
		t.Fatal(err)
	}
	remote, err := s.OpenRemoteModelToolSession("provider")
	if err != nil {
		t.Fatal(err)
	}
	rule := ToolRule{ExpiresAt: time.Now().Add(time.Minute)}
	checkLocked := func() {
		t.Helper()
		if visible := s.MCPWorkspaces(); len(visible) != 1 || visible[0].ID != "other-ws" {
			t.Fatalf("wrong host scope: %+v", visible)
		}
		for _, session := range []*ToolSession{mcp, remote} {
			if _, err := s.GrantToolResource(session, spec, rule); !errors.Is(err, ErrToolDenied) {
				t.Fatalf("external grant: %v", err)
			}
		}
	}
	checkLocked()
	other := store.OpsMemoryScope{ServerID: spec.ServerID, Project: "orders"}
	if locked, err := s.ProjectLocalOnly(other); err != nil || locked {
		t.Fatal("project state conflated", err)
	}
	if err := s.SetProjectLocalOnly(other, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectLocalOnly(scope, false); err != nil {
		t.Fatal(err)
	}
	checkLocked()
	if _, err := s.db.SQL().Exec("CREATE TRIGGER prevent_unlock BEFORE DELETE ON ai_local_projects BEGIN SELECT RAISE(ABORT, 'fixture failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectLocalOnly(other, false); err == nil {
		t.Fatal("failed write accepted")
	}
	checkLocked()
	if _, err := s.db.SQL().Exec("DROP TRIGGER prevent_unlock"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectLocalOnly(other, false); err != nil {
		t.Fatal(err)
	}
	handle := toolTestGrant(t, s, mcp, spec, rule)
	if err := s.SetProjectLocalOnly(scope, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectLocalOnly(scope, false); err != nil {
		t.Fatal(err)
	}
	toolTestDenied(t, mcp, handle, "workspace.info")
}

func TestA02ModelWireAndProjectRoute(t *testing.T) {
	var posts atomic.Int32
	s, policy := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.HasPrefix(r.URL.Path, "/main/") {
			t.Errorf("unexpected destination: %s %v", r.URL.Path, err)
		}
		if strings.Contains(string(body), "fixtureSecret") || strings.Contains(string(body), "opaque value") {
			t.Error("secret appeared on model wire")
		}
		if strings.Contains(string(body), "check-log") && !strings.Contains(string(body), "[redacted]") {
			t.Error("missing filtered evidence")
		}
		agentSSE(w, map[string]any{"content": "answer sk-fixture"}, "")
		agentSSE(w, map[string]any{"content": "Secret123456\n\nend"}, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	scope := privacyScope(t, s)
	s.workspaces["reconnected"] = &workspace{serverID: scope.ServerID}
	if err := s.SetProjectLocalOnly(scope, true); err != nil {
		t.Fatal(err)
	}
	// Without the project restriction, logs go to the backup model.
	reply, err := s.RequestAI(t.Context(), AIRequest{TaskID: "local", WorkspaceID: "reconnected", Purpose: "logs", Prompt: "safe"})
	if err != nil || reply.Model != "main" {
		t.Fatal(reply, err)
	}
	assertRedacted(t, "fixtureSecret", reply.Text)
	// Also cover offline host references with no active tool grants or SSH session.
	delete(s.workspaces, "reconnected")
	in := AgentInput{Mode: AgentAsk, Goal: "safe", SourceServers: []string{scope.ServerID}, ModelID: policy.route("qa").Backup}
	result, err := s.RunAgent(t.Context(), in, nil, nil)
	if err != nil || result.Status == "completed" || posts.Load() != 1 {
		t.Fatal("explicit override escaped the sensitive route", result, err)
	}
	in.ModelID = ""
	in.Selected = `{"text":"check-log config: {\"api_key\":\"opaque value\"} sk-fixtureSecret123456"}`
	result, err = s.RunAgentStream(t.Context(), in, nil, nil, func(update AgentUpdate) {
		if strings.Contains(update.Preview, "fixture") {
			t.Error("credential in preview")
		}
	})
	if err != nil || result.Status != "completed" || posts.Load() != 2 {
		t.Fatal(result, err)
	}
	assertRedacted(t, "fixtureSecret", result)
	audit, err := s.RecentAudit(20)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(audit)
	if len(audit) < 2 || !strings.Contains(audit[0].Detail, result.TaskID) ||
		!strings.Contains(audit[0].Detail, "local_model") || !strings.Contains(audit[0].Detail, "127.0.0.1") ||
		strings.Contains(string(data), "fixtureSecret") || strings.Contains(string(data), "check-log") {
		t.Fatalf("unexpected model audit %s", data)
	}
}

func TestA02MCPMetadataAndFragments(t *testing.T) {
	s, spec := toolTestService(t)
	const secret = "sk-fixtureSecret123456"
	spec.Account = secret
	s.workspaces[spec.WorkspaceID].transferTarget.User = secret
	mcp, err := s.OpenMCPToolSession("external")
	if err != nil {
		t.Fatal(err)
	}
	handle := toolTestGrant(t, s, mcp, spec, ToolRule{ExpiresAt: time.Now().Add(time.Minute)})
	err = registerTool(s, "fixture", spec.Kind, 0, func(struct{}) error { return nil },
		func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
			return ToolOutput{Content: ToolTextFragments{"log sk-fixt", "ureSecret123456"}, NextCursor: secret}, errors.New("token=" + secret)
		})
	if err != nil {
		t.Fatal(err)
	}
	h := MCPHandler{Session: mcp}
	for name, args := range map[string]string{
		"termferry_resources": "{}",
		"termferry_call":      fmt.Sprintf(`{"name":"fixture","resource":%q,"arguments":{}}`, handle),
	} {
		wire, err := h.CallTool(t.Context(), name, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		assertRedacted(t, "fixtureSecret", wire)
	}
}
