package service

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Collection is a desktop opt-in for the current selection. Only tool handles
// already granted to this diagnosis can be used. Never parse log text as a goal.
type diagnosticSelection struct {
	Collect    bool `json:"collect"`
	Containers []struct {
		WorkspaceID string            `json:"workspaceId"`
		ContainerID string            `json:"containerId"`
		Window      *diagnosticWindow `json:"window"`
	} `json:"containers"`
}

// Match explicit projections only. No SQL, filters or expressions are executed.
var projectionRequest = regexp.MustCompile(`(?i)(?:plan for |执行计划[ ：:]*)([a-z_][a-z0-9_]*)[ ]*(?:columns |字段[ ：:]*)([a-z0-9_]+(?:(?: *, *| and |、|和)[a-z0-9_]+)*) +(?:with +)?limit +([0-9]{1,5})(?:[.。\s]|$)`)

// For SQL requests accept only a complete, simple projection. The database
// tool rebuilds its own read-only statement from the validated identifiers.
var explainProjection = regexp.MustCompile(`(?i)^\s*explain\s+select\s+([a-z_][a-z0-9_]*(?:\s*,\s*[a-z_][a-z0-9_]*)*)\s+from\s+([a-z_][a-z0-9_]*)\s+limit\s+([0-9]{1,5})\s*;?\s*$`)
var columnSeparator = regexp.MustCompile(`(?i) *(?:,|、|，|和) *| +and +`)

// Require the table, count and columns together. Decline filters, joins and
// sorting: silently dropping them would explain a different query.
var chineseProjection = regexp.MustCompile(`(?i)^(?:(?:帮我|请|看看|查看|分析|检查|一下|[一-鿿]{0,12}表) *)*([a-z_][a-z0-9_]*) *(?:表 *)?(?:取|查询|读取|查)?前 *([0-9]{1,5}|[一二三四五六七八九十]) *(?:条|行)(?:记录|数据)?的?执行计划[，,：: ]+(?:只查|仅查|只取|查询|列|字段) *([a-z_][a-z0-9_]*(?: *(?:,|、|，|和) *[a-z_][a-z0-9_]*)*) *(?:[一二两三四五六七八九十0-9]+列)?[。？，,？? ]*(?:(?:有没有|是否|会不会)(?:使用|用到|用|走)索引[？?。]?)?$`)

func requestedProjection(goal string) *toolDatabaseSelect {
	goal = strings.TrimSpace(goal)
	if strings.Contains(goal, "不要") || strings.Contains(goal, "禁止") || strings.Contains(goal, "不用") {
		return nil
	}
	var table, columns, count string
	switch {
	case explainProjection.MatchString(goal):
		sql := explainProjection.FindStringSubmatch(goal)
		table, columns, count = sql[2], strings.Join(strings.Fields(sql[1]), ""), sql[3]
	case chineseProjection.MatchString(goal):
		fields := chineseProjection.FindStringSubmatch(goal)
		table, columns, count = fields[1], fields[3], fields[2]
		if n := slices.Index([]rune("一二三四五六七八九十"), []rune(count)[0]); n >= 0 {
			count = strconv.Itoa(n + 1)
		}
	case projectionRequest.MatchString(goal):
		fields := projectionRequest.FindStringSubmatch(goal)
		table, columns, count = fields[1], fields[2], fields[3]
	default:
		return nil
	}
	limit, err := strconv.Atoi(count)
	if err != nil || limit <= 0 {
		return nil
	}
	projection := toolDatabaseSelect{toolDatabaseTable: toolDatabaseTable{Table: table}, Columns: columnSeparator.Split(columns, -1), Limit: limit}
	if projection.validate() != nil {
		return nil
	}
	return &projection
}

func (scope agentScope) observations(goal, selected string, handles []string) []agentAction {
	var selection diagnosticSelection
	if json.Unmarshal([]byte(selected), &selection) != nil || !selection.Collect || len(selection.Containers) > agentMaxResources {
		return nil
	}
	var plan []agentAction
	add := func(handle, name string, params any) {
		tool, ok := scope.resources[handle].tools[name]
		if !ok || tool.need != 0 || tool.peerKind != "" || tool.change != nil || len(plan) >= agentMaxResources {
			return
		}
		raw, _ := json.Marshal(params)
		if _, err := tool.prepare(raw); err != nil {
			return
		}
		if slices.ContainsFunc(plan, func(a agentAction) bool {
			return a.Name == name && a.Resource == handle && string(a.Arguments) == string(raw)
		}) {
			return
		}
		plan = append(plan, agentAction{Name: name, Resource: handle, Arguments: raw})
	}
	// Only proactively read when the user has not asked to avoid collection.
	if strings.Contains(goal, "不要") || strings.Contains(goal, "禁止") || strings.Contains(goal, "不用") || strings.Contains(strings.ToLower(goal), "do not collect") {
		return nil
	}
	slow := strings.Contains(goal, "慢查询") || strings.Contains(strings.ToLower(goal), "slow quer") || waitQuestion.MatchString(goal)
	projection := requestedProjection(goal)
	for _, handle := range handles {
		r := scope.resources[handle].Resource
		switch r.Kind {
		case ToolWorkspaceResource:
			for _, item := range selection.Containers {
				if item.WorkspaceID != r.ResourceID || !dockerContainerID.MatchString(item.ContainerID) {
					continue
				}
				params := diagnosticArguments{ContainerID: item.ContainerID, Window: item.Window}
				if params.Window != nil && params.Window.From.Equal(params.Window.Until) {
					params.Window = &diagnosticWindow{From: item.Window.From.Add(-time.Minute), Until: item.Window.Until}
				}
				if validateDiagnosticArguments(params) != nil {
					params.Window = nil
				}
				add(handle, diagnosticHostTool, params)
			}
			if len(selection.Containers) == 0 && (strings.Contains(goal, "检查服务器状态") || strings.Contains(goal, "Check server status") ||
				strings.Contains(strings.ToLower(goal), "cpu 使用率") || strings.Contains(goal, "CPU使用率")) {
				add(handle, diagnosticHostTool, struct{}{})
			}
			if len(selection.Containers) == 0 && (strings.Contains(goal, "排查磁盘占用") || strings.Contains(goal, "Check disk usage")) {
				add(handle, diagnosticHostTool, diagnosticArguments{Inodes: true})
			}
		case ToolDirectoryResource:
			if strings.Contains(goal, "排查磁盘占用") || strings.Contains(goal, "Check disk usage") {
				add(handle, diagnosticDiskTool, struct{}{})
			}
		case ToolDatabaseResource:
			if slow || len(selection.Containers) > 0 {
				add(handle, "database.slow_queries", toolDatabaseSlowQueries{IncludeActive: true})
			}
			if projection != nil {
				add(handle, "database.explain", *projection)
			}
		}
	}
	return plan
}

// Start independent reads in bounded batches, consume results in input order
// so evidence IDs stay deterministic even when the database responds first.
func collectObservations(ctx context.Context, session *ToolSession, scope agentScope, plan []agentAction, result *AgentRunResult, seen map[string]bool, timeout time.Duration, notify func(agentAction)) (bool, error) {
	local := false
	for start := 0; start < len(plan); start += 4 {
		batch := plan[start:min(start+4, len(plan))]
		calls := make([]ToolCall, len(batch))
		batchCtx, cancel := context.WithTimeout(ctx, timeout)
		for i, action := range batch {
			notify(action)
			call, err := session.Start(batchCtx, ToolRequest{Name: action.Name, Resource: action.Resource, Arguments: action.Arguments, TaskID: result.TaskID})
			if err != nil {
				cancel()
				return local, err
			}
			raw, _ := json.Marshal(action)
			_, key, _ := decodeAgentAction(string(raw))
			seen[key] = true
			calls[i] = call
		}
		for i, call := range calls {
			action := batch[i]
			value := awaitAgentTool(batchCtx, call)
			local = local || value.localOnly
			e := makeAgentEvidence(fmt.Sprintf("E%d", len(result.Evidence)+1), call.ID, action, value, scope.resources[action.Resource].Resource)
			e.View = makeAgentEvidenceView(action, value, ToolResource{})
			result.Evidence = append(result.Evidence, e)
			if value.Status == ToolCanceled || batchCtx.Err() != nil {
				err := batchCtx.Err()
				if err == nil {
					err = value.Err
				}
				if err == nil {
					err = context.Canceled
				}
				cancel()
				return local, err
			}
		}
		cancel()
	}
	return local, nil
}

func diagnosisSummaryPrompt(prompt string) string {
	var payload map[string]json.RawMessage
	if json.Unmarshal([]byte(prompt), &payload) != nil {
		return prompt
	}
	for _, k := range []string{"resources", "toolGuidance", "verificationPending", "remaining", "userEditedPlan"} {
		delete(payload, k)
	}
	// Decode nested tool content so small models see actual values, not
	// JSON strings containing another layer of escaped JSON.
	var evidence []AgentEvidence
	if json.Unmarshal(payload["evidence"], &evidence) == nil {
		if facts := databaseObservationFacts(evidence).lines; len(facts) > 0 {
			payload["observedFacts"], _ = json.Marshal(facts)
		}
		observations := make([]map[string]any, 0, len(evidence))
		for _, e := range evidence {
			var content any
			if json.Unmarshal([]byte(e.Content), &content) != nil {
				content = e.Content
			}
			if e.Tool == "database.explain" {
				var query DatabaseQueryResult
				if json.Unmarshal([]byte(e.Content), &query) == nil && len(query.Rows) == 1 && len(query.Rows[0]) == 1 && query.Rows[0][0] != nil {
					if nodes := diagnosticPlanNodes(*query.Rows[0][0]); len(nodes) > 0 {
						content = map[string]any{"planNodesInTraversalOrder": nodes, "scope": "node names and relations only; full plan available on desktop"}
					}
				}
			}
			observations = append(observations, map[string]any{"id": e.ID, "tool": e.Tool, "source": e.Source.ResourceID, "at": e.At, "status": e.Status, "error": e.Error, "truncated": e.Truncated, "data": content})
		}
		payload["evidence"], _ = json.Marshal(observations)
	}
	data, _ := json.Marshal(payload)
	return string(data)
}

// PostgreSQL plan cells also include estimates, internal pagination limits
// and costs. Keep a compact tree index for local summarization; the original
// plan remains available for independent review in the evidence card.
type diagnosticPlanNode struct {
	Kind     string `json:"Node Type"`
	Relation string `json:"Relation Name,omitempty"`
	Depth    int    `json:"depth"`
}

func diagnosticPlanNodes(raw string) []diagnosticPlanNode {
	type node struct {
		Kind     string `json:"Node Type"`
		Relation string `json:"Relation Name"`
		Children []node `json:"Plans"`
	}
	var plans []struct{ Plan node }
	if json.Unmarshal([]byte(raw), &plans) != nil || len(plans) != 1 {
		return nil
	}
	var rows []diagnosticPlanNode
	var visit func(node, int)
	visit = func(n node, depth int) {
		if n.Kind == "" {
			return
		}
		rows = append(rows, diagnosticPlanNode{Kind: n.Kind, Relation: n.Relation, Depth: depth})
		for _, child := range n.Children {
			visit(child, depth+1)
		}
	}
	visit(plans[0].Plan, 0)
	return rows
}

// A small model may cite the right evidence but invert a finding (e.g. claim
// that a plan has no Limit). Retain exact machine observations separately
// from the interpretation and withhold an ungrounded database summary.
type databaseFacts struct {
	lines  []string
	values []string
	fields map[string]map[string][]string
}

func databaseObservationFacts(evidence []AgentEvidence) databaseFacts {
	facts := databaseFacts{fields: make(map[string]map[string][]string)}
	for _, e := range evidence {
		if e.Status != ToolSucceeded || e.Truncated {
			continue
		}
		var observed []string
		fields := map[string][]string{}
		add := func(name, value string) {
			observed = append(observed, value)
			fields[name] = append(fields[name], value)
		}
		switch e.Tool {
		case "database.slow_queries":
			var data struct {
				Server struct{ Active []struct{ State string } }
			}
			if json.Unmarshal([]byte(e.Content), &data) != nil {
				continue
			}
			for _, entry := range data.Server.Active {
				if entry.State != "" && !slices.Contains(observed, entry.State) {
					add("state", entry.State)
				}
			}
		case "database.explain":
			var query DatabaseQueryResult
			if json.Unmarshal([]byte(e.Content), &query) != nil || len(query.Rows) != 1 || len(query.Rows[0]) != 1 || query.Rows[0][0] == nil {
				continue
			}
			for _, node := range diagnosticPlanNodes(*query.Rows[0][0]) {
				add("node", node.Kind)
				if node.Relation != "" {
					add("table", node.Relation)
				}
			}
		}
		if len(observed) > 0 {
			facts.lines = append(facts.lines, fmt.Sprintf("%s · %s · %s", e.ID, e.Tool, strings.Join(observed, " / ")))
			facts.values = append(facts.values, observed...)
			facts.fields[e.ID] = fields
		}
	}
	return facts
}

func missingDatabaseFacts(evidence []AgentEvidence, answer string) []string {
	facts := databaseObservationFacts(evidence)
	for _, v := range facts.values {
		if !strings.Contains(answer, v) {
			return facts.lines
		}
	}
	return nil
}

// Use only the already redacted prompt and preserve IDs. A failed, compacted
// or unrelated read still needs the full summary context.
func databaseExtractionPrompt(prompt string, count int) (string, bool) {
	var input struct {
		Goal     string
		Evidence []AgentEvidence
	}
	if json.Unmarshal([]byte(prompt), &input) != nil || count == 0 || len(input.Evidence) != count {
		return "", false
	}
	facts := databaseObservationFacts(input.Evidence)
	if len(facts.fields) != count {
		return "", false
	}
	raw, _ := json.Marshal(map[string]any{"goal": input.Goal, "observations": facts.fields})
	return string(raw), true
}
