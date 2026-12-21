package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"termferry/internal/model"
)

func TestToolCatalogRequiresLivePeer(t *testing.T) {
	s, _ := modelFixture(t)
	s.workspaces["ws"] = &workspace{serverID: "fixture", transferTarget: WorkspaceTransferTarget{User: "fixture"}}
	session, err := s.OpenAgentToolSession("catalog")
	if err != nil {
		t.Fatal(err)
	}
	remote := c03Grant(t, s, session, "ws", ToolDirectoryResource, "/fixture", ToolWrite|ToolShell)
	check := func(compare, sync, release bool) {
		t.Helper()
		resources, err := session.ListResources()
		if err != nil {
			t.Fatal(err)
		}
		for _, resource := range resources {
			if resource.Handle == remote {
				for name, want := range map[string]bool{"files.write": true, "files.compare": compare, "files.sync": sync, "files.release": release} {
					if slices.Contains(resource.Tools, name) != want {
						t.Fatalf("%s availability should be %v, got %v", name, want, resource.Tools)
					}
				}
				return
			}
		}
		t.Fatal("missing remote grant")
	}
	check(false, false, false)
	local := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, c03Root(t), ToolWrite|ToolShell)
	check(true, true, true)
	// Agent runs are further restricted to the selected subset of session grants.
	scope, err := s.agentScope(AgentExecute, session, []string{remote})
	if err != nil || slices.Contains(scope.resources[remote].Resource.Tools, "files.sync") {
		t.Fatalf("unselected peer in Agent scope: %v, %v", scope, err)
	}
	s.RevokeToolResource(session, local)
	check(false, false, false)
	c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, c03Root(t), 0)
	check(true, false, false)
}

// The model and desktop decisions are scripted. Both entries use the production
// file tools over loopback SSH, with independent reads of the temporary target.
func TestAgentMCPManagedFileIntegration(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("SSH file tools require Python 3")
	}
	const secret = "fixture-secret-123"
	const read = `{"path":"incident.log"}`
	const edit = `{"path":"config","content":"fixed"}`
	var step atomic.Int32
	var directory string
	s, agent, _, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := agentRequestBody(t, r)
		if strings.Contains(body, secret) {
			t.Error("secret in model request")
		}
		switch n := int(step.Add(1)); n {
		case 1:
			if strings.Contains(body, "files.write") || !strings.Contains(body, "files.read_lines") {
				t.Error("wrong read-only catalog")
			}
			agentFixtureCall(w, n, "files.read_lines", directory, read, "")
		case 2:
			if !strings.Contains(body, "timeout") {
				t.Error("missing diagnostic evidence")
			}
			agentFixtureAnswer(w, "timeout", `["E1"]`)
		case 3:
			if strings.Contains(body, "files.write") || strings.Contains(body, directory) {
				t.Error("plan exposed tools")
			}
			agentSSE(w, map[string]any{"content": `{"answer":"plan","steps":[{"action":"edit config","risk":"restart"}],"remaining":[]}`}, "stop")
			fmt.Fprint(w, "data: [DONE]\n\n")
		case 4, 5:
			agentFixtureCall(w, n, "files.write", directory, edit, "")
		case 6:
			if !strings.Contains(body, "verified") {
				t.Error("missing managed write receipt")
			}
			agentFixtureAnswer(w, "verified", `["E1"]`)
		default:
			t.Error("unexpected model request")
		}
	})
	ws := s.workspaces["ws"]
	ws.transferTarget.ServerID = ws.serverID
	ws.conn = c03SSH(t, nil, nil)
	root := c03Root(t)
	c03Write(t, root, "incident.log", "timeout\npassword="+secret+"\n", 0600)
	c03Write(t, root, "config", "original", 0600)
	directory = c03Grant(t, s, agent, "ws", ToolDirectoryResource, root, ToolWrite)
	var decisions atomic.Int32
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		n := decisions.Add(1)
		if a.Tool != "files.write" || a.Target.ResourceID != root || !strings.Contains(a.Difference, "fixed") ||
			(n <= 2 && a.Destination != "agent") || (n > 2 && a.Destination != "mcp") {
			t.Error("wrong change preview", a)
			return false
		}
		return n == 2 || n == 4
	})
	run := func(mode AgentMode, status string) {
		t.Helper()
		result, err := s.RunAgent(t.Context(), AgentInput{Mode: mode, Goal: "review fixture"}, agent, []string{directory})
		if err != nil || result.Status != status {
			t.Fatalf("%s: %+v, %v", mode, result, err)
		}
	}
	run(AgentDiagnose, "completed")
	run(AgentPlan, "completed")
	run(AgentExecute, "access_denied")
	c03File(t, root, "config", "original")
	run(AgentExecute, "completed")
	c03File(t, root, "config", "fixed")
	s.RevokeToolResource(agent, directory)
	toolTestDenied(t, agent, directory, "files.write")

	mcp, err := s.OpenMCPToolSession("fixture-client")
	if err != nil {
		t.Fatal(err)
	}
	handler := MCPHandler{Session: mcp}
	grant := func(write bool) string {
		t.Helper()
		handle, err := s.GrantMCPWorkspace(mcp, "ws", root, write)
		if err != nil {
			t.Fatal(err)
		}
		result, err := handler.CallTool(t.Context(), "termferry_resources", json.RawMessage("{}"))
		wire, _ := json.Marshal(result)
		if err != nil || strings.Contains(string(wire), "files.write") != write || strings.Contains(string(wire), "files.compare") ||
			strings.Contains(string(wire), "files.sync") || !strings.Contains(string(wire), "files.read_lines") {
			t.Fatalf("wrong MCP catalog: %s, %v", wire, err)
		}
		return handle
	}
	call := func(handle, name, args, want string) {
		t.Helper()
		raw, _ := json.Marshal(ToolRequest{Name: name, Resource: handle, Arguments: json.RawMessage(args)})
		result, err := handler.CallTool(t.Context(), "termferry_call", raw)
		if want == "denied" && errors.Is(err, ErrToolDenied) {
			return
		}
		wire, _ := json.Marshal(result)
		reply, ok := result.(map[string]any)
		if !ok || want == "denied" || err != nil || reply["isError"] != (want == "failed") || strings.Contains(string(wire), secret) ||
			(name == "files.read_lines" && !strings.Contains(string(wire), "timeout")) {
			t.Fatalf("unexpected MCP reply: %s, %v", wire, err)
		}
	}
	c03Write(t, root, "config", "original", 0600)
	ro := grant(false)
	call(ro, "files.read_lines", read, "ok")
	call(ro, "files.write", edit, "denied")
	mcp.AuditMCPRevocation(ro)
	call(ro, "files.read_lines", read, "denied")
	rw := grant(true)
	call(rw, "files.write", edit, "failed")
	c03File(t, root, "config", "original")
	call(rw, "files.write", edit, "ok")
	c03File(t, root, "config", "fixed")
	mcp.AuditMCPRevocation(rw)
	call(rw, "files.write", edit, "denied")
	if decisions.Load() != 4 {
		t.Fatalf("unexpected number of approval prompts: %d", decisions.Load())
	}

	rows, err := s.RecentAudit(100)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"agent", "mcp"} {
		approvals := map[string]model.ResultType{}
		results := map[string]model.ResultType{}
		for _, row := range rows {
			if strings.Contains(row.Detail, secret) {
				t.Fatal("secret in audit")
			}
			var detail struct{ Destination, Tool, CallID string }
			if json.Unmarshal([]byte(row.Detail), &detail) != nil || detail.Destination != entry || detail.Tool != "files.write" || detail.CallID == "" {
				continue
			}
			switch row.Action {
			case model.ActionToolApproval:
				approvals[detail.CallID] = row.Result
			case model.ActionToolResult:
				results[detail.CallID] = row.Result
			}
		}
		if len(approvals) != 2 || len(results) != 2 {
			t.Fatalf("%s missing distinct audit records: %v %v", entry, approvals, results)
		}
		for id, decision := range approvals {
			if !(decision == model.ResultDenied && results[id] == model.ResultFailure || decision == model.ResultAllowed && results[id] == model.ResultSuccess) {
				t.Fatalf("%s mismatched audit: %v %v", entry, approvals, results)
			}
		}
	}
}
