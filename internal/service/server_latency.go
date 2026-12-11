package service

import (
	"context"
	"fmt"
	"sync"
	"time"

	"termferry/internal/sshx"
)

type ServerLatency struct {
	ServerID string `json:"serverId"`
	Millis   int64  `json:"millis"`
	Error    string `json:"error,omitempty"`
}

// ProbeServerLatency measures connection and SSH identification response time.
func (s *Service) ProbeServerLatency(ids []string) ([]ServerLatency, error) {
	if len(ids) > 8 {
		return nil, fmt.Errorf("每批最多探测八台服务器")
	}
	results := make([]ServerLatency, len(ids))
	var probes sync.WaitGroup
	for index, id := range ids {
		probes.Go(func() {
			result := &results[index]
			result.ServerID = id
			server, err := s.servers.Get(id)
			if err != nil {
				result.Error = err.Error()
				return
			}
			target, err := s.connectionTarget(server, nil)
			if err != nil {
				result.Error = err.Error()
				return
			}
			timeout := 3 * time.Second
			if target.Route != nil {
				timeout = 10 * time.Second
			}
			if target.Timeout > 0 && target.Timeout < timeout {
				timeout = target.Timeout
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			latency, err := sshx.ProbeLatency(ctx, target)
			if err != nil {
				result.Error = err.Error()
				return
			}
			result.Millis = latency.Milliseconds()
		})
	}
	probes.Wait()
	return results, nil
}
