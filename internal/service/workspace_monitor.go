package service

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/sshx"
)

// 通过现有 SSH 连接只读采集 Linux 计数器。限制 df 等待不可用挂载的时间。
const monitorCommand = `
export LC_ALL=C
[ "$(uname -s)" = Linux ] && [ -r /proc/stat ] && [ -r /proc/meminfo ] || exit 42
printf '\n@@system\n'
if [ -r /etc/os-release ]; then cat /etc/os-release; else uname -s; fi
printf '\n@@zone\n'
date '+%Z UTC%z'
printf '\n@@time\n'
date -u '+%Y-%m-%dT%H:%M:%SZ'
printf '\n@@uptime\n'
cat /proc/uptime
printf '\n@@load\n'
cat /proc/loadavg
printf '\n@@cpu\n'
sed -n '/^cpu/p' /proc/stat
printf '\n@@memory\n'
cat /proc/meminfo
printf '\n@@network\n'
cat /proc/net/dev
printf '\n@@disk\n'
if command -v timeout >/dev/null 2>&1; then
  timeout -k 1s 3s df -P -T -k -l -x tmpfs -x devtmpfs -x squashfs -x ramfs -x efivarfs 2>/dev/null || printf '\n@@disk_incomplete\n'
else
  printf '\n@@disk_incomplete\n'
fi
`

type MonitorCPU struct {
	Name  string `json:"name"`
	Total uint64 `json:"total"`
	Idle  uint64 `json:"idle"`
}

type MonitorNetwork struct {
	Name     string `json:"name"`
	Received uint64 `json:"received"`
	Sent     uint64 `json:"sent"`
}

type MonitorDisk struct {
	Mount       string `json:"mount"`
	Total       uint64 `json:"total"`
	Used        uint64 `json:"-"`
	Available   uint64 `json:"available"`
	UsedPercent int    `json:"usedPercent"`
}

type MonitorSample struct {
	System         string           `json:"system"`
	Zone           string           `json:"zone"`
	CollectedAt    *time.Time       `json:"collectedAt,omitempty"`
	Uptime         float64          `json:"uptime"`
	LoadAverage    []float64        `json:"loadAverage,omitempty"`
	CPUs           []MonitorCPU     `json:"cpus"`
	MemoryTotal    uint64           `json:"memoryTotal"`
	MemoryUsed     uint64           `json:"memoryUsed"`
	MemoryCache    uint64           `json:"memoryCache"`
	MemoryFree     uint64           `json:"memoryFree"`
	Network        []MonitorNetwork `json:"network"`
	Disks          []MonitorDisk    `json:"disks"`
	DiskIncomplete bool             `json:"diskIncomplete,omitempty"`
	memoryComplete bool
}

// GetWorkspaceMonitor 读取已连接 Linux 主机的监控指标。
func (s *Service) GetWorkspaceMonitor(workspaceID string) (*MonitorSample, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	return readMonitorSample(ws.conn)
}

type ServerMonitorResult struct {
	ServerID string         `json:"serverId"`
	Sample   *MonitorSample `json:"sample,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// GetServerMonitors 通过已保存的 SSH 凭据并行读取一小批主机的指标。
func (s *Service) GetServerMonitors(ids []string) ([]ServerMonitorResult, error) {
	if len(ids) > 4 {
		return nil, fmt.Errorf("每批最多采集四台服务器")
	}
	results := make([]ServerMonitorResult, len(ids))
	var group sync.WaitGroup
	for index, id := range ids {
		group.Go(func() {
			result := &results[index]
			result.ServerID = id
			sample, err := s.sampleServer(id)
			if err != nil {
				result.Error = err.Error()
				return
			}
			result.Sample = sample
		})
	}
	group.Wait()
	return results, nil
}

func (s *Service) sampleServer(id string) (*MonitorSample, error) {
	server, err := s.servers.Get(id)
	if err != nil {
		return nil, err
	}
	server, err = s.loginServer(server, "", "")
	if err != nil {
		return nil, err
	}
	if server.Connection.TimeoutMS == 0 || server.Connection.TimeoutMS > 5000 {
		server.Connection.TimeoutMS = 5000
	}
	conn, _, _, err := s.dialWorkspace(server, "", nil)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	timer := time.AfterFunc(6*time.Second, func() { _ = conn.Close() })
	defer timer.Stop()
	return readMonitorSample(conn)
}

func readMonitorSample(conn *ssh.Client) (*MonitorSample, error) {
	out, status, err := sshx.RunOn(conn, monitorCommand)
	if err != nil {
		return nil, err
	}
	if status == 42 {
		return nil, fmt.Errorf("监控需要 Linux 和可读取的 /proc 指标")
	}
	if status != 0 {
		return nil, fmt.Errorf("读取服务器指标失败（退出码 %d）", status)
	}
	sample := parseMonitor(out)
	if sample.MemoryTotal == 0 || len(sample.CPUs) == 0 {
		return nil, fmt.Errorf("服务器返回的监控数据不完整")
	}
	return sample, nil
}

func parseMonitor(output string) *MonitorSample {
	sample := &MonitorSample{
		System:  "Linux",
		CPUs:    []MonitorCPU{},
		Network: []MonitorNetwork{},
		Disks:   []MonitorDisk{},
	}
	number := func(value string) uint64 {
		parsed, _ := strconv.ParseUint(value, 10, 64)
		return parsed
	}
	memory := map[string]uint64{}
	section := ""
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "@@") {
			section = line[2:]
			if section == "disk_incomplete" {
				sample.DiskIncomplete = true
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch section {
		case "system":
			if value, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				if unquoted, err := strconv.Unquote(value); err == nil {
					value = unquoted
				}
				sample.System = strings.Trim(value, "\"'")
			}
		case "zone":
			sample.Zone = strings.TrimSpace(line)
		case "time":
			if value, err := time.Parse(time.RFC3339, fields[0]); err == nil {
				sample.CollectedAt = &value
			}
		case "uptime":
			sample.Uptime, _ = strconv.ParseFloat(fields[0], 64)
		case "load":
			if len(fields) >= 3 {
				for _, field := range fields[:3] {
					value, err := strconv.ParseFloat(field, 64)
					if err != nil {
						break
					}
					sample.LoadAverage = append(sample.LoadAverage, value)
				}
			}
		case "cpu":
			if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
				continue
			}
			cpu := MonitorCPU{Name: fields[0], Idle: number(fields[4])}
			if len(fields) >= 6 {
				cpu.Idle += number(fields[5])
			}
			// guest 和 guest_nice 已包含在 user / nice 里面。
			for _, field := range fields[1:min(len(fields), 9)] {
				cpu.Total += number(field)
			}
			sample.CPUs = append(sample.CPUs, cpu)
		case "memory":
			if len(fields) >= 2 {
				memory[strings.TrimSuffix(fields[0], ":")] = number(fields[1]) * 1024
			}
		case "network":
			name, counters, ok := strings.Cut(line, ":")
			values := strings.Fields(counters)
			name = strings.TrimSpace(name)
			if ok && len(values) >= 16 && name != "lo" {
				sample.Network = append(sample.Network, MonitorNetwork{Name: name, Received: number(values[0]), Sent: number(values[8])})
			}
		case "disk":
			// -P 固定列数，-T 提供文件系统类型。
			if len(fields) < 7 || !strings.HasSuffix(fields[5], "%") {
				continue
			}
			percent, err := strconv.Atoi(strings.TrimSuffix(fields[5], "%"))
			if err != nil {
				continue
			}
			// 按列取剩余内容，保留挂载路径中的空格。
			mount := strings.TrimSpace(line)
			for range 6 {
				index := strings.IndexAny(mount, " \t")
				mount = strings.TrimSpace(mount[index:])
			}
			switch fields[1] {
			case "overlay", "overlayfs", "aufs":
				// 容器内的根文件系统也可能是 overlay，仍需显示 / 的容量。
				if mount != "/" {
					continue
				}
			}
			total, totalErr := strconv.ParseUint(fields[2], 10, 54)
			diskUsed, usedErr := strconv.ParseUint(fields[3], 10, 54)
			if totalErr != nil || usedErr != nil {
				sample.DiskIncomplete = true
				continue
			}
			sample.Disks = append(sample.Disks, MonitorDisk{Mount: mount, Total: total * 1024, Used: diskUsed * 1024, Available: number(fields[4]) * 1024, UsedPercent: percent})
		}
	}
	sample.MemoryTotal = memory["MemTotal"]
	_, hasFree := memory["MemFree"]
	_, hasCache := memory["Cached"]
	sample.memoryComplete = sample.MemoryTotal != 0 && hasFree && hasCache
	sample.MemoryFree = min(memory["MemFree"], sample.MemoryTotal)
	cache := memory["Buffers"] + memory["Cached"] + memory["SReclaimable"]
	sample.MemoryCache = min(cache-min(cache, memory["Shmem"]), sample.MemoryTotal-sample.MemoryFree)
	sample.MemoryUsed = sample.MemoryTotal - sample.MemoryFree - sample.MemoryCache
	return sample
}
