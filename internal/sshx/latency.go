package sshx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ProbeLatency measures route setup and the target's SSH identification exchange.
func ProbeLatency(ctx context.Context, target Target) (time.Duration, error) {
	start := time.Now()
	conn, raw, stop, err := openRoute(ctx, targetAddress(target), target.Route, nil, nil)
	if err != nil {
		return 0, err
	}
	defer raw.Close()
	defer stop()
	if _, err := io.WriteString(conn, "SSH-2.0-TermFerryProbe\r\n"); err != nil {
		return 0, err
	}
	reader := bufio.NewReader(io.LimitReader(conn, 8192))
	for line := 0; line < 50; line++ {
		banner, err := reader.ReadString('\n')
		if err != nil {
			return 0, fmt.Errorf("未收到 SSH 协议响应: %w", err)
		}
		if strings.HasPrefix(banner, "SSH-2.0-") || strings.HasPrefix(banner, "SSH-1.99-") {
			return time.Since(start), nil
		}
	}
	return 0, errors.New("未收到有效的 SSH 协议响应")
}
