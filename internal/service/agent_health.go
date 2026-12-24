package service

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Read the typed subset needed by each check. In particular, failure details,
// shell output and log lines must never become instructions in later turns.
type healthSection[T any] struct {
	Data      *T
	Missing   []string
	Truncated bool
}

func (s healthSection[T]) complete() bool {
	return s.Data != nil && len(s.Missing) == 0 && !s.Truncated
}

type healthSnapshot struct {
	Connection healthSection[struct{ Reachable bool }]
	Host       healthSection[MonitorSample]
	Inodes     healthSection[[]inodeUsage]
	Container  healthSection[struct {
		State        string
		RestartCount *int
	}]
	Logs healthSection[string]
}

var healthLabelPattern = regexp.MustCompile(`^[\pL\pN._/@+-]{1,160}$`)

func healthLabel(value string) string {
	if !healthLabelPattern.MatchString(value) || SanitizeText(value) != value {
		return "…"
	}
	return value
}

func healthBytes(n uint64) string {
	for _, unit := range []struct {
		scale uint64
		name  string
	}{{1 << 40, "TiB"}, {1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n >= unit.scale {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(unit.scale), unit.name)
		}
	}
	return fmt.Sprintf("%d B", n)
}

type healthText bool

func (en healthText) phrase(zh, english string) string {
	if en {
		return english
	}
	return zh
}

func (en healthText) directory(raw string) (string, bool) {
	var scan healthSection[diagnosticDiskUsage]
	if json.Unmarshal([]byte(raw), &scan) != nil || scan.Data == nil || scan.Data.EntriesScanned <= 0 {
		return en.phrase("目录扫描无有效记录", "No usable directory scan"), false
	}
	d := scan.Data
	label := healthLabel(d.Directory)
	text := fmt.Sprintf(en.phrase("%s 已扫描 %d 项，占用 %s", "%s · %d entries scanned, %s allocated"), label, d.EntriesScanned, healthBytes(d.AllocatedBytes))
	if len(d.LargestFiles) > 0 {
		f := d.LargestFiles[0]
		text += fmt.Sprintf(en.phrase("，已扫描的最大文件 %s（逻辑大小 %s）", ", largest scanned file %s (%s logical size)"), healthLabel(f.Path), healthBytes(f.Size))
	}
	if len(d.SkippedMounts) > 0 {
		text += fmt.Sprintf(en.phrase("，跳过 %d 个跨设备挂载点", ", skipped %d other mounts"), len(d.SkippedMounts))
	}
	return text, scan.complete() && len(d.SkippedMounts) == 0 && validDiagnosticDirectory(d.Directory)
}

var healthErrorLine = regexp.MustCompile(`(?i)\b(error|fatal|exception|panic|failed|timeout|oom|refused)\b|timed out|out of memory|no space left|错误|失败|超时`)

func (en healthText) container(s healthSnapshot, args string) (string, bool) {
	d := s.Container.Data
	if d == nil || d.RestartCount == nil || *d.RestartCount < 0 {
		return en.phrase("缺少容器状态或重启次数", "Missing container state or restart count"), false
	}
	switch d.State {
	case "created", "running", "paused", "restarting", "removing", "exited", "dead":
	default:
		return en.phrase("无法识别容器状态", "Unknown container state"), false
	}
	var a diagnosticArguments
	_ = json.Unmarshal([]byte(args), &a)
	text := fmt.Sprintf(en.phrase("状态 %s，累计重启 %d 次", "State %s, %d restarts"), d.State, *d.RestartCount)
	if dockerContainerID.MatchString(a.ContainerID) {
		text = a.ContainerID[:12] + " · " + text
	}
	if s.Logs.Data == nil {
		if a.Window != nil || len(s.Logs.Missing) > 0 || s.Logs.Truncated {
			return text + en.phrase("，缺少所选时段的日志", ", logs unavailable for selected window"), false
		}
		return text + en.phrase("，未选择日志时段", ", no log window selected"), s.Container.complete()
	}
	total, hits := 0, 0
	for line := range strings.SplitSeq(*s.Logs.Data, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		total++
		if healthErrorLine.MatchString(line) {
			hits++
		}
	}
	text += fmt.Sprintf(en.phrase("，%d 行日志中 %d 行含错误关键词", ", %d log lines, %d with error keywords"), total, hits)
	return text, s.Container.complete() && s.Logs.complete()
}

// A single /proc/stat reading is a counter since boot, not a CPU rate.
func (en healthText) resources(s healthSnapshot, disk bool) (string, int, bool) {
	d := s.Host.Data
	if d == nil {
		return en.phrase("缺少主机快照", "Host snapshot unavailable"), -1, false
	}
	var parts []string
	ok := !s.Host.Truncated && !d.DiskIncomplete && (disk || s.Host.complete())
	if !disk {
		if len(d.LoadAverage) == 3 && len(d.CPUs) > 0 {
			parts = append(parts, fmt.Sprintf(en.phrase("负载（1/5/15 分钟）%.2f / %.2f / %.2f", "Load (1/5/15 min) %.2f / %.2f / %.2f"), d.LoadAverage[0], d.LoadAverage[1], d.LoadAverage[2]))
		} else {
			ok = false
			parts = append(parts, en.phrase("缺少负载或 CPU 计数", "Missing load or CPU counters"))
		}
		if d.MemoryTotal > 0 && d.MemoryUsed <= d.MemoryTotal {
			parts = append(parts, fmt.Sprintf(en.phrase("内存 %s / %s（%.1f%%）", "Memory %s / %s (%.1f%%)"), healthBytes(d.MemoryUsed), healthBytes(d.MemoryTotal), 100*float64(d.MemoryUsed)/float64(d.MemoryTotal)))
		} else {
			ok = false
			parts = append(parts, en.phrase("缺少内存数据", "Memory unavailable"))
		}
	}
	peak := -1
	var mount string
	var free uint64
	for _, f := range d.Disks {
		if f.Total == 0 || f.Available > f.Total || f.Mount == "" || f.UsedPercent < 0 || f.UsedPercent > 100 {
			ok = false
			continue
		}
		if f.UsedPercent > peak || f.UsedPercent == peak && f.Available < free {
			peak, mount, free = f.UsedPercent, f.Mount, f.Available
		}
	}
	if peak >= 0 {
		parts = append(parts, fmt.Sprintf(en.phrase("空间使用率最高 %s %d%%，可用 %s", "Peak disk usage %s %d%%, %s available"), healthLabel(mount), peak, healthBytes(free)))
		if free == 0 {
			parts = append(parts, en.phrase("可用空间已耗尽，请先检查增长最快的目录", "No space available. Check growing directories first."))
		}
	} else {
		ok = false
		parts = append(parts, en.phrase("缺少磁盘容量数据", "Disk capacity unavailable"))
	}
	if disk {
		inodePeak := -1
		if s.Inodes.Data != nil {
			for _, f := range *s.Inodes.Data {
				if f.Total == 0 || f.Free > f.Total || f.Mount == "" || f.UsedPercent < 0 || f.UsedPercent > 100 {
					ok = false
					continue
				}
				if f.UsedPercent > inodePeak || f.UsedPercent == inodePeak && f.Free < free {
					inodePeak, mount, free = f.UsedPercent, f.Mount, f.Free
				}
			}
		}
		if inodePeak >= 0 {
			parts = append(parts, fmt.Sprintf(en.phrase("inode 使用率最高 %s %d%%，剩余 %d", "Peak inode usage %s %d%%, %d free"), healthLabel(mount), inodePeak, free))
			if free == 0 {
				parts = append(parts, en.phrase("inode 已耗尽，请排查小文件堆积", "Out of inodes. Check for large numbers of small files."))
			}
		} else {
			parts = append(parts, en.phrase("缺少 inode 数据", "Inode usage unavailable"))
		}
		ok = ok && inodePeak >= 0 && s.Inodes.complete()
	}
	if d.CollectedAt != nil {
		parts = append(parts, d.CollectedAt.UTC().Format(time.RFC3339))
	}
	return strings.Join(parts, " · "), peak, ok
}

func healthReport(kind string, evidence []AgentEvidence) (answer string, complete bool) {
	kind, english := strings.CutSuffix(kind, "-en")
	en := healthText(english)
	if len(evidence) == 0 {
		return en.phrase("没有可用的检查记录，请检查资源授权。", "No observations. Check resource access."), false
	}
	var lines []string
	complete = true
	peak, count := -1, 0
	var busiest string
	for _, e := range evidence {
		source := healthLabel(e.Source.ServerID)
		raw, args := e.Content, ""
		if e.View != nil {
			args = e.View.Arguments
			if e.View.Snapshot != "" {
				raw = e.View.Snapshot
			}
		}
		text, ok := en.phrase("缺少可用数据", "No usable data"), false
		switch {
		case e.Status != ToolSucceeded && e.Tool != diagnosticDiskTool:
			text = en.phrase("读取失败", "Read failed")
		case e.Tool == diagnosticDiskTool && (kind == "directory" || kind == "disk"):
			text, ok = en.directory(raw)
		case e.Tool == diagnosticHostTool:
			var s healthSnapshot
			if json.Unmarshal([]byte(raw), &s) == nil && s.Connection.complete() && s.Connection.Data.Reachable {
				switch kind {
				case "container":
					text, ok = en.container(s, args)
				case "host", "disk":
					var usage int
					text, usage, ok = en.resources(s, kind == "disk")
					if usage >= 0 {
						count++
					}
					if usage > peak {
						peak, busiest = usage, source
					}
				}
			}
		}
		if !ok || e.Status != ToolSucceeded || e.Truncated || e.Cursor != "" || e.ID == "" || e.Source.ServerID == "" {
			complete = false
			text += " · " + en.phrase("数据不完整", "Partial data")
		}
		lines = append(lines, fmt.Sprintf("[%s] %s · %s", healthLabel(e.ID), source, text))
	}
	if count > 1 {
		lines = append(lines, fmt.Sprintf(en.phrase("已采集的挂载点中，%s 的空间使用率最高（%d%%）。", "Highest sampled disk usage on %s (%d%%)."), busiest, peak))
	}
	switch kind {
	case "host":
		lines = append(lines, en.phrase("单次采样无法判断 CPU 使用率变化，请对照监控趋势。", "Check monitoring trends for CPU usage changes."))
	case "container":
		lines = append(lines, en.phrase("请对照容器事件和同一时段的日志确认原因。", "Compare container events with logs from the same window."))
	case "disk", "directory":
		lines = append(lines, en.phrase("清理前请核对文件归属、保留规则与备份。", "Check ownership, retention and backups before cleanup."))
	}
	return strings.Join(lines, "\n"), complete
}
