package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/aimodel"
	"termferry/internal/sshx"
)

func agentFixture(t *testing.T, handler http.HandlerFunc) (*Service, *ToolSession, string, AIPolicy) {
	t.Helper()
	s, _ := modelFixture(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	model, err := s.SaveAIModel(aimodel.Config{Provider: "custom", Model: "fixture", BaseURL: server.URL}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	model.Tools = true
	raw, _ := json.Marshal(model)
	if err := s.settings.Set(modelPrefix+model.ID, string(raw)); err != nil {
		t.Fatal(err)
	}
	policy, err := s.GetAIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy.Daily, policy.PerTask = "10", "1"
	policy.Rates[0].Input, policy.Rates[0].Output = "1", "1"
	for i := range policy.Routes {
		policy.Routes[i].Primary = model.ID
	}
	if err := s.SaveAIPolicy(policy); err != nil {
		t.Fatal(err)
	}
	s.workspaces["ws"] = &workspace{serverID: "fixture-server", transferTarget: WorkspaceTransferTarget{User: "fixture"}}
	session, err := s.OpenAgentToolSession("fixture")
	if err != nil {
		t.Fatal(err)
	}
	spec := ToolResourceSpec{WorkspaceID: "ws", ServerID: "fixture-server", Account: "fixture", Kind: ToolWorkspaceResource, ResourceID: "ws"}
	handle := toolTestGrant(t, s, session, spec, ToolRule{
		Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute),
	})
	return s, session, handle, policy
}

func agentSSE(w http.ResponseWriter, delta any, finish string) {
	data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}})
	fmt.Fprintf(w, "data: %s\n\n", data)
}

func agentFixtureCall(w http.ResponseWriter, seq int, name, handle, args, verify string) {
	call := agentAction{
		Name: name, Resource: handle, Arguments: json.RawMessage(args), Verify: verify,
		Remaining: []string{"verify the fixture and explain what remains"},
	}
	data, _ := json.Marshal(call)
	// Split arguments across stream frames. Dispatch must wait for the terminator.
	middle := len(data) / 2
	agentSSE(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": fmt.Sprintf("fixture-%d", seq),
		"function": map[string]any{"name": "run_tool", "arguments": string(data[:middle])},
	}}}, "")
	agentSSE(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "function": map[string]any{"arguments": string(data[middle:])},
	}}}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func agentFixtureAnswer(w http.ResponseWriter, answer, cites string) {
	agentSSE(w, map[string]any{"content": fmt.Sprintf(`{"answer":%q,"evidence":%s,"remaining":[]}`, answer, cites)}, "stop")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func agentRequestBody(t *testing.T, r *http.Request) (string, []struct {
	Role    string
	Content string
}) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	var req struct {
		Messages []struct {
			Role    string
			Content string
		}
	}
	if err != nil || json.Unmarshal(body, &req) != nil {
		t.Error("invalid request JSON")
	}
	return string(body), req.Messages
}

func TestAgentModeIsolationAndVerification(t *testing.T) {
	var step atomic.Int32
	var writes atomic.Int32
	var handle string
	dir := t.TempDir()
	for name, value := range map[string]string{"original": "before", "other": "applied"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const change = `{"file":"original"}`
	const differentFile = `{"file":"other"}`
	s, session, granted, policy := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, messages := agentRequestBody(t, r)
		if step.Load() == 5 && strings.Contains(body, `"model":"fixture"`) {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		switch step.Add(1) {
		case 1:
			if strings.Contains(body, `"tools":`) || strings.Contains(body, handle) || len(messages) != 2 ||
				messages[1].Content != `{"goal":"inspect","selected":"just this selection"}` {
				t.Error("Ask request contained more than the goal and selection")
			}
			agentSSE(w, map[string]any{"content": "selection explanation"}, "stop")
			fmt.Fprint(w, "data: [DONE]\n\n")
		case 2:
			if strings.Contains(body, `"tools":`) || strings.Contains(body, handle) {
				t.Error("Plan received tooling or a grant")
			}
			agentSSE(w, map[string]any{"content": `{"answer":"plan","steps":[{"action":"edit fixture","risk":"fixture mismatch"}],"remaining":[]}`}, "stop")
			fmt.Fprint(w, "data: [DONE]\n\n")
		case 3:
			if strings.Contains(body, "fixture.write") || !strings.Contains(body, "fixture.observe") {
				t.Error("Diagnose catalog must be read-only")
			}
			agentFixtureCall(w, 3, "fixture.write", handle, change, "")
		case 4:
			agentFixtureCall(w, 4, "fixture.write", handle, change, "")
		case 5:
			if !strings.Contains(body, `"tool_call_id":"fixture-4"`) {
				t.Error("write result lacked its native tool-call ID")
			}
			agentFixtureCall(w, 5, "fixture.observe", handle, differentFile, "E1")
		case 6:
			var prompt struct {
				VerificationPending *agentPendingVerification
				Evidence            []AgentEvidence
			}
			if !strings.Contains(body, `"model":"backup-fixture"`) || len(messages) != 2 ||
				json.Unmarshal([]byte(messages[1].Content), &prompt) != nil {
				t.Errorf("backup should receive the prompt without primary model tool messages")
			}
			pending := prompt.VerificationPending
			if pending == nil || pending.EvidenceID != "E1" || pending.Tool != "fixture.observe" ||
				pending.Resource != handle || string(pending.ChangeArgs) != change {
				t.Error("backup lost the original change to verify")
			}
			if len(prompt.Evidence) != 2 || prompt.Evidence[1].Error != "只读观测未确认预期状态" {
				t.Error("backup lost the failed observation")
			}
			agentFixtureCall(w, 6, "fixture.observe", handle, change, "E1")
		case 7:
			agentFixtureAnswer(w, "observed fixture state", `["E1","E2","E3"]`)
		case 8:
			if strings.Contains(body, handle) || strings.Contains(body, "observed fixture state") {
				t.Error("mode switch inherited a tool or previous result")
			}
			agentFixtureCall(w, 8, "fixture.write", handle, change, "")
		case 9:
			agentFixtureCall(w, 9, "fixture.write", handle, change, "")
		case 10:
			agentFixtureAnswer(w, "unverified write", `["E1"]`)
		case 11:
			agentFixtureCall(w, 11, "fixture.write", handle, change, "")
		case 12:
			agentFixtureCall(w, 12, "fixture.observe", handle, change, "E1")
		case 13:
			agentFixtureAnswer(w, "omitted verification citation", `["E1"]`)
		default:
			t.Error("unexpected turn")
		}
	})
	handle = granted
	primary, err := s.readModel(policy.route("complex").Primary)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := s.SaveAIModel(aimodel.Config{Provider: primary.Provider, Model: "backup-fixture", BaseURL: primary.BaseURL}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	backup.Tools = true
	raw, _ := json.Marshal(backup)
	if err := s.settings.Set(modelPrefix+backup.ID, string(raw)); err != nil {
		t.Fatal(err)
	}
	policy.Rates = append(policy.Rates, AIRate{ID: backup.ID, Fingerprint: modelFingerprint(backup), Input: "1", Output: "1"})
	for i := range policy.Routes {
		if policy.Routes[i].Purpose == "complex" {
			policy.Routes[i].Backup = backup.ID
		}
	}
	if err := s.SaveAIPolicy(policy); err != nil {
		t.Fatal(err)
	}
	s.workspaces["ws"].conn = diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		var err error
		switch command {
		case "write original":
			err = os.WriteFile(filepath.Join(dir, "original"), []byte("applied"), 0600)
		case "read original", "read other":
			name := strings.TrimPrefix(command, "read ")
			var data []byte
			data, err = os.ReadFile(filepath.Join(dir, name))
			if err == nil {
				_, err = channel.Write(data)
			}
		default:
			return 1
		}
		if err != nil {
			return 1
		}
		return 0
	})
	// The SSH fixture handles only the fixed operations above against temporary files.
	runFixture := func(target ToolTarget, command string) (ToolOutput, error) {
		output, exitCode, err := sshx.RunOn(target.workspace.conn, command)
		if err == nil && exitCode != 0 {
			err = fmt.Errorf("fixture returned exit code %d", exitCode)
		}
		return ToolOutput{Content: output}, err
	}
	type fixtureFile struct {
		File string `json:"file"`
	}
	if err := registerTool(s, "fixture.observe", ToolWorkspaceResource, 0,
		func(in fixtureFile) error {
			if in.File != "original" && in.File != "other" {
				return ErrToolArguments
			}
			return nil
		},
		func(_ context.Context, target ToolTarget, in fixtureFile) (ToolOutput, error) {
			return runFixture(target, "read "+in.File)
		}); err != nil {
		t.Fatal(err)
	}
	if err := registerTool(s, "fixture.write", ToolWorkspaceResource, ToolWrite,
		func(in fixtureFile) error {
			if in.File != "original" {
				return ErrToolArguments
			}
			return nil
		},
		func(_ context.Context, target ToolTarget, in fixtureFile) (ToolOutput, error) {
			output, err := runFixture(target, "write "+in.File)
			if err == nil {
				writes.Add(1)
			}
			return output, err
		}, toolVerification{name: "fixture.observe", matches: func(changeArgs, observationArgs json.RawMessage, value any) bool {
			var change, observation fixtureFile
			return json.Unmarshal(changeArgs, &change) == nil && json.Unmarshal(observationArgs, &observation) == nil &&
				change.File == observation.File && value == "applied"
		}}); err != nil {
		t.Fatal(err)
	}
	allowFixtureChange(t, s, "fixture.write")
	for _, tc := range []struct {
		mode   AgentMode
		status string
		writes int32
	}{
		{AgentAsk, "completed", 0},
		{AgentPlan, "completed", 0},
		{AgentDiagnose, "invalid_tool", 0},
		{AgentExecute, "completed", 1},
		{AgentAsk, "invalid_tool", 1},
		{AgentExecute, "verification_required", 2},
		{AgentExecute, "invalid_response", 3},
	} {
		result, err := s.RunAgent(t.Context(), AgentInput{Mode: tc.mode, Goal: "inspect", Selected: "just this selection"}, session, []string{handle})
		if err != nil || result.Status != tc.status || writes.Load() != tc.writes {
			t.Fatalf("%s: status=%s reason=%s writes=%d err=%v", tc.mode, result.Status, result.Reason, writes.Load(), err)
		}
		want := "before"
		if tc.writes > 0 {
			want = "applied"
		}
		if data, err := os.ReadFile(filepath.Join(dir, "original")); err != nil || string(data) != want {
			t.Fatalf("%s file contents: got %q, want %q (err: %v)", tc.mode, data, want, err)
		}
		if tc.mode == AgentPlan && (len(result.Steps) != 1 || result.Steps[0].Risk != "fixture mismatch") {
			t.Fatal("expected editable steps and risks")
		}
		if tc.mode == AgentExecute && tc.status == "completed" &&
			(result.Fallback != "rate_limit" || len(result.Evidence) != 3 || result.Evidence[1].Status != ToolFailed || result.Evidence[1].Verifies != "" ||
				result.Evidence[2].Verifies != "E1" || !reflect.DeepEqual(result.Citations, []string{"E1", "E2", "E3"})) {
			t.Fatalf("unverified action: %+v", result)
		}
		if tc.status == "verification_required" && (len(result.Remaining) != 2 || result.Remaining[1] != "复核操作 E1 的实际结果") {
			t.Fatalf("missing unfinished verification: %+v", result)
		}
	}
}

func TestAgentFailureRecoveryAndCompaction(t *testing.T) {
	var step atomic.Int32
	var handle string
	bulk := strings.Repeat("a", 4000) + "OLDER_EVIDENCE_TAIL"
	s, session, granted, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, messages := agentRequestBody(t, r)
		var prompt struct {
			Goal      string
			Remaining []string
			Evidence  []AgentEvidence
		}
		if len(messages) < 2 || json.Unmarshal([]byte(messages[1].Content), &prompt) != nil || prompt.Goal != "diagnose fixture" {
			t.Error("lost objective")
		}
		switch step.Add(1) {
		case 1:
			agentFixtureCall(w, 1, "fixture.read", handle, `{"attempt":1}`, "")
		case 2:
			if len(prompt.Evidence) != 1 || prompt.Evidence[0].Status != ToolFailed ||
				!strings.Contains(body, `"tool_call_id":"fixture-1"`) || !strings.Contains(body, "temporary test failure") {
				t.Error("lost failed result or native tool association")
			}
			agentFixtureCall(w, 2, "fixture.read", handle, `{"attempt":2}`, "")
		case 3:
			agentFixtureCall(w, 3, "fixture.read", handle, `{"attempt":3}`, "")
		case 4:
			if strings.Contains(body, "OLDER_EVIDENCE_TAIL") || len(prompt.Evidence) != 3 ||
				prompt.Evidence[1].ID != "E2" || prompt.Evidence[1].Source.ResourceID != "ws" ||
				prompt.Evidence[1].Status != ToolSucceeded || !prompt.Evidence[1].Truncated || prompt.Evidence[1].Cursor != "next-page" ||
				len(prompt.Remaining) != 1 || prompt.Remaining[0] != "verify the fixture and explain what remains" {
				t.Error("compaction lost the evidence index or pending work")
			}
			if len(prompt.Evidence) == 3 {
				args, _ := json.Marshal(map[string]string{"cursor": prompt.Evidence[1].Cursor})
				agentFixtureCall(w, 4, "fixture.read", handle, string(args), "")
			}
		case 5:
			if !strings.Contains(body, "resumed earlier read") {
				t.Error("the compacted cursor did not resume the earlier read")
			}
			agentFixtureAnswer(w, "recovered after failed read", `["E1","E2","E3","E4"]`)
		default:
			t.Error("unexpected turn")
		}
	})
	handle = granted
	type read struct {
		Attempt int    `json:"attempt"`
		Cursor  string `json:"cursor"`
	}
	if err := registerTool(s, "fixture.read", ToolWorkspaceResource, 0, func(read) error { return nil },
		func(_ context.Context, _ ToolTarget, in read) (ToolOutput, error) {
			switch in.Attempt {
			case 1:
				return ToolOutput{Retryable: true}, errors.New("temporary test failure")
			case 2:
				return ToolOutput{Content: bulk, NextCursor: "next-page"}, nil
			case 3:
				return ToolOutput{Content: "confirmed"}, nil
			default:
				if in.Cursor != "next-page" {
					return ToolOutput{}, ErrToolArguments
				}
				return ToolOutput{Content: "resumed earlier read"}, nil
			}
		}); err != nil {
		t.Fatal(err)
	}
	result, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Goal: "diagnose fixture"}, session, []string{handle})
	if err != nil || result.Status != "completed" || len(result.Evidence) != 4 ||
		!strings.Contains(result.Evidence[1].Content, "OLDER_EVIDENCE_TAIL") || len(result.Citations) != 4 {
		t.Fatalf("recovery failed: status=%s reason=%s citations=%v err=%v", result.Status, result.Reason, result.Citations, err)
	}
}

func TestAgentStopsWithoutDispatchingInvalidOrRepeatedCalls(t *testing.T) {
	for _, tc := range []struct {
		scenario, status string
		calls            int
	}{
		{"repeated", "repeated_tool", 1}, {"invalid", "invalid_tool", 0},
		{"truncated", "model_error", 0}, {"no-finish", "invalid_tool", 0},
		{"step limit", "step_limit", 0}, {"budget", "budget_exhausted", 0},
		{"cancel", "canceled", 0}, {"timeout", "timeout", 0}, {"tool timeout", "timeout", 1},
		{"revoked", "access_denied", 0}, {"fake evidence", "invalid_response", 1},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var requests, calls atomic.Int32
			var handle string
			var revoke func()
			s, session, granted, policy := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				n := int(requests.Add(1))
				switch tc.scenario {
				case "invalid":
					agentFixtureCall(w, 1, "fixture.read", "made-up-handle", "{}", "")
				case "truncated", "no-finish":
					args, _ := json.Marshal(agentAction{Name: "fixture.read", Resource: handle, Arguments: json.RawMessage("{}")})
					agentSSE(w, map[string]any{"tool_calls": []any{map[string]any{
						"id": "partial", "function": map[string]any{"name": "run_tool", "arguments": string(args)},
					}}}, "")
					if tc.scenario == "no-finish" {
						fmt.Fprint(w, "data: [DONE]\n\n")
					}
				case "timeout", "cancel":
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					if tc.scenario == "cancel" {
						cancel()
					}
					<-r.Context().Done()
				case "revoked":
					revoke()
					agentFixtureCall(w, 1, "fixture.read", handle, "{}", "")
				case "fake evidence":
					if n == 2 {
						agentFixtureAnswer(w, "fabricated", `["E42"]`)
						return
					}
					fallthrough
				default:
					agentFixtureCall(w, n, "fixture.read", handle, " { } ", "")
				}
			})
			handle = granted
			revoke = func() { s.RevokeToolResource(session, handle) }
			if err := registerTool(s, "fixture.read", ToolWorkspaceResource, 0, func(struct{}) error { return nil },
				func(ctx context.Context, _ ToolTarget, _ struct{}) (ToolOutput, error) {
					calls.Add(1)
					if tc.scenario == "tool timeout" {
						<-ctx.Done()
						return ToolOutput{}, ctx.Err()
					}
					return ToolOutput{Content: "fixture"}, nil
				}); err != nil {
				t.Fatal(err)
			}
			input := AgentInput{Mode: AgentDiagnose, Goal: "unresolved objective"}
			if tc.scenario == "step limit" {
				input.MaxTurns = 1
			}
			if tc.scenario == "budget" {
				policy.PerTask = "0.000001"
				if err := s.SaveAIPolicy(policy); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.runAgent(ctx, input, session, []string{handle}, agentLimits{5 * time.Second, 250 * time.Millisecond, 75 * time.Millisecond})
			if err != nil || result.Status != tc.status || len(result.Remaining) == 0 || result.Reason == "" || int(calls.Load()) != tc.calls {
				t.Fatalf("status=%s reason=%s calls=%d remaining=%v err=%v", result.Status, result.Reason, calls.Load(), result.Remaining, err)
			}
			if tc.scenario == "budget" && requests.Load() != 0 {
				t.Fatal("budget stop reached the model")
			}
			if tc.scenario == "step limit" && !reflect.DeepEqual(result.Remaining, []string{"verify the fixture and explain what remains"}) {
				t.Fatalf("step limit lost pending work: %v", result.Remaining)
			}
		})
	}
}
