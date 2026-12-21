package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newInspectionTestService(t *testing.T) *Service {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestInspectionBatchAndEdit(t *testing.T) {
	s := newInspectionTestService(t)
	rule := InspectionRule{Kind: "certificate", Target: "https://example.invalid", Threshold: 14, IntervalMinutes: 5}
	peer := rule
	peer.Kind = "latency"
	if err := s.AddInspections([]InspectionRule{rule, rule}); err == nil {
		t.Fatal("duplicate accepted")
	}
	if err := s.AddInspections([]InspectionRule{rule, peer}); err != nil {
		t.Fatal(err)
	}
	state, err := s.GetInspections()
	if err != nil || len(state.Checks) != 2 {
		t.Fatalf("partial batch or missing check: %v", err)
	}
	original := state.Checks[0].Rule
	if err := s.EditInspection(original, 10, 21); err != nil {
		t.Fatal(err)
	}
	if err := s.EditInspection(original, 11, 18); err == nil {
		t.Fatal("stale edit accepted")
	}
	state, err = s.GetInspections()
	if err != nil || state.Checks[0].Rule.Threshold != 21 || state.Checks[0].Rule.ID != original.ID {
		t.Fatal("edit lost")
	}
}

func TestInspectionHistoryReplay(t *testing.T) {
	start := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	state := InspectionState{}
	check := InspectionCheck{Rule: InspectionRule{Kind: "growth", Threshold: 25}}
	add := func(minutes int, sample InspectionSample, want string) {
		t.Helper()
		sample.At = start.Add(time.Duration(minutes) * time.Minute)
		sample = evaluateInspection(check, sample)
		if sample.Status != want {
			t.Fatalf("minute %d: %+v, want %s", minutes, sample, want)
		}
		state.record(&check, sample)
	}
	add(0, inspectionValue(100, ""), "watching")
	add(1, inspectionValue(102, ""), "watching")
	add(2, inspectionValue(98, ""), "watching")
	add(3, inspectionValue(140, ""), "alarm")
	add(4, inspectionValue(141, ""), "alarm")
	check.Open.Ignored = true
	add(5, inspectionUnavailable("offline", "ssh_unavailable"), "offline")
	add(6, InspectionSample{}, "no_data")
	add(7, InspectionSample{}, "no_data")
	if check.Open == nil || !check.Open.Ignored {
		t.Fatal("a sampling gap erased the active incident")
	}
	add(8, inspectionValue(101, ""), "healthy")
	var kinds []string
	for _, event := range state.Events {
		kinds = append(kinds, event.Kind)
	}
	if want := []string{"alarm", "unavailable", "unavailable", "data_resumed", "recovered"}; !slices.Equal(kinds, want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	add(24*60+20, inspectionValue(300, ""), "watching")
}

func TestInspectionScheduleAndRepair(t *testing.T) {
	id := strings.Repeat("f", 64)
	for _, tc := range []struct {
		name         string
		change       func(*InspectionState)
		fail         bool
		retestFailed bool
		starts       int
		paused       bool
	}{
		{name: "default notifications", change: func(s *InspectionState) { s.AutoRepair = false }},
		{name: "no grant", change: func(s *InspectionState) { s.Checks[0].Grant = nil }},
		{name: "expired", change: func(s *InspectionState) { s.Checks[0].Grant.ExpiresAt = s.Checks[0].Grant.GrantedAt.Add(time.Minute) }},
		{name: "frequency", change: func(s *InspectionState) { s.Checks[0].LastWrite = s.Checks[0].Grant.GrantedAt }},
		{name: "wrong action", change: func(s *InspectionState) { s.Checks[0].Grant.Action = "restart_container" }},
		{name: "wrong target", change: func(s *InspectionState) { s.Checks[0].Grant.TargetIdentity = "different" }, paused: true},
		{name: "success", starts: 1},
		{name: "write error", fail: true, starts: 1, paused: true},
		{name: "failed retest", retestFailed: true, starts: 1, paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInspectionTestService(t)
			ctx := t.Context()
			now := time.Now().UTC()
			rule := InspectionRule{ID: "one", Kind: "container", ServerID: "host-a", Target: id, IntervalMinutes: 1, Threshold: 1}
			err := s.updateInspections(func(state *InspectionState) error {
				state.AutoRepair = true
				state.Checks = []InspectionCheck{{Rule: rule, Grant: &InspectionGrant{
					Action: "start_container", CooldownMinutes: 5, GrantedAt: now, ExpiresAt: now.Add(time.Hour), TargetIdentity: "a",
				}}}
				if tc.change != nil {
					tc.change(state)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			starts, verifies, reads := 0, 0, 0
			running := inspectionValue(0, "container_running")
			running.identity = "a"
			stopped := inspectionValue(0, "container_exited")
			stopped.Status, stopped.identity = "stopped", "a"
			runner := inspectionRunner{
				service: s, now: func() time.Time { return now.Add(30 * time.Second) }, live: map[string]InspectionSample{},
				sample: func(_ context.Context, got InspectionRule) InspectionSample {
					if got != rule {
						t.Fatalf("sample target = %+v", got)
					}
					reads++
					if reads == 1 || reads == 3 {
						return running
					}
					return stopped
				},
				prepare: func(_ context.Context, got InspectionRule) (inspectionStart, error) {
					if got != rule {
						t.Fatalf("prepare target = %+v", got)
					}
					return inspectionStart{identity: "a", start: func(context.Context) error {
						starts++
						if tc.fail {
							return errors.New("simulated lost acknowledgement")
						}
						return nil
					}, retest: func(context.Context) InspectionSample {
						verifies++
						if tc.retestFailed {
							return stopped
						}
						return running
					}}, nil
				},
			}
			for _, offset := range []time.Duration{0, 5 * time.Second, 55 * time.Second, 5 * time.Second, time.Minute, time.Minute} {
				now = now.Add(offset)
				if err := runner.tick(ctx); err != nil {
					t.Fatal(err)
				}
			}
			state, err := s.GetInspections()
			if err != nil {
				t.Fatal(err)
			}
			check := state.find(rule.ID)
			failure := slices.ContainsFunc(state.Events, func(e InspectionEvent) bool { return e.Kind == "repair_failed" })
			if starts != tc.starts || verifies != tc.starts || reads != 4 || failure != tc.paused || check.Pending ||
				(check.Grant != nil && check.Grant.Paused != tc.paused) {
				t.Fatalf("starts=%d, verifies=%d, reads=%d, failure=%v, check=%+v", starts, verifies, reads, failure, check)
			}
			if tc.starts == 1 && !tc.paused && !slices.ContainsFunc(state.Events, func(e InspectionEvent) bool { return e.Kind == "repair_succeeded" }) {
				t.Fatal("missing verified start")
			}
		})
	}
}

func TestInspectionRestartAndRevocation(t *testing.T) {
	s := newInspectionTestService(t)
	now := time.Now().UTC()
	rule := InspectionRule{ID: "lost", Kind: "container", Target: strings.Repeat("b", 64), IntervalMinutes: 1}
	granted := now.Add(-time.Hour)
	err := s.updateInspections(func(state *InspectionState) error {
		state.AutoRepair = true
		state.Checks = []InspectionCheck{{Rule: rule, Grant: &InspectionGrant{
			Action: "start_container", CooldownMinutes: 5, GrantedAt: granted, ExpiresAt: now.Add(time.Hour), TargetIdentity: "a",
		}, Pending: true, LastWrite: now}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := inspectionRunner{service: s, now: func() time.Time { return now }, live: map[string]InspectionSample{},
		sample: func(context.Context, InspectionRule) InspectionSample {
			return inspectionUnavailable("stopped", "container_exited")
		},
		prepare: func(context.Context, InspectionRule) (inspectionStart, error) {
			t.Fatal("replayed write")
			return inspectionStart{}, nil
		},
	}
	if err := r.recover(); err != nil {
		t.Fatal(err)
	}
	if err := r.tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := s.GetInspections()
	if err != nil || state.Checks[0].Pending || !state.Checks[0].Grant.Paused || state.Events[0].Sample.Detail != "repair_interrupted" {
		t.Fatalf("recovery state = %+v, err=%v", state, err)
	}
	if err := s.IgnoreInspectionEvent(state.Checks[0].Open.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeInspectionStart(rule.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInspectionAutoRepair(false); err != nil {
		t.Fatal(err)
	}
	state, err = s.GetInspections()
	if err != nil || state.AutoRepair || state.Checks[0].Grant != nil || !state.Checks[0].Open.Ignored {
		t.Fatalf("revocation state = %+v, err=%v", state, err)
	}
}

func TestInspectionTLSProbe(t *testing.T) {
	var heads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			heads.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	ctx := t.Context()
	cert := sampleInspectionHTTPS(ctx, InspectionRule{Kind: "certificate", Target: server.URL})
	if cert.Value == nil || heads.Load() != 0 {
		t.Fatalf("TLS sample = %+v, HTTP requests = %d", cert, heads.Load())
	}
	rule := InspectionRule{Kind: "certificate", Threshold: *cert.Value}
	if got := evaluateInspection(InspectionCheck{Rule: rule}, cert); got.Status != "alarm" {
		t.Fatalf("certificate threshold = %+v", got)
	}
	latency := sampleInspectionLatency(ctx, server.URL, server.Client().Transport)
	if latency.Value == nil || *latency.Value <= 0 || latency.Status != "" || heads.Load() != 1 {
		t.Fatalf("latency sample = %+v, HEAD requests = %d", latency, heads.Load())
	}
	latency.At = time.Now()
	baseline := *latency.Value + 100
	history := InspectionCheck{Rule: InspectionRule{Kind: "latency", Threshold: 8000}}
	for minute := 1; minute <= 3; minute++ {
		history.Samples = append(history.Samples, InspectionSample{At: latency.At.Add(-time.Duration(minute) * time.Minute), Status: "healthy", Value: latency.Value})
	}
	latency.Value = &baseline
	if got := evaluateInspection(history, latency); got.Status != "alarm" || got.Baseline == nil {
		t.Fatalf("latency baseline = %+v", got)
	}

}

func TestInspectionDatabaseAndBackupProbes(t *testing.T) {
	ctx := t.Context()
	s := newInspectionTestService(t)
	path := filepath.Join(t.TempDir(), "database.sqlite")
	db, err := sql.Open("sqlite", sqliteDatabaseURI(path, "rwc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE sample (id INT)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	profile, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "isolated", Engine: DatabaseSQLite, LocalPath: path}})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.sampleInspection(ctx, InspectionRule{Kind: "database", Target: profile.ID}); got.Status != "healthy" {
		t.Fatalf("database = %+v", got)
	}
	backup := InspectionRule{Kind: "backup", Target: profile.ID}
	if got := s.sampleInspection(ctx, backup); got.Status != "no_data" {
		t.Fatalf("empty backup = %+v", got)
	}
	now := time.Now()
	for i, status := range []string{"failed", "succeeded"} {
		if err := s.saveDatabaseBackupJob(DatabaseBackupJob{ID: fmt.Sprint(i), ProfileID: profile.ID, Kind: "backup", Status: status, StartedAt: now.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
		want := []string{"alarm", "healthy"}[i]
		if got := s.sampleInspection(ctx, backup); got.Status != want {
			t.Fatalf("backup = %+v, want %s", got, want)
		}
	}
}

func TestInspectionSSHContainerProtocol(t *testing.T) {
	id := strings.Repeat("a", 64)
	var writes atomic.Int32
	conn := diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		switch {
		case command == "docker container start -- "+id:
			writes.Add(1)
		case strings.HasSuffix(command, " -- "+id) && strings.Contains(command, "docker container inspect --format "):
			state := "exited"
			if writes.Load() == 1 {
				state = "running"
			}
			_, _ = fmt.Fprintf(channel, "shell banner\nTERMFERRY_INSPECTION_CONTAINER\n{\"id\":%q,\"state\":%q,\"health\":\"\",\"restartCount\":0,\"startedAt\":\"2026-12-18T04:00:00Z\"}\n", id, state)
		default:
			t.Errorf("unexpected SSH command %q", command)
			return 1
		}
		return 0
	})
	ctx := t.Context()
	if got := sampleInspectionContainer(ctx, conn, id); got.Status != "stopped" || writes.Load() != 0 {
		t.Fatalf("read = %+v, writes=%d", got, writes.Load())
	}
	if err := startInspectionContainer(ctx, conn, id+"; echo bad"); err == nil || writes.Load() != 0 {
		t.Fatal("dispatched an invalid container target")
	}
	if err := startInspectionContainer(ctx, conn, id); err != nil {
		t.Fatal(err)
	}
	if got := sampleInspectionContainer(ctx, conn, id); got.Detail != "container_running" || writes.Load() != 1 {
		t.Fatalf("retest = %+v, writes=%d", got, writes.Load())
	}
}
