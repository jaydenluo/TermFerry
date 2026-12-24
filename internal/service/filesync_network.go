package service

import (
	"context"
	"time"

	"termferry/internal/filesync"
)

// transferMeter tracks logical file bytes, excluding pauses and resumed prefixes.
// It is read and updated under fileSyncState.mu.
type transferMeter struct {
	start, sample, paused time.Time
	last                  int64
}

func (m *transferMeter) update(p *filesync.Progress, now time.Time) {
	if m.start.IsZero() {
		return
	}
	if !m.paused.IsZero() {
		now = m.paused
	}
	done := max(0, p.Bytes-p.Resumed)
	if elapsed := now.Sub(m.start).Seconds(); elapsed > 0 {
		p.Average = int64(float64(done) / elapsed)
	}
	if elapsed := now.Sub(m.sample).Seconds(); elapsed >= 0.45 {
		p.Speed = int64(float64(max(0, done-m.last)) / elapsed)
		m.sample, m.last = now, done
	}
	p.ETA = 0
	if p.Average > 0 && p.Bytes < p.TotalBytes {
		p.ETA = 1 + (p.TotalBytes-p.Bytes-1)/p.Average
	}
}
func (m *transferMeter) pause(paused bool, now time.Time) {
	if m.start.IsZero() {
		return
	}
	if paused && m.paused.IsZero() {
		m.paused = now
	}
	if !paused && !m.paused.IsZero() {
		delay := now.Sub(m.paused)
		m.start = m.start.Add(delay)
		m.sample = m.sample.Add(delay)
		m.paused = time.Time{}
	}
}

// A second connection is optional. Never repeat an interactive login or
// accept a different server key, account or root to increase throughput.
func (s *Service) extraSyncTree(ctx context.Context, endpoint filesync.Endpoint, original *syncTree) *syncTree {
	if endpoint.ServerID == "" || original.host == "" {
		return nil
	}
	server, err := s.servers.Get(endpoint.ServerID)
	if err != nil || server.Connection.AuthMode != "key" || server.HostKeyFingerprint != original.host {
		return nil
	}
	extra, err := s.openSyncTree(ctx, endpoint, nil)
	if err != nil {
		return nil
	}
	if extra.root != original.root || syncHostIdentity(extra) != syncHostIdentity(original) {
		extra.close()
		return nil
	}
	return extra
}
