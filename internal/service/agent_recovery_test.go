package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAgentUpdateIncludesCurrentToolAndResource(t *testing.T) {
	var calls atomic.Int32
	var handle string
	s, session, granted, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			agentFixtureCall(w, 1, "fixture.read", handle, `{}`, "")
		case 2:
			agentFixtureAnswer(w, "read complete", `["E1"]`)
		default:
			t.Error("unexpected model request")
		}
	})
	handle = granted
	if err := registerTool(s, "fixture.read", ToolWorkspaceResource, 0,
		func(map[string]any) error { return nil },
		func(context.Context, ToolTarget, map[string]any) (ToolOutput, error) {
			return ToolOutput{Content: "fixture"}, nil
		}); err != nil {
		t.Fatal(err)
	}
	updates := []AgentUpdate{}
	result, err := s.runAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Goal: "inspect"}, session, []string{handle},
		agentLimits{5 * time.Second, 250 * time.Millisecond, 75 * time.Millisecond}, func(update AgentUpdate) {
			updates = append(updates, update)
		})
	if err != nil || result.Status != "completed" {
		t.Fatalf("status=%s err=%v", result.Status, err)
	}
	found := false
	for _, update := range updates {
		if update.Phase == "reading" && update.Tool == "fixture.read" && update.Resource == handle {
			found = true
		}
	}
	if !found {
		t.Fatalf("tool/resource missing from updates: %+v", updates)
	}
}

func TestAgentOllamaEmptyRecovery(t *testing.T) {
	for _, tc := range []struct {
		scenario, status string
		requests         int32
	}{
		{"corrected", "completed", 2}, {"empty again", "invalid_response", 2},
		{"one turn", "invalid_response", 1}, {"execute", "invalid_response", 1},
		{"malformed tool", "invalid_tool", 1}, {"truncated", "model_error", 1},
		{"budget", "budget_exhausted", 1}, {"cancel", "canceled", 1},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			var requests atomic.Int32
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, _, _, policy := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := agentRequestBody(t, r)
				n := requests.Add(1)
				if r.URL.Path != "/api/chat" || n == 2 && !strings.Contains(body, "last response was empty") {
					t.Error("missing Ollama request or correction")
				}
				switch tc.scenario {
				case "cancel":
					cancel()
					return
				case "truncated":
					fmt.Fprintln(w, `{"message":{"content":""},"done":false}`)
					return
				case "malformed tool":
					fmt.Fprintln(w, `{"message":{"tool_calls":[{}]},"done":true}`)
					return
				case "corrected":
					if n == 2 {
						fmt.Fprintln(w, `{"message":{"content":"recovered"},"done":true,"prompt_eval_count":19,"eval_count":3}`)
						return
					}
				}
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":" "},"done":true,"done_reason":"stop","prompt_eval_count":762,"eval_count":31}`)
			})
			cfg, err := s.readModel(policy.Rates[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Provider, cfg.Model = "ollama", "qwen2.5:1.5b"
			raw, _ := json.Marshal(cfg)
			if err := s.settings.Set(modelPrefix+cfg.ID, string(raw)); err != nil {
				t.Fatal(err)
			}
			policy.Rates[0].Fingerprint = modelFingerprint(cfg)
			if tc.scenario == "budget" {
				// Enough for the initial request, insufficient for a second hold.
				policy.PerTask = "0.0019"
			}
			if err := s.SaveAIPolicy(policy); err != nil {
				t.Fatal(err)
			}
			in := AgentInput{Mode: AgentAsk, Goal: "fixture"}
			if tc.scenario == "one turn" {
				in.MaxTurns = 1
			}
			if tc.scenario == "execute" {
				in.Mode = AgentExecute
			}
			got, err := s.RunAgent(ctx, in, nil, nil)
			if err != nil || got.Status != tc.status || requests.Load() != tc.requests {
				t.Fatalf("status=%s reason=%s requests=%d err=%v", got.Status, got.Reason, requests.Load(), err)
			}
			if tc.scenario == "corrected" {
				rows, err := s.AIUsage()
				if err != nil || len(rows) != 2 || rows[1].Task != got.TaskID || rows[1].Measured.Input != 781 ||
					rows[1].Measured.Output != 34 || rows[1].Reserved.Input != 0 || got.Turns != 2 || got.Answer != "recovered" {
					t.Fatalf("result=%+v usage=%+v err=%v", got, rows, err)
				}
			}
		})
	}
}

func TestAgentReadCorrectionAndFailureReplay(t *testing.T) {
	for _, tc := range []struct {
		scenario, status string
		requests, reads  int32
	}{
		{"corrected", "completed", 3, 1}, {"invalid again", "invalid_tool", 2, 0},
		{"string arguments", "completed", 3, 1}, {"multiple calls", "invalid_tool", 1, 0},
		{"empty after invalid", "invalid_response", 2, 0}, {"failed read", "repeated_tool", 3, 1},
		{"timeout after read", "timeout", 2, 1},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			var requests, reads atomic.Int32
			var handle string
			s, session, granted, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := agentRequestBody(t, r)
				n := int(requests.Add(1))
				if strings.Contains(body, "reject-me") {
					t.Error("replayed rejected input")
				}
				switch tc.scenario {
				case "multiple calls":
					// Two malformed calls without indices must not be stitched
					// together into one otherwise valid read.
					args, _ := json.Marshal(agentAction{Name: "database.slow_queries", Resource: handle, Arguments: json.RawMessage("{}")})
					agentSSE(w, map[string]any{"tool_calls": []any{
						map[string]any{"id": "one", "function": map[string]any{"name": "run_tool"}},
						map[string]any{"function": map[string]any{"arguments": string(args)}},
					}}, "tool_calls")
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				case "failed read":
					if n == 2 {
						agentSSE(w, map[string]string{"content": ""}, "stop")
						fmt.Fprint(w, "data: [DONE]\n\n")
						return
					}
					if n == 3 && !strings.Contains(body, "observation failed") {
						t.Error("lost failure evidence")
					}
				case "timeout after read":
					if n == 2 {
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
						<-r.Context().Done()
						return
					}
				default:
					if n == 2 && (!strings.Contains(body, "Invalid run_tool arguments") || !strings.Contains(body, "includeActive")) {
						t.Error("missing parameter guidance")
					}
					if tc.scenario == "string arguments" && n == 1 {
						agentFixtureCall(w, n, "database.slow_queries", handle, `"reject-me"`, "")
						return
					}
					if n == 1 || tc.scenario == "invalid again" {
						agentFixtureCall(w, n, "database.slow_queries", handle, `{"includeActive":"reject-me"}`, "")
						return
					}
					if tc.scenario == "empty after invalid" {
						fmt.Fprint(w, "data: [DONE]\n\n")
						return
					}
					if n == 3 {
						agentFixtureAnswer(w, "wait", `["E1"]`)
						return
					}
				}
				agentFixtureCall(w, n, "database.slow_queries", handle, `{"includeActive":true}`, "")
			})
			handle = granted
			// Use a typed read on the workspace fixture without opening a database.
			delete(s.tools.registry, "database.slow_queries")
			if err := registerTool(s, "database.slow_queries", ToolWorkspaceResource, 0, func(toolDatabaseSlowQueries) error { return nil },
				func(context.Context, ToolTarget, toolDatabaseSlowQueries) (ToolOutput, error) {
					reads.Add(1)
					if tc.scenario == "failed read" {
						return ToolOutput{Retryable: true}, errors.New("observation failed")
					}
					return ToolOutput{Content: "wait"}, nil
				}); err != nil {
				t.Fatal(err)
			}
			got, err := s.runAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Goal: "inspect"}, session, []string{handle},
				agentLimits{5 * time.Second, 500 * time.Millisecond, time.Second})
			if err != nil || got.Status != tc.status || requests.Load() != tc.requests || reads.Load() != tc.reads || len(got.Evidence) != int(tc.reads) {
				t.Fatalf("result=%+v requests=%d reads=%d err=%v", got, requests.Load(), reads.Load(), err)
			}
		})
	}
}

func TestAgentUnknownWriteReconcilesBeforeModel(t *testing.T) {
	var requests, writes, checks, approvals atomic.Int32
	var handle string
	s, session, granted, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		n := int(requests.Add(1))
		body, _ := agentRequestBody(t, r)
		if n > 1 && (checks.Load() != 2 || !strings.Contains(body, "confirmed by observation")) {
			t.Error("model resumed before successful reconciliation")
		}
		agentFixtureCall(w, n, "fixture.mutate", handle, "{}", "")
	})
	handle = granted
	if err := registerTool(s, "fixture.mutate", ToolWorkspaceResource, ToolWrite, func(struct{}) error { return nil },
		func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
			writes.Add(1)
			return ToolOutput{}, context.DeadlineExceeded
		}); err != nil {
		t.Fatal(err)
	}
	if err := s.configureToolChange("fixture.mutate", toolChangePolicy{
		manual: true,
		inspect: func(context.Context, ToolTarget, json.RawMessage) (ToolChangePreview, error) {
			return ToolChangePreview{Version: "1", Command: "write", Impact: "fixture", Verification: "observe", Recovery: "fixture", Risk: "low"}, nil
		},
		reconcile: func(context.Context, ToolTarget, json.RawMessage) (any, error) {
			if checks.Add(1) == 1 {
				return nil, context.DeadlineExceeded
			}
			return "confirmed by observation", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { approvals.Add(1); return true })
	id := uuid.NewString()
	task, err := s.CreateAgentTask(id, AgentInput{Mode: AgentExecute, Goal: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func() (AgentRunResult, error) {
		return task.Finish(s.RunAgentTask(t.Context(), task, task.Input(), session, []string{handle}, nil))
	}
	if got, err := run(); err != nil || got.Status != "recovery_required" {
		t.Fatalf("lost receipt: %+v %v", got, err)
	}
	task, err = s.LoadAgentTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = task.Resume(); err != nil {
		t.Fatal(err)
	}
	if got, err := run(); !errors.Is(err, ErrToolRecoveryRequired) || got.Status != "recovery_required" || requests.Load() != 1 {
		t.Fatalf("unresolved: %+v %v", got, err)
	}
	if err = task.Resume(); err != nil {
		t.Fatal(err)
	}
	got, err := run()
	if err != nil || got.Status != "repeated_tool" || checks.Load() != 2 || writes.Load() != 1 || approvals.Load() != 1 || requests.Load() != 3 {
		t.Fatalf("result=%+v checks=%d writes=%d approvals=%d requests=%d err=%v", got, checks.Load(), writes.Load(), approvals.Load(), requests.Load(), err)
	}
}
