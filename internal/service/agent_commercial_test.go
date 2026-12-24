package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/aimodel"
)

func TestDesktopModelBudgetAndEmptyFallback(t *testing.T) {
	s, _ := modelFixture(t)
	s.models.desktop = true
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/primary/chat/completions" {
			agentSSE(w, map[string]string{"content": " "}, "stop")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		modelAnswer(w)
	}))
	defer server.Close()
	for _, name := range []string{"primary", "backup"} {
		if _, err := s.SaveAIModel(aimodel.Config{Provider: "deepseek", BaseURL: server.URL + "/" + name, Model: name}, "fixture-credential", false); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.GetAIPolicy()
	if err != nil || len(p.Rates) != 2 || !p.Automatic {
		t.Fatal(p, err)
	}
	p.Automatic = false
	p.Daily, p.PerTask = "5", "1"
	for i := range p.Rates {
		p.Rates[i].Input = "1"
		p.Rates[i].Output = "2"
	}
	p.Routes[0].Backup = p.Rates[1].ID
	if err = s.SaveAIPolicy(p); err != nil {
		t.Fatal(err)
	}
	in := AgentInput{Mode: AgentAsk, Goal: "explain"}
	result, err := s.RunAgent(t.Context(), in, nil, nil)
	if err != nil || result.Status != "completed" || result.Fallback != "empty_response" || result.Model != "backup" || calls.Load() != 2 {
		t.Fatal(result, err, calls.Load())
	}
	rows, err := s.AIUsage()
	if err != nil || len(rows) != 2 || rows[1].LastFallback != "empty_response" || rows[1].Measured.Output != 2 {
		t.Fatal(rows, err)
	}
	p.PerTask = "0.000001"
	if err = s.SaveAIPolicy(p); err != nil {
		t.Fatal(err)
	}
	result, err = s.RunAgent(t.Context(), in, nil, nil)
	if err != nil || result.Status != "budget_exhausted" || calls.Load() != 2 {
		t.Fatal(result, err, calls.Load())
	}
}

func TestAgentHistoryEncryptionAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := NewDesktop(dir)
	if err != nil {
		t.Fatal(err)
	}
	const raw = `{"general":{"selected":"private-history-fixture"}}`
	if err = s.SaveAIHistory(raw); err != nil {
		t.Fatal(err)
	}
	ciphertext := s.settings.Get(aiHistoryKey, "")
	if ciphertext == "" || strings.Contains(ciphertext, "private-history-fixture") {
		t.Fatal("history not encrypted")
	}
	s.Close()
	s, err = NewDesktop(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, e := s.LoadAIHistory(); e != nil || got != raw {
		t.Fatal("failed to restore history", e)
	}
	if err = s.settings.Set(aiHistoryKey, "AAAA"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.LoadAIHistory(); err == nil {
		t.Fatal("damaged history accepted")
	}
}

func TestAgentDesktopPrecollection(t *testing.T) {
	var calls atomic.Int32
	s, session, handle, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, msg := agentRequestBody(t, r)
		if !strings.Contains(body, `"max_tokens":4096`) || !strings.Contains(body, `"containerId":{"type":"string"}`) ||
			!strings.Contains(msg[1].Content, "Docker inspect") {
			t.Error("missing schema, output cap or container evidence")
		}
		calls.Add(1)
		agentFixtureAnswer(w, "inspect", `["E1"]`)
	})
	scope, err := s.agentScope(AgentDiagnose, session, []string{handle})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("e", 64)
	selected := fmt.Sprintf(`{"collect":true,"containers":[{"workspaceId":"ws","containerId":"%s"},{"workspaceId":"other","containerId":"%s"}]}`, id, id)
	if len(scope.observations("inspect", strings.Replace(selected, "true", "false", 1), []string{handle})) != 0 {
		t.Fatal("disabled collection")
	}
	got, err := s.RunAgent(t.Context(), AgentInput{Goal: "inspect", Mode: AgentDiagnose, Selected: selected}, session, []string{handle})
	if err != nil || len(got.Evidence) != 1 || got.Evidence[0].Tool != "ssh.diagnose" || calls.Load() != 1 ||
		got.Evidence[0].Status != ToolFailed || got.Status != "incomplete" || got.Answer != "" {
		t.Fatal(got, err)
	}
}

func TestAgentParallelObservations(t *testing.T) {
	s, session, handle, _ := agentFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("model should not run") })
	both := make(chan struct{})
	var entered atomic.Int32
	type args struct {
		Index int `json:"index"`
	}
	if err := registerTool(s, "fixture.parallel", ToolWorkspaceResource, 0, func(args) error { return nil },
		func(ctx context.Context, target ToolTarget, a args) (ToolOutput, error) {
			if entered.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
				return ToolOutput{Content: a.Index}, nil
			case <-ctx.Done():
				return ToolOutput{}, ctx.Err()
			}
		}); err != nil {
		t.Fatal(err)
	}
	scope, err := s.agentScope(AgentDiagnose, session, []string{handle})
	if err != nil {
		t.Fatal(err)
	}
	var plan []agentAction
	for i := 1; i <= 2; i++ {
		raw, _ := json.Marshal(args{Index: i})
		plan = append(plan, agentAction{Name: "fixture.parallel", Resource: handle, Arguments: raw})
	}
	result := AgentRunResult{TaskID: "parallel"}
	_, err = collectObservations(t.Context(), session, scope, plan, &result, map[string]bool{}, 2*time.Second, func(agentAction) {})
	if err != nil || len(result.Evidence) != 2 || result.Evidence[0].Content != "1" || result.Evidence[1].Content != "2" {
		t.Fatal(result, err)
	}
}

func TestAgentDiagnosticProjectionScope(t *testing.T) {
	s, _, _, _ := agentFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("no network expected") })
	scope := agentScope{resources: map[string]agentResource{"db": {Resource: ToolResource{Kind: ToolDatabaseResource}, tools: s.tools.registry}}}
	for _, tc := range []struct {
		goal string
		want int
	}{
		{"检查慢查询，执行计划 sales 字段 id、user_id limit 20", 2},
		{"EXPLAIN SELECT id, user_id FROM sales LIMIT 20;", 1},
		{"EXPLAIN SELECT * FROM sales LIMIT 20", 0},
		{"EXPLAIN SELECT id FROM sales LIMIT 20; DELETE FROM sales", 0},
		{"show logs", 0},
	} {
		got := scope.observations(tc.goal, `{"collect":true,"references":[{"text":"EXPLAIN SELECT a FROM b LIMIT 1"}]}`, []string{"db"})
		if len(got) != tc.want {
			t.Fatalf("%q: %+v", tc.goal, got)
		}
		if tc.want != 0 {
			var args toolDatabaseSelect
			if json.Unmarshal(got[len(got)-1].Arguments, &args) != nil || args.Table != "sales" || len(args.Columns) != 2 || args.Columns[1] != "user_id" || args.Limit != 20 {
				t.Fatal(args)
			}
		}
	}
}

func TestDesktopProviderCatalogAndIsolation(t *testing.T) {
	s, _ := modelFixture(t)
	s.models.desktop = true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "dedicated-test-key" || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") == "" {
			t.Error("incorrect catalog authentication")
		}
		fmt.Fprint(w, `{"data":[{"id":"claude-fixture"}]}`)
	}))
	defer server.Close()
	for _, provider := range []string{"anthropic", "qwen", "glm", "minimax", "deepseek"} {
		c, err := s.SaveAIModel(aimodel.Config{Provider: provider, BaseURL: server.URL, Model: provider + "-fixture"}, "dedicated-test-key", false)
		if err != nil || c.Tools {
			t.Fatal(provider, err)
		}
		if provider == "anthropic" {
			catalog, err := s.ConversationModelCatalog(t.Context(), c.ID)
			if err != nil || len(catalog) != 1 || catalog[0].Model != "claude-fixture" || catalog[0].Tools {
				t.Fatal(catalog, err)
			}
		}
	}
	remote := aimodel.Config{Provider: "ollama", BaseURL: "https://example.invalid", Model: "fixture"}
	if _, err := s.SaveAIModel(remote, "", false); err == nil {
		t.Fatal("accepted remote Ollama")
	}
	if _, err := s.DiscoverGPTModels(t.Context(), remote, "", false); err == nil {
		t.Fatal("discovered remote Ollama")
	}
}

func TestAgentSummaryKeepsPlanOrderAndFullEvidence(t *testing.T) {
	plan := `[{"Plan":{"Node Type":"Gather","Total Cost":51.6,"Plans":[{"Node Type":"Index Scan","Relation Name":"payments","Plan Rows":51}]}}]`
	nodes := diagnosticPlanNodes(plan)
	if len(nodes) != 2 || nodes[0].Kind != "Gather" || nodes[1].Relation != "payments" || nodes[1].Depth != 1 {
		t.Fatal(nodes)
	}
	body, _ := json.Marshal(DatabaseQueryResult{Rows: [][]*string{{&plan}}})
	e := AgentEvidence{ID: "E1", Tool: "database.explain", Content: string(body)}
	raw := agentPrompt("diagnose", "", nil, AgentRunResult{Mode: AgentDiagnose, Evidence: []AgentEvidence{e}}, nil)
	summary := diagnosisSummaryPrompt(raw)
	if !strings.Contains(summary, "Index Scan") || !strings.Contains(summary, "payments") || strings.Contains(summary, "Total Cost") || !strings.Contains(raw, "Total Cost") {
		t.Fatal(summary)
	}
}

func TestAgentSummaryRequiresExactDatabaseObservations(t *testing.T) {
	plan := `[{"Plan":{"Node Type":"Limit","Plans":[{"Node Type":"Seq Scan","Relation Name":"orders"}]}}]`
	body, _ := json.Marshal(DatabaseQueryResult{Rows: [][]*string{{&plan}}})
	evidence := []AgentEvidence{
		{ID: "E1", Tool: "database.slow_queries", Status: ToolSucceeded, Content: `{"server":{"active":[{"state":"Timeout"},{"state":"Timeout"}]}}`},
		{ID: "E2", Tool: "database.explain", Status: ToolSucceeded, Content: string(body)},
	}
	for _, answer := range []string{"Timeout. Seq Scan on orders without any limit.", "timeout. Limit -> Seq Scan on orders", "Timeout Limit Seq Scan"} {
		facts := missingDatabaseFacts(evidence, answer)
		if len(facts) != 2 || facts[0] != "E1 · database.slow_queries · Timeout" || facts[1] != "E2 · database.explain · Limit / Seq Scan / orders" {
			t.Fatalf("unexpected result for %q: %v", answer, facts)
		}
	}
	if facts := missingDatabaseFacts(evidence, "Timeout (E1). Limit -> Seq Scan on orders (E2)."); len(facts) != 0 {
		t.Fatal(facts)
	}
	raw := agentPrompt("inspect", "private-selection", nil, AgentRunResult{Mode: AgentDiagnose, Evidence: evidence}, nil)
	extract, ok := databaseExtractionPrompt(raw, 2)
	if !ok || extract != `{"goal":"inspect","observations":{"E1":{"state":["Timeout"]},"E2":{"node":["Limit","Seq Scan"],"table":["orders"]}}}` {
		t.Fatal(extract)
	}
	evidence[0].Status = ToolCanceled
	evidence[1].Truncated = true
	raw = agentPrompt("inspect", "", nil, AgentRunResult{Mode: AgentDiagnose, Evidence: evidence}, nil)
	if _, ok := databaseExtractionPrompt(raw, 2); ok {
		t.Fatal("lost failed or truncated context")
	}
	if facts := missingDatabaseFacts(evidence, ""); len(facts) != 0 {
		t.Fatalf("unexpected observations from canceled or partial reads: %v", facts)
	}
}
