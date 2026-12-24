package service

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Recognize concrete observations in the user's selected text only. Never
// interpret text from a log or a previous response as a request or a grant.
type selectionContext struct {
	References []struct{ Kind, Text string }
	History    []struct{ Goal, Answer string }
}

var (
	dfMount     = regexp.MustCompile(`^/[a-zA-Z0-9_./-]*$`)
	dfLabel     = regexp.MustCompile(`^/dev/[-a-zA-Z0-9_./]+$`)
	dfNumber    = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?[KMGTPE]?(?:i?B)?$`)
	upstreamURL = regexp.MustCompile(`(?i)upstream:\s*"?https?://[^/ "]+(?:/|$)`)
	addressLine = regexp.MustCompile(`上游地址[：:]\s*(\S+)`)
)

type mountUsage struct {
	path    string
	percent int
	inodes  bool
	free    string
}

// Require a df header or command so an arbitrary percentage in a log cannot
// be mistaken for disk usage. Keep inode and block statistics separate.
func parseMountUsage(text string) []mountUsage {
	var rows []mountUsage
	active, inode := false, false
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			active = false
			continue
		}
		if fields[0] == "$" {
			fields = fields[1:]
		}
		if len(fields) >= 2 && fields[0] == "df" {
			active = fields[1] == "-h" || fields[1] == "-i"
			inode = fields[1] == "-i"
			if len(fields) < 9 || !strings.HasSuffix(fields[2], ":") {
				continue
			}
			fields = fields[3:]
		}
		if len(fields) >= 5 && (fields[0] == "Filesystem" || fields[0] == "文件系统") {
			inode = slices.Contains(fields, "IUse%") || slices.Contains(fields, "Inodes")
			active = inode || slices.Contains(fields, "Use%") || slices.Contains(fields, "已用%")
			rows = slices.DeleteFunc(rows, func(r mountUsage) bool { return r.inodes == inode })
			continue
		}
		if !active {
			continue
		}
		if len(fields) != 6 || !dfLabel.MatchString(fields[0]) || !dfMount.MatchString(fields[5]) ||
			!dfNumber.MatchString(fields[1]) || !dfNumber.MatchString(fields[2]) || !dfNumber.MatchString(fields[3]) || !strings.HasSuffix(fields[4], "%") {
			return nil
		}
		pct, err := strconv.Atoi(strings.TrimSuffix(fields[4], "%"))
		if err != nil || pct < 0 || pct > 100 {
			return nil
		}
		rows = append(rows, mountUsage{fields[5], pct, inode, fields[3]})
	}
	return rows
}

func selectedObservation(goal, selected string) string {
	var ctx selectionContext
	if json.Unmarshal([]byte(selected), &ctx) != nil || len(ctx.References) > 1 {
		return ""
	}
	var text string
	if len(ctx.References) == 1 {
		ref := ctx.References[0]
		if ref.Kind != "terminal" && ref.Kind != "log" && ref.Kind != "metric" && ref.Kind != "container" {
			return ""
		}
		text = strings.TrimSpace(ref.Text)
		if strings.HasSuffix(text, "…") {
			return ""
		}
	}
	if strings.ContainsAny(goal, "\n;；") || len(goal) > 320 {
		return ""
	}
	has := func(terms ...string) bool {
		for _, v := range terms {
			if strings.Contains(goal, v) {
				return true
			}
		}
		return false
	}
	if has("修改", "执行", "重启", "删除", "清理", "并且", "然后", "修复", "更新") {
		return ""
	}
	if has("磁盘", "分区", "挂载", "文件系统", "No space left", "inode") {
		rows := parseMountUsage(text)
		if has("最满", "占用最高", "使用率最高", "使用率最大") && !has("剩余最少", "为什么", "原因", "命令", "建议", "如何", "怎么") {
			maxPct := -1
			var mounts []string
			for _, r := range rows {
				if r.inodes != strings.Contains(strings.ToLower(goal), "inode") || r.percent < maxPct {
					continue
				}
				if r.percent > maxPct {
					maxPct = r.percent
					mounts = nil
				}
				mounts = append(mounts, fmt.Sprintf("%s %d%%", r.path, r.percent))
			}
			if len(mounts) > 0 {
				return strings.Join(mounts, "、")
			}
		}
		if has("写", "No space left", "inode", "没有空间", "空间不足") && len(rows) == 2 {
			a, b := rows[0], rows[1]
			if a.inodes {
				a, b = b, a
			}
			if !a.inodes && b.inodes && a.path == b.path && a.percent < 100 && b.percent == 100 && b.free == "0" {
				return fmt.Sprintf("%s 的 inode 已耗尽（IUse%% 100%%，IFree 0），磁盘容量使用率为 %d%%。即使还有可用空间，也无法创建新文件。只读复查命令为 df -i %s。", b.path, a.percent, b.path)
			}
		}
	}
	if has("上游", "502", "upstream", "连不上", "拒绝连接") {
		addr := ""
		matches := upstreamURL.FindAllString(text, 2)
		if len(matches) == 1 {
			u, err := url.Parse(matches[0][strings.Index(strings.ToLower(matches[0]), "http"):])
			if err == nil && u.User == nil {
				addr = u.Host
			}
		} else if text == "" && len(ctx.History) > 0 && has("刚才", "前面", "上次", "上一个") {
			prev := ctx.History[len(ctx.History)-1]
			if m := addressLine.FindStringSubmatch(prev.Answer); m != nil {
				addr = m[1]
			}
		}
		if endpoint, err := netip.ParseAddrPort(addr); err == nil && endpoint.Addr().Zone() == "" && endpoint.Port() > 0 {
			if has("地址", "端口", "IP") && !has("查", "原因", "为什么", "下一步", "建议") {
				return endpoint.String()
			}
			if strings.Contains(text, "Connection refused") && has("502", "连不上", "拒绝连接") {
				return fmt.Sprintf("上游地址：%s\n日志显示连接被拒绝。先在 Nginx 所在的网络环境中用 ss -lnt 检查 %d 端口，再核对上游进程和代理地址。", endpoint, endpoint.Port())
			}
		}
	}
	if has("容器", "Docker", "docker") && has("退出", "终止", "被杀") && !has("解决", "建议", "怎么处理") {
		var state struct {
			OOMKilled bool
			Status    string
			ExitCode  *int
		}
		if _, line, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(text, "docker inspect ") {
			text = line
		}
		if json.Unmarshal([]byte(text), &state) == nil && state.Status == "exited" && state.OOMKilled && state.ExitCode != nil {
			return fmt.Sprintf("容器因内存不足被系统终止，依据是 OOMKilled=true，退出码为 %d。", *state.ExitCode)
		}
	}
	return ""
}

// Keep the answer to a single measurement grounded in the actual result.
// Broader requests, partial reads and unsupported engines stay in the agent loop.
func directDatabaseObservation(goal string, e AgentEvidence) string {
	if e.Status != ToolSucceeded || e.Truncated || e.CallID == "" || e.View == nil || e.ID == "" {
		return ""
	}
	switch e.Tool {
	case "database.explain":
		if !explainProjection.MatchString(goal) && !chineseProjection.MatchString(goal) {
			return ""
		}
		expected := requestedProjection(goal)
		var actual toolDatabaseSelect
		var result DatabaseQueryResult
		if expected == nil || json.Unmarshal([]byte(e.View.Arguments), &actual) != nil || expected.Table != actual.Table || expected.Limit != actual.Limit || !slices.Equal(expected.Columns, actual.Columns) ||
			json.Unmarshal([]byte(e.Content), &result) != nil || result.Truncated || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || result.Rows[0][0] == nil {
			return ""
		}
		nodes := diagnosticPlanNodes(*result.Rows[0][0])
		if len(nodes) == 0 || len(nodes) > 16 {
			return ""
		}
		var path []string
		scan := ""
		for _, n := range nodes {
			if n.Depth != len(path) {
				return ""
			}
			path = append(path, n.Kind)
			if n.Relation != actual.Table {
				continue
			}
			switch n.Kind {
			case "Seq Scan":
				scan = "顺序扫描，未使用索引扫描"
			case "Index Scan", "Index Only Scan":
				scan = "使用了索引扫描"
			case "Bitmap Heap Scan":
				if slices.ContainsFunc(nodes, func(item diagnosticPlanNode) bool { return item.Kind == "Bitmap Index Scan" }) {
					scan = "使用了位图索引扫描"
				}
			}
		}
		if scan != "" {
			return fmt.Sprintf("[%s] %s 的执行计划为 %s。%s。EXPLAIN 只显示计划，不能据此判断实际耗时。", e.ID, actual.Table, strings.Join(path, " → "), scan)
		}
	case "database.slow_queries":
		if !waitQuestion.MatchString(goal) {
			return ""
		}
		var data struct {
			Server struct {
				Scope     string
				MinimumMs int
				Active    []struct {
					State      string
					DurationMs int64
				}
			}
		}
		if json.Unmarshal([]byte(e.Content), &data) != nil || data.Server.Scope != "current_account" || data.Server.MinimumMs != 1000 {
			return ""
		}
		for _, sample := range data.Server.Active {
			if sample.DurationMs < 1000 {
				continue
			}
			switch sample.State {
			case "Timeout", "Lock", "LWLock", "IO", "IPC", "Client", "BufferPin", "Activity", "Extension":
				return fmt.Sprintf("[%s] 当前账号有查询处于等待状态，等待类型为 %s。采样时该查询已运行 %d 毫秒，这是查询总时长，无法据此判定查询失败。", e.ID, sample.State, sample.DurationMs)
			}
		}
	}
	return ""
}

var waitQuestion = regexp.MustCompile(`^(?:(?:请|帮我|查看|检查|分析|看看|一下|慢查询)[ ，,]*)*(?:当前账号|当前账户|目前|现在)?(?:有没有|是否有)(?:正在|在)?等待(?:中)?的(?:慢)?查询[？?，, ]*(?:请?引用证据)?[。？?]?$`)
var liveHostQuestion = regexp.MustCompile(`(?i)(现在|当前|实时|此刻|我的服务器).*(cpu|内存|进程|磁盘|负载)|(cpu|内存|进程|磁盘|负载).*(当前|现在|实时)`)

func needsHostEvidence(goal, selected string) bool {
	if !liveHostQuestion.MatchString(goal) || strings.Contains(goal, "如何") || strings.Contains(goal, "怎么") {
		return false
	}
	var input selectionContext
	if selected != "" && json.Unmarshal([]byte(selected), &input) != nil {
		return false
	}
	return !slices.ContainsFunc(input.References, func(ref struct{ Kind, Text string }) bool { return strings.TrimSpace(ref.Text) != "" })
}
