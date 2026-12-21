package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMCPSharedDispatcherApprovalAndCancellation(t *testing.T) {
	s, spec := toolTestService(t)
	agent, err := s.OpenAgentToolSession("agent")
	if err != nil {
		t.Fatal(err)
	}
	mcp, err := s.OpenMCPToolSession("mcp")
	if err != nil {
		t.Fatal(err)
	}
	h := MCPHandler{Session: mcp}
	rule := ToolRule{Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute)}
	agentHandle := toolTestGrant(t, s, agent, spec, rule)
	mcpHandle := toolTestGrant(t, s, mcp, spec, rule)
	invoke := func(ctx context.Context, name, handle string) (any, error) {
		args, _ := json.Marshal(map[string]any{"name": name, "resource": handle, "arguments": map[string]any{}})
		return h.CallTool(ctx, "termferry_call", args)
	}
	result, err := invoke(t.Context(), "workspace.info", mcpHandle)
	if err != nil {
		t.Fatal(err)
	}
	agentResult := <-toolTestStart(t, agent, agentHandle, "workspace.info").Done
	content, _ := json.Marshal(agentResult.Content)
	wire, _ := json.Marshal(result)
	if agentResult.Status != ToolSucceeded || !strings.Contains(string(wire), strings.ReplaceAll(string(content), `"`, `\"`)) {
		t.Fatalf("entry output differs: %s vs %s", wire, content)
	}
	if _, err = invoke(t.Context(), "workspace.info", agentHandle); err == nil {
		t.Fatal("cross-session grant accepted")
	}
	var writes atomic.Int32
	err = registerTool(s, "fixture.write", spec.Kind, ToolWrite, func(struct{}) error { return nil }, func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
		writes.Add(1)
		return ToolOutput{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	allowFixtureChange(t, s, "fixture.write")
	approval := make(chan struct{})
	s.SetToolApprovalHandler(func(ctx context.Context, a ToolApproval) bool {
		if a.Destination != "mcp" {
			t.Error(a)
		}
		close(approval)
		<-ctx.Done()
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan any, 1)
	go func() {
		result, err := invoke(ctx, "fixture.write", mcpHandle)
		if err != nil {
			done <- err
		} else {
			done <- result
		}
	}()
	select {
	case <-approval:
	case <-time.After(time.Second):
		t.Fatal("approval not requested")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancel failed")
	}
	if writes.Load() != 0 {
		t.Fatal("write bypassed approval")
	}
	if !mcp.AuditMCPRevocation(mcpHandle) {
		t.Fatal("revoke failed")
	}
	if _, err = invoke(t.Context(), "workspace.info", mcpHandle); err == nil {
		t.Fatal("revoked grant accepted")
	}
}
