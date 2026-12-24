package service

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAgentSelectedObservation(t *testing.T) {
	const usage = "Filesystem Size Used Avail Use% Mounted on\n/dev/a 100G 65G 35G 65% /a\n/dev/b 20G 18G 2G 90% /b"
	const inode = "Filesystem Inodes IUsed IFree IUse% Mounted on\n/dev/a 200 200 0 100% /a"
	const disk = "Filesystem Size Used Avail Use% Mounted on\n/dev/a 100G 65G 35G 65% /a"
	const refused = `connect() failed (111: Connection refused) while connecting to upstream, upstream: "http://10.2.3.4:8042/api"`
	for _, tc := range []struct{ question, ref, want string }{
		{"哪个分区最满？", usage, "/b 90%"},
		{"分区使用率最高的是？", usage + "\n/dev/c 10G 9G 1G 90% /c", "/b 90%、/c 90%"},
		{"哪个分区最满？", usage + "\n…", ""},
		{"哪个分区最满？", usage + "\n/dev/c malformed", ""},
		{"哪个分区最满？", inode, ""},
		{"哪个分区最满？然后删除文件", usage, ""},
		{"磁盘为什么写不进去", disk + "\n" + inode, "inode 已耗尽"},
		{"磁盘为什么写不进去", disk + "\n" + strings.ReplaceAll(inode, "/a", "/b"), ""},
		{"上游端口地址", refused, "10.2.3.4:8042"},
		{"上游端口地址", refused + "\n" + refused, ""},
		{"上游端口地址", strings.Replace(refused, "http://", "http://secret@", 1), ""},
		{"容器退出原因", `{"Status":"exited","OOMKilled":false,"ExitCode":137}`, ""},
		{"Docker 容器为什么退出了", `{"Status":"exited","OOMKilled":true,"ExitCode":137}`, "OOMKilled=true"},
		{"分析容器退出", `{"Status":"exited","OOMKilled":true}`, ""},
	} {
		body, _ := json.Marshal(map[string]any{"references": []any{map[string]string{"kind": "terminal", "text": tc.ref}}})
		if got := selectedObservation(tc.question, string(body)); (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q want %q", tc.question, got, tc.want)
		}
	}
}
func TestAgentLocalEvidenceDoesNotInvokeModel(t *testing.T) {
	s, _, _, _ := agentFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected model call") })
	for _, tc := range []struct{ goal, selected, status, answer string }{
		{"当前服务器 CPU 使用率？", `{"references":[]}`, "incomplete", ""},
		{"刚才上游的 IP 和端口？", `{"history":[{"answer":"上游地址：127.0.0.1:8043\n连接被拒绝"}]}`, "completed", "127.0.0.1:8043"},
	} {
		got, err := s.RunAgent(t.Context(), AgentInput{Goal: tc.goal, Selected: tc.selected, Mode: AgentAsk}, nil, nil)
		if err != nil || got.Status != tc.status || got.Answer != tc.answer || got.Turns != 0 || got.Model != "" {
			t.Fatal(got, err)
		}
	}
}
func TestAgentDirectDatabaseObservations(t *testing.T) {
	const goal = "看看商品表 products 取前三条的执行计划，只查 id 和 price 两列。有没有用索引？"
	q := requestedProjection(goal)
	if q == nil || q.Table != "products" || q.Limit != 3 || strings.Join(q.Columns, ",") != "id,price" {
		t.Fatal(q)
	}
	for _, bad := range []string{goal + " ORDER BY price", "EXPLAIN SELECT id FROM products LIMIT 0", "EXPLAIN SELECT id FROM products LIMIT 10; DROP TABLE products", "看看 products 前三条执行计划，只查 id WHERE id = 2"} {
		if requestedProjection(bad) != nil {
			t.Fatalf("unhandled SQL accepted: %q", bad)
		}
	}
	args, _ := json.Marshal(q)
	plan := `[{"Plan":{"Node Type":"Limit","Plans":[{"Node Type":"Seq Scan","Relation Name":"products"}]}}]`
	raw, _ := json.Marshal(DatabaseQueryResult{Rows: [][]*string{{&plan}}})
	e := AgentEvidence{ID: "E1", Tool: "database.explain", CallID: "read1", Status: ToolSucceeded, Content: string(raw), View: &AgentEvidenceView{Arguments: string(args)}}
	if got := directDatabaseObservation(goal, e); !strings.Contains(got, "未使用索引") || !strings.Contains(got, "E1") {
		t.Fatal(got)
	}
	e.Truncated = true
	if directDatabaseObservation(goal, e) != "" {
		t.Fatal("truncated plan accepted")
	}
	e.Truncated = false
	e.View.Arguments = "{}"
	if directDatabaseObservation(goal, e) != "" {
		t.Fatal("omitted arguments accepted")
	}
	e.Tool = "database.slow_queries"
	e.Content = `{"server":{"scope":"current_account","minimumMs":1000,"active":[{"durationMs":2411,"state":"Lock"}]}}`
	if got := directDatabaseObservation("检查慢查询，现在有没有正在等待的查询？", e); !strings.Contains(got, "Lock") || !strings.Contains(got, "2411") {
		t.Fatal(got)
	}
	if directDatabaseObservation("帮我分析慢查询原因", e) != "" {
		t.Error("answered a broader question with a single fact")
	}
}
func TestAgentNoEvidenceCannotConfirmExecution(t *testing.T) {
	r := AgentRunResult{Mode: AgentExecute, Remaining: []string{"task"}}
	r.Evidence = []AgentEvidence{{ID: "E1", Status: ToolFailed}}
	if got := r.finish(`{"answer":"done","evidence":["E1"],"remaining":[]}`, nil); got.Status != "incomplete" || got.Answer != "" {
		t.Fatal(got)
	}
	r.Evidence = nil
	got := r.finish(`{"answer":"done","evidence":[],"remaining":[]}`, nil)
	if got.Status != "incomplete" || got.Answer != "" || len(got.Remaining) != 1 {
		t.Fatal(got)
	}
}
