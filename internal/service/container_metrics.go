package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const containerInterval = 30 * time.Second
const containerRetention = 7 * 24 * time.Hour

type containerCollector struct {
	cancel   context.CancelFunc
	workers  sync.WaitGroup
	wake     chan struct{}
	failures sync.Map
}

type ContainerSample struct {
	ID          string  `json:"id"`
	Time        int64   `json:"time"`
	Name        string  `json:"name"`
	Started     string  `json:"started"`
	CPU         float64 `json:"cpu"`
	Memory      int64   `json:"memory"`
	MemoryLimit int64   `json:"memoryLimit"`
	NetRX       int64   `json:"netRx"`
	NetTX       int64   `json:"netTx"`
	DiskRead    int64   `json:"diskRead"`
	DiskWrite   int64   `json:"diskWrite"`
}

type ContainerHost struct {
	WorkspaceID string            `json:"workspaceId"`
	Monitoring  bool              `json:"monitoring"`
	Latest      []ContainerSample `json:"latest"`
	Error       string            `json:"error"`
}

func (s *Service) startContainerCollector() {
	ctx, cancel := context.WithCancel(context.Background())
	collector := &s.containerCollector
	collector.cancel = cancel
	collector.wake = make(chan struct{}, 1)
	collector.workers.Go(func() {
		tick := time.NewTicker(containerInterval)
		defer tick.Stop()
		var pruned time.Time
		for ctx.Err() == nil {
			if time.Since(pruned) >= time.Hour {
				if _, err := s.db.SQL().ExecContext(ctx, "DELETE FROM container_samples WHERE ts < ?", time.Now().Add(-containerRetention).UnixMilli()); err == nil {
					pruned = time.Now()
				}
			}
			s.collectContainers(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-collector.wake:
			}
		}
	})
}

func (s *Service) containerWorkspaces() map[string]string {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	ids := make(map[string]string)
	for id, ws := range s.workspaces {
		if ws.disconnected {
			continue
		}
		old := s.workspaces[ids[ws.serverID]]
		if old == nil || ws.connected.After(old.connected) {
			ids[ws.serverID] = id
		}
	}
	return ids
}

func (s *Service) collectContainers(ctx context.Context) {
	var workers sync.WaitGroup
	slots := make(chan struct{}, 4)
	for serverID, id := range s.containerWorkspaces() {
		if ctx.Err() != nil {
			break
		}
		if s.settings.Get("container-monitor."+serverID, "") != "true" {
			continue
		}
		slots <- struct{}{}
		workers.Go(func() {
			defer func() { <-slots }()
			// Remote Docker or SSH failures leave gaps in the local timeline.
			if err := s.collectContainerWorkspace(ctx, id); err != nil {
				s.containerCollector.failures.Store(serverID, err.Error())
			} else {
				s.containerCollector.failures.Delete(serverID)
			}
		})
	}
	workers.Wait()
}

func (s *Service) SetContainerMonitoring(serverID string, enabled bool) error {
	if _, err := s.servers.Get(serverID); err != nil {
		return err
	}
	if err := s.settings.Set("container-monitor."+serverID, strconv.FormatBool(enabled)); err != nil {
		return err
	}
	if enabled {
		select {
		case s.containerCollector.wake <- struct{}{}:
		default:
		}
	}
	if !enabled {
		s.containerCollector.failures.Delete(serverID)
	}
	return nil
}

func containerEndpoint(id, host string, port int) string {
	return id + "|" + net.JoinHostPort(host, strconv.Itoa(port))
}

func (s *Service) containerSource(serverID string) (string, string, error) {
	server, err := s.servers.Get(serverID)
	if err != nil {
		return "", "", err
	}
	endpoint := containerEndpoint(serverID, server.Host, server.Port)
	workspaceID := s.containerWorkspaces()[serverID]
	if workspaceID != "" {
		ws, err := s.getWorkspace(workspaceID)
		if err == nil && containerEndpoint(serverID, ws.transferTarget.Host, ws.transferTarget.Port) == endpoint {
			return containerSourceID(endpoint, ws), workspaceID, nil
		}
	}
	var source string
	// Offline history is associated with the last sampled host at this endpoint.
	if err := s.db.SQL().QueryRow("SELECT id FROM container_sources WHERE endpoint = ? ORDER BY updated DESC LIMIT 1", endpoint).Scan(&source); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	return source, "", nil
}

func (s *Service) GetContainerHost(serverID string) (ContainerHost, error) {
	source, workspaceID, err := s.containerSource(serverID)
	if err != nil {
		return ContainerHost{}, err
	}
	result := ContainerHost{WorkspaceID: workspaceID, Monitoring: s.settings.Get("container-monitor."+serverID, "") == "true", Latest: []ContainerSample{}}
	if failure, ok := s.containerCollector.failures.Load(serverID); ok && result.Monitoring && workspaceID != "" {
		result.Error = failure.(string)
	}
	rows, err := s.db.SQL().Query(containerSampleColumns+" WHERE source = ? AND ts >= ? AND (container_id, ts) IN (SELECT container_id, max(ts) FROM container_samples WHERE source = ? GROUP BY container_id) ORDER BY ts DESC", source, time.Now().Add(-containerRetention).UnixMilli(), source)
	if err != nil {
		return result, err
	}
	result.Latest, err = scanContainerSamples(rows)
	return result, err
}

func (s *Service) GetContainerHistory(serverID, containerID string, minutes int) ([]ContainerSample, error) {
	if !dockerContainerID.MatchString(containerID) || minutes < 1 || minutes > int(containerRetention.Minutes()) {
		return nil, fmt.Errorf("容器历史查询参数无效")
	}
	source, _, err := s.containerSource(serverID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.SQL().Query(containerSampleColumns+" WHERE source = ? AND container_id = ? AND ts >= ? ORDER BY ts", source, containerID, time.Now().Add(-time.Duration(minutes)*time.Minute).UnixMilli())
	if err != nil {
		return nil, err
	}
	return scanContainerSamples(rows)
}

const containerSampleColumns = "SELECT container_id, ts, name, started, cpu, memory, memory_limit, net_rx, net_tx, disk_read, disk_write FROM container_samples"

func containerSourceID(endpoint string, ws *workspace) string {
	return endpoint + "|" + ws.hostKey + "|" + ws.transferTarget.User
}

func scanContainerSamples(rows *sql.Rows) ([]ContainerSample, error) {
	defer rows.Close()
	samples := []ContainerSample{}
	for rows.Next() {
		var sample ContainerSample
		if err := rows.Scan(&sample.ID, &sample.Time, &sample.Name, &sample.Started, &sample.CPU, &sample.Memory, &sample.MemoryLimit, &sample.NetRX, &sample.NetTX, &sample.DiskRead, &sample.DiskWrite); err != nil {
			return nil, err
		}
		samples = append(samples, sample)
	}
	return samples, rows.Err()
}

func (s *Service) collectContainerWorkspace(parent context.Context, workspaceID string) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	const marker = "TERMFERRY_DOCKER_STATS\n"
	const separator = "TERMFERRY_DOCKER_STARTS\n"
	command := "printf '\\n%s\\n' TERMFERRY_DOCKER_STATS; docker stats --no-stream --no-trunc --format '{{json .}}' || exit $?; " +
		"printf '%s\\n' TERMFERRY_DOCKER_STARTS; ids=$(docker ps -q --no-trunc) || exit $?; " +
		"if [ -n \"$ids\" ]; then docker inspect --type container --format '{{.Id}} {{.State.StartedAt}}' $ids; fi"
	output, err := readDockerOutput(ctx, ws.conn, command, 4<<20)
	if err != nil {
		return err
	}
	_, body, found := strings.Cut(output.Text, marker)
	stats, starts, complete := strings.Cut(body, separator)
	if !found || !complete || output.Truncated {
		return fmt.Errorf("Docker 采样数据不完整")
	}
	samples, err := parseContainerSamples(stats, starts, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	target := ws.transferTarget
	endpoint := containerEndpoint(target.ServerID, target.Host, target.Port)
	source := containerSourceID(endpoint, ws)
	tx, err := s.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, "INSERT INTO container_sources (id, endpoint, updated) VALUES (?, ?, ?) ON CONFLICT(id) DO UPDATE SET updated = excluded.updated", source, endpoint, now); err != nil {
		return err
	}
	for _, point := range samples {
		_, err := tx.ExecContext(ctx, "INSERT INTO container_samples (source, container_id, ts, name, started, cpu, memory, memory_limit, net_rx, net_tx, disk_read, disk_write) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			source, point.ID, point.Time, point.Name, point.Started, point.CPU, point.Memory, point.MemoryLimit, point.NetRX, point.NetTX, point.DiskRead, point.DiskWrite)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func parseContainerSamples(stats, starts string, timestamp int64) ([]ContainerSample, error) {
	epochs := make(map[string]string)
	for _, line := range strings.Split(starts, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && dockerContainerID.MatchString(fields[0]) {
			epochs[fields[0]] = fields[1]
		}
	}
	var samples []ContainerSample
	for _, line := range strings.Split(strings.TrimSpace(stats), "\n") {
		if line == "" {
			continue
		}
		var row struct{ ID, Name, CPUPerc, MemUsage, NetIO, BlockIO string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, err
		}
		if epochs[row.ID] == "" {
			continue
		}
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(row.CPUPerc, "%"), 64)
		if err != nil || math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 {
			continue
		}
		memory, limit := dockerSizePair(row.MemUsage)
		rx, tx := dockerSizePair(row.NetIO)
		read, write := dockerSizePair(row.BlockIO)
		samples = append(samples, ContainerSample{ID: row.ID, Name: row.Name, Time: timestamp, Started: epochs[row.ID],
			CPU: cpu, Memory: memory, MemoryLimit: limit, NetRX: rx, NetTX: tx, DiskRead: read, DiskWrite: write})
	}
	return samples, nil
}

func dockerSizePair(value string) (int64, int64) {
	left, right, _ := strings.Cut(value, "/")
	return dockerSize(left), dockerSize(right)
}

func dockerSize(value string) int64 {
	value = strings.TrimSpace(value)
	i := strings.IndexFunc(value, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i < 0 {
		return -1
	}
	size, err := strconv.ParseFloat(value[:i], 64)
	unit := strings.ToLower(strings.TrimSpace(value[i:]))
	multiplier := map[string]float64{
		"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "pb": 1e15, "eb": 1e18,
		"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40, "pib": 1 << 50, "eib": 1 << 60,
	}[unit]
	if err != nil || multiplier == 0 || size*multiplier >= float64(math.MaxInt64) {
		return -1
	}
	return int64(math.Round(size * multiplier))
}
