package service

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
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
			address := net.JoinHostPort(server.Host, strconv.Itoa(server.Port))
			start := time.Now()
			conn, err := net.DialTimeout("tcp", address, 3*time.Second)
			if err != nil {
				result.Error = err.Error()
				return
			}
			defer conn.Close()
			if err := conn.SetDeadline(start.Add(3 * time.Second)); err != nil {
				result.Error = err.Error()
				return
			}
			if _, err := io.WriteString(conn, "SSH-2.0-TermFerryProbe\r\n"); err != nil {
				result.Error = err.Error()
				return
			}
			reader := bufio.NewReader(io.LimitReader(conn, 8192))
			for line := 0; line < 50; line++ {
				banner, err := reader.ReadString('\n')
				if err != nil {
					result.Error = fmt.Sprintf("未收到 SSH 协议响应: %v", err)
					return
				}
				if strings.HasPrefix(banner, "SSH-2.0-") || strings.HasPrefix(banner, "SSH-1.99-") {
					result.Millis = time.Since(start).Milliseconds()
					return
				}
			}
			result.Error = "未收到有效的 SSH 协议响应"
		})
	}
	probes.Wait()
	return results, nil
}
