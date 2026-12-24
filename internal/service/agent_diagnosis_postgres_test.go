//go:build restore_postgres

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/aimodel"
)

// Never discover endpoints or reuse the desktop vault. Each invocation targets
// one explicitly authorized, non-billable test deployment.
func TestAgentDiagnosisPostgresLive(t *testing.T) {
	if os.Getenv("TERMFERRY_F01_LIVE") != "isolated-free" {
		t.Skip("no explicitly authorized free test deployment")
	}
	cfg := aimodel.Config{
		Provider: os.Getenv("TERMFERRY_F01_PROVIDER"),
		BaseURL:  os.Getenv("TERMFERRY_F01_URL"),
		Model:    os.Getenv("TERMFERRY_F01_MODEL"),
	}
	version := os.Getenv("TERMFERRY_F01_VERSION")
	key := os.Getenv("TERMFERRY_F01_TEST_KEY")
	if strings.TrimSpace(version) == "" || (!cfg.Local() && key == "") {
		t.Fatal("provide the pinned model version and a dedicated test key for remote deployments")
	}
	runAgentPostgresDiagnosis(t, cfg, version, key)
}

// The model is scripted. The capability probe, inference transport, agent,
// grants, usage ledger and PostgreSQL observations run through real code.
func TestAgentDiagnosisPostgresScripted(t *testing.T) {
	var turns atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, messages := agentRequestBody(t, r)
		msg := map[string]any{"role": "assistant", "content": ""}
		call := func(name string, args any) {
			msg["tool_calls"] = []any{map[string]any{"function": map[string]any{"name": name, "arguments": args}}}
		}
		switch turns.Add(1) {
		case 1:
			call("get_test_code", struct{}{})
		case 2:
			msg["content"] = messages[len(messages)-1].Content
		case 3:
			// Reproduce an empty HTTP 200 before the first observation.
		case 4, 5:
			var prompt struct{ Resources map[string]agentResource }
			if json.Unmarshal([]byte(messages[1].Content), &prompt) != nil || len(prompt.Resources) != 1 {
				t.Error("expected one database grant")
				return
			}
			for handle := range prompt.Resources {
				action := agentAction{Resource: handle, Name: "database.slow_queries", Arguments: json.RawMessage(`{"includeActive":true}`)}
				if turns.Load() == 5 {
					if !strings.Contains(messages[len(messages)-1].Content, "Timeout") {
						t.Error("missing wait observation")
					}
					action.Name, action.Arguments = "database.explain", json.RawMessage(`{"table":"orders","columns":["id","status"],"limit":10}`)
				}
				call("run_tool", action)
			}
		case 6:
			if !strings.Contains(messages[len(messages)-1].Content, "Seq Scan") {
				t.Error("missing plan")
			}
			msg["content"] = `{"answer":"Timeout (E1). Limit -> Seq Scan on orders (E2).","evidence":["E1","E2"],"remaining":[]}`
		default:
			t.Error("unexpected model request")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"message": msg, "done": true, "done_reason": "stop", "prompt_eval_count": 120, "eval_count": 12})
	}))
	defer server.Close()
	runAgentPostgresDiagnosis(t, aimodel.Config{Provider: "ollama", BaseURL: server.URL, Model: "scripted"}, "fixture", "")
}

func runAgentPostgresDiagnosis(t *testing.T, config aimodel.Config, version, key string) {
	t.Helper()
	s, admin, db := isolatedRestorePostgres(t)
	s.models.keys = &fixtureModelVault{entries: map[string]string{}}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Minute)
	defer cancel()
	cfg, err := s.SaveAIModel(config, key, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("provider=%q model=%q supplied_version=%q", cfg.Provider, SanitizeText(cfg.Model, key), SanitizeText(version, key))
	policy, err := s.GetAIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy.Daily, policy.PerTask = "2", "1"
	policy.Rates[0].Input, policy.Rates[0].Output = "1", "1" // fixture budget units only
	policy.Routes = []AIRoute{{Purpose: "complex", Primary: cfg.ID}}
	if err := s.SaveAIPolicy(policy); err != nil {
		t.Fatal(err)
	}
	var result AgentRunResult
	defer func() {
		usage, err := s.AIUsage()
		if err != nil {
			t.Error(err)
			return
		}
		found := false
		for _, row := range usage {
			if row.Task == "" {
				continue
			}
			t.Logf("task=%s measured=%d/%d estimated=%d/%d reserved=%d/%d", row.Task, row.Measured.Input, row.Measured.Output, row.Estimated.Input, row.Estimated.Output, row.Reserved.Input, row.Reserved.Output)
			if row.Task == result.TaskID {
				found = row.Measured.Input > 0 && row.Measured.Output > 0 && row.Estimated.Input == 0 && row.Reserved.Input == 0
				if cfg.Model == "scripted" && (row.Measured.Input != 480 || row.Measured.Output != 48) {
					t.Error("wrong scripted usage")
				}
			}
		}
		if result.TaskID != "" && !found {
			t.Error("missing complete measured usage for diagnosis")
		}
	}()
	if err := s.TestAIModel(ctx, cfg.ID, true); err != nil {
		t.Fatalf("tool probe failed: %v", err)
	}

	for _, stmt := range []string{
		"CREATE TABLE orders (id int PRIMARY KEY, status text)",
		"INSERT INTO orders VALUES (1,'pending')",
		"CREATE ROLE f01reader LOGIN",
		"GRANT SELECT ON orders TO f01reader",
		"ALTER ROLE f01reader SET default_transaction_read_only = on",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	const ws = directDatabaseWorkspaceID
	reader, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "F01", Engine: DatabasePostgres, Transport: "direct", Host: admin.Host, Port: admin.Port,
		Username: "f01reader", Database: admin.Database, Environment: "test", ReadOnly: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDatabaseConnection(ctx, ws, reader.ID, ""); err != nil {
		t.Fatal(err)
	}
	pool, _, _, err := s.DatabaseSession(ws, reader.ID, reader.Database)
	if err != nil {
		t.Fatal(err)
	}
	var plan string
	// The tool fetches one extra row to detect pagination.
	if err := pool.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) SELECT id, status FROM public.orders LIMIT 11").Scan(&plan); err != nil {
		t.Fatal(err)
	}
	slowCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := pool.ExecContext(slowCtx, "SELECT pg_sleep(360) FROM public.orders")
		done <- err
	}()
	defer func() { stop(); <-done }()
	ready := time.Now().Add(8 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE usename='f01reader'
			AND state='active' AND wait_event_type='Timeout' AND wait_event='PgSleep'
			AND now()-query_start > interval '1 second')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(ready) {
			t.Fatal("fixture did not enter PgSleep")
		}
		time.Sleep(50 * time.Millisecond)
	}
	session, err := s.OpenAgentToolSession("f01")
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseToolSession(session)
	handle, err := s.GrantDatabaseToolResource(session, ws, reader.ID, reader.Database, "public", ToolRule{Mode: ToolReadOnly, ExpiresAt: time.Now().Add(6 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	quick, err := s.RunAgent(ctx, AgentInput{Mode: AgentDiagnose, Workflow: "slow", Goal: "慢查询快照"}, session, []string{handle})
	if err != nil || quick.Status != "completed" || quick.Turns != 0 || len(quick.Evidence) != 1 || !strings.Contains(quick.Answer, "最长") {
		t.Fatalf("slow workflow: %+v %v", quick, err)
	}
	t.Log(quick.Answer)
	selected := ""
	if os.Getenv("TERMFERRY_F01_COLLECT") == "1" && config.Model != "scripted" {
		selected = `{"references":[],"collect":true,"history":[]}`
		t.Log("desktop pre-collection enabled")
	}
	result, err = s.RunAgent(ctx, AgentInput{Mode: AgentDiagnose, Selected: selected, ModelID: cfg.ID, MaxTurns: 6,
		Goal: "Inspect active slow queries on the selected database account. Then obtain the plan for orders columns id and status with limit 10. Report the exact wait type, plan node names and table in English. Cite both observations. Do not infer causality."}, session, []string{handle})
	t.Logf("turns=%d status=%s reason=%q citations=%v", result.Turns, result.Status, SanitizeText(result.Reason, key), result.Citations)
	if config.Local() && config.Provider == "ollama" {
		t.Logf("isolated conclusion=%q remaining=%q", agentExcerpt(SanitizeText(result.Answer, key), 700), cleanAgentStrings(result.Remaining))
	}
	var waited, explained bool
	for _, e := range result.Evidence {
		t.Logf("id=%s tool=%s source=%s/%s status=%s error=%q", e.ID, e.Tool, e.Source.Account, e.Source.ResourceID, e.Status, SanitizeText(e.Error, key))
		if e.Status != ToolSucceeded || e.CallID == "" || e.Source.Handle != handle || e.Source.Account != reader.Username ||
			e.Source.ResourceID != reader.ID+"/"+reader.Database+"/public" || e.View == nil || !slices.Contains(result.Citations, e.ID) {
			continue
		}
		switch e.Tool {
		case "database.slow_queries":
			var sample struct {
				Server struct {
					Active []struct {
						State      string
						DurationMS int64
					}
				}
			}
			if json.Unmarshal([]byte(e.Content), &sample) == nil && len(sample.Server.Active) == 1 {
				active := sample.Server.Active[0]
				waited = active.State == "Timeout" && active.DurationMS >= 1000
			}
		case "database.explain":
			var args toolDatabaseSelect
			var data DatabaseQueryResult
			if waited && json.Unmarshal([]byte(e.View.Arguments), &args) == nil && args.Table == "orders" && args.Limit == 10 && slices.Equal(args.Columns, []string{"id", "status"}) &&
				json.Unmarshal([]byte(e.Content), &data) == nil && len(data.Rows) == 1 && len(data.Rows[0]) == 1 && data.Rows[0][0] != nil {
				explained = agentFixturePlanMatches(plan, *data.Rows[0][0])
			}
		}
	}
	if err != nil || result.Status != "completed" || result.Model != cfg.Model || !waited || !explained {
		t.Fatalf("diagnosis incomplete: wait=%t plan=%t err=%v", waited, explained, err)
	}
	for _, term := range []string{"Timeout", "Limit", "Seq Scan", "orders"} {
		if !strings.Contains(result.Answer, term) {
			t.Errorf("missing observation %q in conclusion", term)
		}
	}
}

func agentFixturePlanMatches(reference, observed string) bool {
	type node struct {
		Type  string `json:"Node Type"`
		Table string `json:"Relation Name"`
		Plans []node
	}
	for _, raw := range []string{reference, observed} {
		var plans []struct{ Plan node }
		if json.Unmarshal([]byte(raw), &plans) != nil || len(plans) != 1 {
			return false
		}
		p := plans[0].Plan
		if p.Type != "Limit" || len(p.Plans) != 1 || p.Plans[0].Type != "Seq Scan" || p.Plans[0].Table != "orders" {
			return false
		}
	}
	return true
}
