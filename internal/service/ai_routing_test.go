package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/aimodel"
	"termferry/internal/store"
)

func routeFixture(t *testing.T, handler http.HandlerFunc) (*Service, AIPolicy) {
	t.Helper()
	s, _ := modelFixture(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	for _, name := range []string{"main", "backup", "other", "cloud"} {
		url := server.URL + "/" + name
		if name == "cloud" {
			url = "https://example.invalid"
		}
		if _, err := s.SaveAIModel(aimodel.Config{Provider: "custom", Model: name, BaseURL: url}, "", false); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.GetAIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	p.Daily, p.PerTask = "10", "1"
	for i := range p.Rates {
		p.Rates[i].Input, p.Rates[i].Output = "1", "2"
	}
	for i := range p.Routes {
		p.Routes[i].Primary = p.Rates[i%3].ID
	}
	p.Routes[0].Backup = p.Rates[1].ID
	if err := s.SaveAIPolicy(p); err != nil {
		t.Fatal(err)
	}
	return s, p
}

func modelAnswer(w http.ResponseWriter) {
	fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"OK"}}]}`+"\n\ndata: "+`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2}}`+"\n\ndata: [DONE]\n\n")
}

func TestDesktopGPTWithKeyOnly(t *testing.T) {
	s, err := NewDesktop(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	const key = "desktop-fixture-key"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer "+key || body["max_completion_tokens"] != float64(1024) {
			t.Error("request is missing the saved key or output cap")
		}
		if calls.Load() == 4 && body["model"] != "gpt-from-catalog" {
			t.Error("request did not use the selected model name")
		}
		modelAnswer(w)
	}))
	defer server.Close()

	save := func(name, endpoint string) aimodel.Config {
		t.Helper()
		config, err := s.SaveAIModel(aimodel.Config{Provider: "openai", Model: name, BaseURL: endpoint}, key, false)
		if err != nil {
			t.Fatal(err)
		}
		return config
	}
	first := save("gpt-6.3-astra", server.URL+"/v1")
	second := save("gpt-4.1", server.URL+"/v1")
	cloud := save("gpt-4.1-mini", "https://example.invalid/v1")
	policy, err := s.GetAIPolicy()
	if err != nil || !policy.Automatic || policy.route("qa").Primary != first.ID || policy.route("complex").Primary != first.ID {
		t.Fatalf("unexpected automatic model selection: %+v %v", policy, err)
	}

	if err := s.TestAIModel(t.Context(), first.ID, false); err != nil {
		t.Fatalf("test connection with saved key only: %v", err)
	}
	for _, model := range []aimodel.Config{first, second} {
		in := AgentInput{Mode: AgentAsk, Goal: "hello"}
		if model.ID != first.ID {
			in.ModelID = model.ID
		}
		result, err := s.RunAgent(t.Context(), in, nil, nil)
		if err != nil || result.Status != "completed" || result.Model != model.Model || result.Answer != "OK" {
			t.Fatalf("ask with saved key only: %+v %v", result, err)
		}
	}
	result, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentAsk, Goal: "hello", ModelID: first.ID, ModelName: "gpt-from-catalog"}, nil, nil)
	if err != nil || result.Status != "completed" || result.Model != "gpt-from-catalog" {
		t.Fatalf("remote model selected with saved key: %+v %v", result, err)
	}
	saved, err := s.ListAIModels()
	if err != nil || len(saved) != 3 || saved[0].Model != first.Model {
		t.Fatalf("selection changed the saved models: %+v %v", saved, err)
	}
	_, err = s.requestAIWithModel(t.Context(), "task", "qa", cloud.ID, "gpt-from-catalog", "hello", true, nil, nil, time.Second,
		func(context.Context, aimodel.Config, string, string, aimodel.Meter) (string, error) {
			t.Fatal("sensitive data was forwarded to a remote model")
			return "", nil
		})
	if !errors.Is(err, errAILocal) || calls.Load() != 4 {
		t.Fatalf("unexpected privacy check or request count: %v, %d", err, calls.Load())
	}
	if err := s.DeleteAIModel(first.ID); err != nil {
		t.Fatal(err)
	}
	policy, err = s.GetAIPolicy()
	if err != nil || policy.route("qa").Primary != second.ID {
		t.Fatalf("removed model still selected: %+v %v", policy, err)
	}
}

func TestAIRouteFallback(t *testing.T) {
	for _, mode := range []string{"timeout", "limit", "unauthorized", "truncated", "cancel", "no-backup", "revoked", "budget", "backup-limit"} {
		t.Run(mode, func(t *testing.T) {
			var primary, backup atomic.Int32
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var change func()
			s, p := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), `"max_tokens":1024`) || !strings.Contains(string(body), `"include_usage":true`) {
					t.Error("missing output cap or usage")
				}
				switch r.URL.Path {
				case "/main/chat/completions":
					primary.Add(1)
					switch mode {
					case "timeout":
						<-r.Context().Done()
					case "cancel":
						cancel()
					case "unauthorized":
						w.WriteHeader(401)
					case "truncated":
						fmt.Fprint(w, "data: {}\n\n")
					default:
						if change != nil {
							change()
						}
						w.WriteHeader(429)
					}
				case "/backup/chat/completions":
					backup.Add(1)
					if mode == "backup-limit" {
						w.WriteHeader(429)
						return
					}
					modelAnswer(w)
				default:
					t.Error("unapproved model invoked")
				}
			})
			if mode == "no-backup" {
				p.Routes[0].Backup = ""
			}
			if mode == "budget" {
				p.Rates[1].Output = "2000"
			}
			if mode == "revoked" {
				change = func() {
					p.Routes[0].Backup = ""
					if err := s.SaveAIPolicy(p); err != nil {
						t.Error(err)
					}
				}
			}
			if err := s.SaveAIPolicy(p); err != nil {
				t.Fatal(err)
			}
			reply, err := s.requestAI(ctx, AIRequest{TaskID: "task", Purpose: "qa", Prompt: "hello"}, 300*time.Millisecond)
			if primary.Load() != 1 {
				t.Fatalf("primary count %d", primary.Load())
			}
			if mode == "timeout" || mode == "limit" {
				reason := "rate_limit"
				if mode == "timeout" {
					reason = "timeout"
				}
				if err != nil || reply.Text != "OK" || reply.Model != "backup" || reply.Fallback != reason || backup.Load() != 1 {
					t.Fatalf("%+v %v", reply, err)
				}
				rows, err := s.AIUsage()
				if err != nil || len(rows) != 2 || rows[1].LastFallback != reason {
					t.Fatalf("%+v %v", rows, err)
				}
				for _, row := range rows {
					if row.Measured.Micros != 14 || row.Measured.Input != 10 || row.Measured.Output != 2 || row.Reserved.Micros != 0 || (row.Estimated.Micros > 0) != (mode == "timeout") {
						t.Fatalf("usage %+v", row)
					}
				}
				return
			}
			if err == nil || (mode == "backup-limit" && backup.Load() != 1) || (mode != "backup-limit" && backup.Load() != 0) {
				t.Fatalf("%v backup %d", err, backup.Load())
			}
			if mode == "budget" && !errors.Is(err, store.ErrAIBudget) {
				t.Fatal(err)
			}
		})
	}
}

func TestAIRouteSensitiveAndPurpose(t *testing.T) {
	var calls atomic.Int32
	s, p := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "fake-secret") {
			t.Error("secret leaked")
		}
		modelAnswer(w)
	})
	s.workspaces["ws"] = &workspace{localOnly: true}
	for _, tc := range []struct{ purpose, workspace, prompt, want string }{
		{"qa", "", "hello", "main"}, {"logs", "", "log", "backup"}, {"complex", "", "plan", "other"}, {"logs", "ws", "log", "main"}, {"complex", "", "password=fake-secret", "main"},
		{"logs", "", `{"password":"fake-secret"}`, "main"},
	} {
		reply, err := s.RequestAI(t.Context(), AIRequest{TaskID: "task", Purpose: tc.purpose, WorkspaceID: tc.workspace, Prompt: tc.prompt})
		if err != nil || reply.Model != tc.want {
			t.Fatalf("%+v %v", reply, err)
		}
	}
	p.Rates[3].Local = true
	p.Routes[3].Backup = p.Rates[3].ID
	if err := s.SaveAIPolicy(p); !errors.Is(err, errAILocal) {
		t.Fatal("cloud backup accepted", err)
	}
	p.Routes[3].Backup = ""
	p.Rates[3].Input = "0"
	if err := s.SaveAIPolicy(p); !errors.Is(err, errAIPrice) {
		t.Fatal("free cloud accepted", err)
	}
	p.Rates[3].Input = "1"
	p.Rates[0].Output = ""
	if err := s.SaveAIPolicy(p); !errors.Is(err, errAIPrice) {
		t.Fatal("missing price", err)
	}
	c, err := s.readModel(p.Rates[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	c.Model = "edited"
	if _, err = s.SaveAIModel(c, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RequestAI(t.Context(), AIRequest{TaskID: "task", Purpose: "qa", Prompt: "x"}); !errors.Is(err, errAIRoute) {
		t.Fatal(err)
	}
	if err = s.TestAIModel(t.Context(), c.ID, false); !errors.Is(err, errAIPrice) {
		t.Fatal(err)
	}
	if calls.Load() != 6 {
		t.Fatal("unapproved side effect")
	}
}

func TestAIRouteLocksWorkspaceBeforeFallback(t *testing.T) {
	var s *Service
	var p AIPolicy
	s, p = routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if err := s.SetWorkspaceLocalOnly("ws", true); err != nil {
			t.Error(err)
		}
		w.WriteHeader(429)
	})
	s.workspaces["ws"] = &workspace{}
	p.Routes[0].Backup = p.Rates[3].ID
	if err := s.SaveAIPolicy(p); err != nil {
		t.Fatal(err)
	}
	_, err := s.RequestAI(t.Context(), AIRequest{TaskID: "task", WorkspaceID: "ws", Purpose: "qa", Prompt: "test"})
	if !errors.Is(err, errAILocal) {
		t.Fatal("cloud fallback not blocked", err)
	}
	rows, err := s.AIUsage()
	if err != nil || len(rows) != 2 || rows[1].LastModel != "main" {
		t.Fatal(rows, err)
	}
}

func TestAIRouteCompletedActionOnce(t *testing.T) {
	var actions, posts atomic.Int32
	s, _ := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Count(string(body), "saved-once") != 1 || strings.Contains(string(body), `"tools"`) {
			t.Error("invalid replay")
		}
		if strings.HasPrefix(r.URL.Path, "/main/") {
			w.WriteHeader(429)
			return
		}
		modelAnswer(w)
	})
	fixture, spec := toolTestService(t)
	s.workspaces[spec.WorkspaceID] = fixture.workspaces[spec.WorkspaceID]
	if err := registerTool(s, "fixture.write", spec.Kind, ToolWrite, func(struct{}) error { return nil }, func(context.Context, ToolTarget, struct{}) (ToolOutput, error) {
		actions.Add(1)
		return ToolOutput{Content: "saved-once"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	allowFixtureChange(t, s, "fixture.write")
	session, err := s.OpenAgentToolSession("test")
	if err != nil {
		t.Fatal(err)
	}
	handle := toolTestGrant(t, s, session, spec, ToolRule{Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute)})
	if err := s.SetWorkspaceLocalOnly(spec.WorkspaceID, true); err != nil {
		t.Fatal(err)
	}
	result := <-toolTestStart(t, session, handle, "fixture.write").Done
	if err := s.SetWorkspaceLocalOnly(spec.WorkspaceID, false); err != nil {
		t.Fatal(err)
	}
	req := AIRequest{TaskID: "task", WorkspaceID: "other-ws", Purpose: "qa", Prompt: "summary", Completed: []ToolResult{result}}
	s.workspaces["other-ws"] = fixture.workspaces["other-ws"]
	if _, err = s.RequestAI(t.Context(), req); !errors.Is(err, ErrToolDenied) || posts.Load() != 0 {
		t.Fatal("wrong workspace", err, posts.Load())
	}
	req.WorkspaceID = spec.WorkspaceID
	policy, err := s.GetAIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	// Only the sensitive route has an authorized local backup.
	policy.Routes[0].Primary = policy.Rates[2].ID
	policy.Routes[0].Backup = ""
	policy.Routes[3].Backup = policy.Rates[1].ID
	if err = s.SaveAIPolicy(policy); err != nil {
		t.Fatal(err)
	}
	reply, err := s.RequestAI(t.Context(), req)
	if reply.Model != "backup" || reply.Fallback != "rate_limit" {
		t.Fatalf("lost local data policy: %+v %v", reply, err)
	}
	if err != nil || actions.Load() != 1 || posts.Load() != 2 {
		t.Fatal(err, actions.Load(), posts.Load())
	}
}

func TestAIRouteConcurrentBudget(t *testing.T) {
	for _, scope := range []string{"task", "day"} {
		t.Run(scope, func(t *testing.T) {
			started := make(chan struct{}, 12)
			release := make(chan struct{})
			var calls atomic.Int32
			s, p := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				started <- struct{}{}
				<-release
				fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"OK"}}]}`+"\n\ndata: [DONE]\n\n")
			})
			if scope == "day" {
				p.Daily = "0.003"
			} else {
				p.PerTask = "0.003"
			}
			if err := s.SaveAIPolicy(p); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 12)
			for i := range 12 {
				task := "same"
				if scope == "day" {
					task = fmt.Sprint(i)
				}
				go func() {
					_, err := s.RequestAI(t.Context(), AIRequest{TaskID: task, Purpose: "qa", Prompt: "hello"})
					done <- err
				}()
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("no requests")
			}
			rows, err := s.AIUsage()
			close(release)
			if err != nil || len(rows) != 2 || rows[0].Reserved.Micros == 0 {
				t.Fatal(rows, err)
			}
			blocked := 0
			for range 12 {
				if err := <-done; errors.Is(err, store.ErrAIBudget) {
					blocked++
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if blocked != 11 || calls.Load() != 1 {
				t.Fatal("duplicate spending", blocked, calls.Load())
			}
			after, err := s.AIUsage()
			if err != nil || len(after) != 2 || after[0].Estimated != rows[0].Reserved || after[0].Reserved.Micros != 0 {
				t.Fatal(after, err)
			}
			data, _ := json.Marshal(after)
			if strings.Contains(string(data), "hello") {
				t.Fatal("stored prompt")
			}
		})
	}
}

func TestAIRouteReportsBlockedFallback(t *testing.T) {
	for _, tc := range []struct {
		code  int
		cause string
	}{{429, "限流"}, {504, "超时"}} {
		t.Run(tc.cause, func(t *testing.T) {
			var calls atomic.Int32
			s, p := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.code)
			})
			p.Rates[1].Output = "2000"
			if err := s.SaveAIPolicy(p); err != nil {
				t.Fatal(err)
			}
			_, err := s.TestAIRoute(t.Context(), "qa")
			if !errors.Is(err, store.ErrAIBudget) || !strings.Contains(err.Error(), tc.cause) || calls.Load() != 1 {
				t.Fatal(err, calls.Load())
			}
		})
	}
}

func TestAIRouteReconcileInterruptedStream(t *testing.T) {
	var calls atomic.Int32
	s, _ := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"partial"},"finish_reason":"length"}]}`+"\n\ndata: "+`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7}}`+"\n\n")
	})
	reply, err := s.TestAIRoute(t.Context(), "qa")
	if err == nil || reply.Text != "" || calls.Load() != 1 {
		t.Fatalf("%+v %v %d", reply, err, calls.Load())
	}
	rows, err := s.AIUsage()
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if row.Measured != (store.AICharge{Input: 12, Output: 7, Micros: 26}) || row.Estimated.Micros != 0 || row.Reserved.Micros != 0 {
			t.Fatal(row)
		}
	}
}
