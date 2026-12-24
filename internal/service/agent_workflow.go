package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type quickCheckKey struct{}

const inodeCommand = "LC_ALL=C df -Pi -l"

type inodeUsage struct {
	Mount       string `json:"mount"`
	Total       uint64 `json:"total"`
	Free        uint64 `json:"free"`
	UsedPercent int    `json:"usedPercent"`
}

func decodeInodes(raw []byte, section *diagnosticEvidence) error {
	var entries []inodeUsage
	_, lines, ok := strings.Cut(string(raw), "\n")
	if !ok {
		return errors.New("missing inode data")
	}
	skipped := false
	for _, line := range strings.Split(lines, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 6 || !strings.HasSuffix(fields[4], "%") {
			skipped = true
			continue
		}
		total, e1 := strconv.ParseUint(fields[1], 10, 64)
		free, e2 := strconv.ParseUint(fields[3], 10, 64)
		percent, e3 := strconv.Atoi(strings.TrimSuffix(fields[4], "%"))
		if e1 != nil || e2 != nil || e3 != nil || free > total || percent < 0 || percent > 100 {
			skipped = true
			continue
		}
		if total == 0 {
			continue
		}
		entries = append(entries, inodeUsage{strings.Join(fields[5:], " "), total, free, percent})
	}
	if len(entries) == 0 {
		return errors.New("inode counters unavailable")
	}
	if skipped {
		section.Missing = append(section.Missing, "some filesystem inode counters")
	}
	section.Data = entries
	return nil
}

// A quick check has no inference or fallback path. Validate the entire set
// before starting reads. Only the current desktop grant resolves a target.
func healthPlan(in AgentInput, scope agentScope, handles []string) ([]agentAction, error) {
	if len(handles) == 0 || len(handles) != len(scope.resources) {
		return nil, ErrToolDenied
	}
	kind := strings.TrimSuffix(in.Workflow, "-en")
	var selection struct {
		ContainerID string `json:"containerId"`
	}
	if kind == "container" {
		if len(handles) != 1 || decodeAgentJSON(in.Selected, &selection) != nil || !dockerContainerID.MatchString(selection.ContainerID) {
			return nil, errAgentInput
		}
	} else if in.Selected != "" {
		return nil, errAgentInput
	}
	var plan []agentAction
	for _, h := range handles {
		r := scope.resources[h]
		name, resource := diagnosticHostTool, ToolWorkspaceResource
		var args any = struct{}{}
		switch kind {
		case "host":
		case "disk":
			args = diagnosticArguments{Inodes: true}
		case "directory":
			name, resource = diagnosticDiskTool, ToolDirectoryResource
		case "container":
			end := time.Now().UTC()
			args = diagnosticArguments{ContainerID: selection.ContainerID, Window: &diagnosticWindow{From: end.Add(-15 * time.Minute), Until: end}}
		case "slow":
			name, resource = "database.slow_queries", ToolDatabaseResource
			args = toolDatabaseSlowQueries{IncludeActive: true}
		default:
			return nil, errAgentInput
		}
		tool, ok := r.tools[name]
		if !ok || r.Resource.Kind != resource || tool.need != 0 || tool.change != nil || tool.agentProcess || tool.peerKind != "" {
			return nil, ErrToolDenied
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		if _, err = tool.prepare(raw); err != nil {
			return nil, err
		}
		plan = append(plan, agentAction{Name: name, Resource: h, Arguments: raw})
	}
	return plan, nil
}

func runHealthCheck(ctx context.Context, in AgentInput, scope agentScope, session *ToolSession, handles []string, limits agentLimits, updates ...func(AgentUpdate)) (AgentRunResult, error) {
	result := AgentRunResult{Mode: AgentDiagnose, TaskID: uuid.NewString(), Status: "completed", Remaining: []string{}, Steps: []AgentPlanStep{}, Evidence: []AgentEvidence{}, Citations: []string{}}
	plan, err := healthPlan(in, scope, handles)
	if err != nil {
		return AgentRunResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, quickCheckKey{}, strings.TrimSuffix(in.Workflow, "-en")), limits.run)
	defer cancel()
	index := 0
	_, err = collectObservations(ctx, session, scope, plan, &result, map[string]bool{}, limits.tool, func(a agentAction) {
		index++
		if len(updates) > 0 && updates[0] != nil {
			updates[0](AgentUpdate{Phase: "reading", Tool: a.Name, Turn: index, Total: len(plan), Resource: scope.resources[a.Resource].Resource.ServerID})
		}
	})
	for _, e := range result.Evidence {
		result.Citations = append(result.Citations, e.ID)
	}
	en := strings.HasSuffix(in.Workflow, "-en")
	var complete bool
	if strings.TrimSuffix(in.Workflow, "-en") == "slow" {
		result.Answer, complete = slowReport(result.Evidence, en)
	} else {
		result.Answer, complete = healthReport(in.Workflow, result.Evidence)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return result.stop(agentErrorStatus(err), SanitizeText(err.Error()), nil), nil
	}
	if !complete || len(result.Evidence) != len(plan) {
		reason := "部分数据缺失，请核对证据中的来源、连接和读取权限后重新检查。"
		if en {
			reason = "Some observations are missing. Check the source, connection and read access before running again."
		}
		return result.stop("incomplete", reason, nil), nil
	}
	return result, nil
}

func slowReport(evidence []AgentEvidence, en bool) (string, bool) {
	var lines []string
	ok := len(evidence) > 0
	for _, e := range evidence {
		var sample struct {
			Server struct {
				Scope     string
				MinimumMS int
				Active    []struct{ DurationMS int64 }
			}
		}
		source := healthLabel(e.Source.ServerID)
		if e.Source.ServerID == "" {
			source = healthText(en).phrase("直连数据库", "Direct database")
		}
		if _, database, ok := strings.Cut(e.Source.ResourceID, "/"); ok {
			source += " / " + healthLabel(database)
		}
		label := e.ID + " · " + source + " · "
		s := &sample.Server
		if e.Status != ToolSucceeded || e.Truncated || json.Unmarshal([]byte(e.Content), &sample) != nil || s.Scope != "current_account" || s.MinimumMS != 1000 || s.Active == nil || len(s.Active) > 20 || slices.ContainsFunc(s.Active, func(a struct{ DurationMS int64 }) bool { return a.DurationMS < 1000 }) {
			lines = append(lines, label+healthText(en).phrase("未取得有效的慢查询快照", "Active query snapshot unavailable"))
			ok = false
			continue
		}
		longest := int64(0)
		for _, a := range s.Active {
			longest = max(longest, a.DurationMS)
		}
		summary := fmt.Sprintf(healthText(en).phrase("当前账号可见、已运行至少 1 秒的查询 %d 条（最多显示 20 条）", "Visible queries running for at least 1 s under this account: %d (up to 20)"), len(s.Active))
		if longest > 0 {
			summary += fmt.Sprintf(healthText(en).phrase("，最长 %d ms。请核对等待事件和执行计划。", " · longest %d ms. Review wait events and query plans."), longest)
		}
		lines = append(lines, label+summary)
	}
	return strings.Join(lines, "\n"), ok
}
