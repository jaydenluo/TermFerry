//go:build !windows

package service

import (
	"context"
	"testing"
	"time"
)

func TestRsyncLocalCancellationStopsChildProcesses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := localRsyncCommand(ctx, "sleep 30 & wait")
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("cancellation did not stop children promptly: %v, %v", err, time.Since(start))
	}
}
