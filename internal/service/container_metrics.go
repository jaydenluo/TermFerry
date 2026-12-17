package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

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
	Throttled   int64   `json:"throttled"`
	OOMKills    int64   `json:"oomKills"`
}

// GetContainerWorkspaceID returns the most recent connected workspace for the server.
func (s *Service) GetContainerWorkspaceID(serverID string) string {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	var workspaceID string
	var newest *workspace
	for id, ws := range s.workspaces {
		if strings.HasPrefix(id, "db-tunnel-") {
			continue
		}
		if ws.serverID == serverID && !ws.disconnected && (newest == nil || ws.connected.After(newest.connected)) {
			workspaceID, newest = id, ws
		}
	}
	return workspaceID
}

// GetLiveContainerSamples reads Docker metrics without storing samples on the desktop.
func (s *Service) GetLiveContainerSamples(ctx context.Context, workspaceID string) ([]ContainerSample, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}

	const marker = "TERMFERRY_DOCKER_STATS\n"
	command := "printf '\\n%s\\n' TERMFERRY_DOCKER_STATS; docker stats --no-stream --no-trunc --format '{{json .}}'"
	output, err := readDockerOutput(ctx, ws.conn, command, 4<<20)
	if err != nil {
		return nil, err
	}
	_, stats, found := strings.Cut(output.Text, marker)
	if !found || output.Truncated {
		return nil, fmt.Errorf("Docker 采样数据不完整")
	}
	return parseContainerSamples(stats, time.Now().UnixMilli())
}

func parseContainerSamples(stats string, timestamp int64) ([]ContainerSample, error) {
	samples := []ContainerSample{}
	for _, line := range strings.Split(strings.TrimSpace(stats), "\n") {
		if line == "" {
			continue
		}
		var row struct{ ID, Name, CPUPerc, MemUsage, NetIO, BlockIO string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, err
		}
		if !dockerContainerID.MatchString(row.ID) {
			continue
		}
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(row.CPUPerc, "%"), 64)
		if err != nil || math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 {
			continue
		}
		memory, limit := dockerSizePair(row.MemUsage)
		rx, tx := dockerSizePair(row.NetIO)
		read, write := dockerSizePair(row.BlockIO)
		samples = append(samples, ContainerSample{ID: row.ID, Name: row.Name, Time: timestamp,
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
