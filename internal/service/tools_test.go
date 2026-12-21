package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func toolTestService(t *testing.T) (*Service, ToolResourceSpec) {
	t.Helper()
	s := &Service{workspaces: map[string]*workspace{
		"ws":       {serverID: "server", connected: time.Now(), transferTarget: WorkspaceTransferTarget{User: "alice", Alias: "fixture"}},
		"other-ws": {serverID: "other", transferTarget: WorkspaceTransferTarget{User: "bob"}},
	}}
	if err := s.registerWorkspaceTool(); err != nil {
		t.Fatal(err)
	}
	return s, ToolResourceSpec{WorkspaceID: "ws", ServerID: "server", Account: "alice", Kind: ToolWorkspaceResource, ResourceID: "ws"}
}

func toolTestGrant(t *testing.T, s *Service, session *ToolSession, spec ToolResourceSpec, rule ToolRule) string {
	t.Helper()
	handle, err := s.GrantToolResource(session, spec, rule)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func toolTestStart(t *testing.T, session *ToolSession, handle, name string) ToolCall {
	t.Helper()
	call, err := session.Start(t.Context(), ToolRequest{Name: name, Resource: handle, Arguments: json.RawMessage("{}")})
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func toolTestDenied(t *testing.T, session *ToolSession, handle, name string) {
	t.Helper()
	_, err := session.Start(t.Context(), ToolRequest{Name: name, Resource: handle, Arguments: json.RawMessage("{}")})
	if !errors.Is(err, ErrToolDenied) {
		t.Fatalf("%s: got %v, want access denied", name, err)
	}
}

func TestToolPermissionModesAndIntersection(t *testing.T) {
	s, spec := toolTestService(t)
	var executions atomic.Int32
	for name, need := range map[string]ToolPermission{
		"propose": ToolPropose, "write": ToolWrite, "shell": ToolShell,
		"elevate": ToolElevate, "elevated-write": ToolWrite | ToolElevate,
	} {
		err := registerTool(s, name, spec.Kind, need, func(struct{}) error { return nil },
			func(_ context.Context, target ToolTarget, _ struct{}) (ToolOutput, error) {
				executions.Add(1)
				if target.workspace != s.workspaces[spec.WorkspaceID] || target.ServerID != spec.ServerID || target.Account != spec.Account {
					return ToolOutput{}, errors.New("wrong execution target")
				}
				return ToolOutput{}, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if need&(ToolWrite|ToolShell|ToolElevate) != 0 {
			allowFixtureChange(t, s, name)
		}
	}

	session, err := s.OpenAgentToolSession("local")
	if err != nil {
		t.Fatal(err)
	}
	if visible, err := session.ListResources(); err != nil || len(visible) != 0 {
		t.Fatalf("default visibility: %+v, %v", visible, err)
	}
	expires := time.Now().Add(time.Minute)
	cases := []struct {
		mode        ToolMode
		permissions ToolPermission
		tools       []string
	}{
		{ToolReadOnly, 0, []string{"workspace.info"}},
		{ToolReadOnly, toolPermissions, []string{"workspace.info"}},
		{ToolCollaborative, toolPermissions, []string{"propose", "workspace.info"}},
		{ToolAutonomous, 0, []string{"workspace.info"}},
		{ToolAutonomous, ToolShell, []string{"shell", "workspace.info"}},
		{ToolAutonomous, ToolElevate, []string{"elevate", "workspace.info"}},
		{ToolAutonomous, ToolWrite, []string{"workspace.info", "write"}},
		{ToolAutonomous, ToolWrite | ToolElevate, []string{"elevate", "elevated-write", "workspace.info", "write"}},
	}
	for _, tc := range cases {
		handle := toolTestGrant(t, s, session, spec, ToolRule{Mode: tc.mode, Permissions: tc.permissions, ExpiresAt: expires})
		visible, err := session.ListResources()
		if err != nil || len(visible) != 1 {
			t.Fatalf("expected just the granted resource, got %+v, %v", visible, err)
		}
		resource := visible[0]
		if resource.Handle != handle || resource.ServerID != spec.ServerID || resource.Account != spec.Account ||
			resource.ResourceID != spec.ResourceID || !reflect.DeepEqual(resource.Tools, tc.tools) {
			t.Fatalf("incorrect resource or tools for mode %v and permissions %v: %+v", tc.mode, tc.permissions, resource)
		}
		for name := range s.tools.registry {
			if !slices.Contains(tc.tools, name) {
				before := executions.Load()
				toolTestDenied(t, session, handle, name)
				if executions.Load() != before {
					t.Fatal("denied tool ran")
				}
				continue
			}
			if result := <-toolTestStart(t, session, handle, name).Done; result.Status != ToolSucceeded {
				t.Fatalf("%s failed: %+v", name, result)
			}
		}
		if !s.RevokeToolResource(session, handle) {
			t.Fatal("revoke failed")
		}
	}

	// Conflicting rules cannot widen access in either insertion order.
	for _, permissions := range [][2]ToolPermission{{ToolWrite | ToolShell, ToolWrite | ToolElevate}, {ToolWrite | ToolElevate, ToolWrite | ToolShell}} {
		handle := toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: permissions[0], ExpiresAt: expires})
		if duplicate := toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: permissions[1], ExpiresAt: expires}); duplicate != handle {
			t.Fatal("conflicting rule created a second way to access the resource")
		}
		toolTestDenied(t, session, handle, "shell")
		toolTestDenied(t, session, handle, "elevate")
		if result := <-toolTestStart(t, session, handle, "write").Done; result.Status != ToolSucceeded {
			t.Fatalf("intersection dropped the common permission: %+v", result)
		}
		s.RevokeToolResource(session, handle)
	}
}

func TestToolEntryValidationAndIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, spec := toolTestService(t)
		agent, err := s.OpenAgentToolSession("same-client-name")
		if err != nil {
			t.Fatal(err)
		}
		mcp, err := s.OpenMCPToolSession("same-client-name")
		if err != nil {
			t.Fatal(err)
		}
		secondAgent, err := s.OpenAgentToolSession("same-client-name")
		if err != nil {
			t.Fatal(err)
		}

		type params struct {
			Limit int `json:"limit"`
		}
		var executions atomic.Int32
		err = registerTool(s, "read", spec.Kind, 0, func(in params) error {
			if in.Limit < 1 || in.Limit > 10 {
				return fmt.Errorf("limit out of range")
			}
			return nil
		}, func(_ context.Context, target ToolTarget, in params) (ToolOutput, error) {
			executions.Add(1)
			return ToolOutput{Content: in.Limit}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		expiry := time.Now().Add(time.Minute)
		for _, session := range []*ToolSession{agent, mcp, secondAgent} {
			toolTestDenied(t, session, "ws", "workspace.info")
		}

		handles := []string{
			toolTestGrant(t, s, agent, spec, ToolRule{ExpiresAt: expiry}),
			toolTestGrant(t, s, mcp, spec, ToolRule{ExpiresAt: expiry}),
		}
		for i, session := range []*ToolSession{agent, mcp} {
			handle := handles[i]
			for _, forged := range []string{handles[1-i], "ws", "other-ws", "pretend-resource"} {
				toolTestDenied(t, session, forged, "workspace.info")
			}
			toolTestDenied(t, session, handle, "grant")
			for _, bad := range []string{
				"", "null", "[]", `{"limit":0}`, `{"limit":"1"}`, `{"limit":1}{}`,
				`{"limit":1,"serverId":"other","account":"bob","mode":"autonomous"}`,
			} {
				_, err := session.Start(t.Context(), ToolRequest{Name: "read", Resource: handle, Arguments: json.RawMessage(bad)})
				if !errors.Is(err, ErrToolArguments) {
					t.Fatalf("invalid %q returned %v", bad, err)
				}
			}
			call, err := session.Start(t.Context(), ToolRequest{Name: "read", Resource: handle, Arguments: json.RawMessage(`{"limit":2}`)})
			if err != nil {
				t.Fatal(err)
			}
			result := <-call.Done
			if result.Status != ToolSucceeded || result.Source.Handle != handle || result.Content != 2 {
				t.Fatalf("unexpected read result %+v", result)
			}
		}
		toolTestDenied(t, secondAgent, handles[0], "workspace.info")
		for _, forged := range []ToolResourceSpec{
			{WorkspaceID: "ws", ServerID: "other", Account: "alice", Kind: spec.Kind, ResourceID: "ws"},
			{WorkspaceID: "ws", ServerID: "server", Account: "bob", Kind: spec.Kind, ResourceID: "ws"},
			{WorkspaceID: "ws", ServerID: "server", Account: "alice", Kind: spec.Kind, ResourceID: "other-ws"},
			{WorkspaceID: "ws", ServerID: "server", Account: "alice", Kind: "unresolved", ResourceID: "ws"},
		} {
			if _, err := s.GrantToolResource(agent, forged, ToolRule{ExpiresAt: expiry}); !errors.Is(err, ErrToolDenied) {
				t.Fatalf("forged scope accepted: %+v, %v", forged, err)
			}
		}
		time.Sleep(time.Minute)
		for i, session := range []*ToolSession{agent, mcp} {
			toolTestDenied(t, session, handles[i], "workspace.info")
			if visible, err := session.ListResources(); err != nil || len(visible) != 0 {
				t.Fatalf("expired resources were listed: %+v, %v", visible, err)
			}
		}
		if executions.Load() != 2 {
			t.Fatalf("expected exactly one authorized execution per entry, got %d", executions.Load())
		}
	})
}

func TestToolRevocationAndCancellation(t *testing.T) {
	s, spec := toolTestService(t)
	agent, err := s.OpenAgentToolSession("local")
	if err != nil {
		t.Fatal(err)
	}
	mcp, err := s.OpenMCPToolSession("external")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	validating := make(chan struct{})
	continueValidation := make(chan struct{})
	var effects atomic.Int32
	err = registerTool(s, "blocked-validation", spec.Kind, 0, func(struct{}) error {
		close(validating)
		<-continueValidation
		return nil
	}, func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
		effects.Add(1)
		return ToolOutput{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = registerTool(s, "wait", spec.Kind, 0, func(struct{}) error { return nil },
		func(ctx context.Context, _ ToolTarget, _ struct{}) (ToolOutput, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return ToolOutput{Content: "discarded"}, ctx.Err()
		})
	if err != nil {
		t.Fatal(err)
	}

	rule := ToolRule{ExpiresAt: time.Now().Add(time.Minute)}
	handle := toolTestGrant(t, s, agent, spec, rule)
	running := toolTestStart(t, agent, handle, "wait")
	<-entered
	if mcp.Cancel(running.ID) {
		t.Error("another entry canceled the Agent call")
	}
	validated := make(chan error, 1)
	go func() {
		_, err := agent.Start(t.Context(), ToolRequest{Name: "blocked-validation", Resource: handle, Arguments: json.RawMessage("{}")})
		validated <- err
	}()
	<-validating
	if !s.RevokeToolResource(agent, handle) {
		t.Error("revoke failed")
	}
	close(continueValidation)
	if err := <-validated; !errors.Is(err, ErrToolDenied) || effects.Load() != 0 {
		t.Fatalf("revocation allowed the validating call to execute: %v", err)
	}
	if result := <-running.Done; result.Status != ToolCanceled || !errors.Is(result.Err, context.Canceled) || result.Content != nil {
		t.Fatalf("unexpected revoked result: %+v", result)
	}
	replacement := toolTestGrant(t, s, agent, spec, rule)
	toolTestDenied(t, agent, handle, "workspace.info")
	running = toolTestStart(t, agent, replacement, "wait")
	<-entered
	if !agent.Cancel(running.ID) {
		t.Error("own cancellation failed")
	}
	if result := <-running.Done; result.Status != ToolCanceled {
		t.Fatalf("unexpected canceled result: %+v", result)
	}
	running = toolTestStart(t, agent, replacement, "wait")
	<-entered
	if err := s.CloseWorkspace(spec.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if result := <-running.Done; result.Status != ToolCanceled {
		t.Fatalf("workspace close did not cancel call: %+v", result)
	}
	s.wsMu.Lock()
	s.workspaces[spec.WorkspaceID] = &workspace{serverID: spec.ServerID, transferTarget: WorkspaceTransferTarget{User: spec.Account}}
	s.wsMu.Unlock()
	toolTestDenied(t, agent, replacement, "workspace.info")
	s.CloseToolSession(agent)
	if _, err := agent.ListResources(); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("closed session still active: %v", err)
	}
}
