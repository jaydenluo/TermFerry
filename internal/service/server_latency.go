package service

import (
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

type ServerLatency struct {
	ServerID string `json:"serverId"`
	Millis   int64  `json:"millis"`
	Error    string `json:"error,omitempty"`
}

// ProbeServerLatency measures a direct TCP connection to each saved SSH endpoint.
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
			address := net.JoinHostPort(server.Host, strconv.Itoa(server.Port))
			start := time.Now()
			conn, err := net.DialTimeout("tcp", address, 3*time.Second)
			if err != nil {
				result.Error = err.Error()
				return
			}
			result.Millis = time.Since(start).Milliseconds()
			_ = conn.Close()
		})
	}
	probes.Wait()
	return results, nil
}
