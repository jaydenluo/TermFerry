package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Registration is simulated. Scheduling, locks, notification callbacks and
// SQLite are real, with the worker in a separate, time-bounded test process.
type fixtureInspectionHost struct {
	t          *testing.T
	dir        string
	registered bool
	launches   int
	exit       chan error
	stop       func()
	launchErr  error
}

func (h *fixtureInspectionHost) Register() error { h.registered = true; return nil }
func (h *fixtureInspectionHost) Remove() error   { h.registered = false; return nil }
func (h *fixtureInspectionHost) Launch() error {
	if h.launchErr != nil {
		return h.launchErr
	}
	cmd := exec.CommandContext(h.t.Context(), os.Args[0], "-test.run=^TestInspectionWorkerProcess$")
	cmd.Env = append(os.Environ(), "TERMFERRY_TEST_INSPECTION_DIR="+h.dir)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	h.stop = func() {
		if err := os.WriteFile(filepath.Join(h.dir, "fixture-stop"), nil, 0600); err != nil {
			h.t.Fatal(err)
		}
	}
	h.launches++
	exit := make(chan error, 1)
	h.exit = exit
	go func() { exit <- cmd.Wait() }()
	return nil
}

func TestInspectionWorkerProcess(t *testing.T) {
	dir := os.Getenv("TERMFERRY_TEST_INSPECTION_DIR")
	if dir == "" {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
				if os.Remove(filepath.Join(dir, "fixture-stop")) == nil {
					cancel()
					return
				}
			}
		}
	}()
	if err := RunInspectionBackground(ctx, dir, func(notices []InspectionNotice) {
		if err := os.WriteFile(filepath.Join(dir, "fixture-notice"), []byte(notices[0].Kind), 0600); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *fixtureInspectionHost) waitExit() {
	h.t.Helper()
	select {
	case err := <-h.exit:
		if err != nil {
			h.t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatal("worker did not exit")
	}
}

func waitInspection(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("inspection condition timed out")
}

func TestInspectionBackgroundHandover(t *testing.T) {
	dir := t.TempDir()
	host := &fixtureInspectionHost{dir: dir, t: t}
	open := func() *Service {
		s, err := New(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	desktop := open()
	// Separate observer can read the store after the desktop has actually closed.
	observer := open()
	defer observer.Close()
	configure := func(action string) {
		t.Helper()
		if err := observer.ConfigureInspectionBackground(host, action); err != nil {
			t.Fatal(err)
		}
	}
	status := func() InspectionBackground {
		st, err := observer.InspectionBackground()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	check := func() InspectionCheck {
		state, err := observer.GetInspections()
		if err != nil {
			t.Fatal(err)
		}
		return state.Checks[0]
	}
	configure("resume")
	if status() != (InspectionBackground{}) || host.launches != 0 {
		t.Fatal("not opt-in")
	}
	if err := desktop.updateInspections(func(state *InspectionState) error {
		state.Checks = []InspectionCheck{{Rule: InspectionRule{ID: "fixture", Kind: "disk", ServerID: "deleted", Target: "/", IntervalMinutes: 1, Threshold: 90}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	desktop.StartInspections(t.Context(), nil)
	waitInspection(t, func() bool { return len(check().Samples) == 1 })
	configure("enable")
	configure("enable")
	if !host.registered || !status().Running || host.launches != 1 {
		t.Fatal("expected a single worker")
	}
	// Make a check due as the desktop closes, without a minute-long sleep.
	if err := desktop.Close(); err != nil {
		t.Fatal(err)
	}
	due := func() {
		if err := observer.updateInspections(func(state *InspectionState) error {
			c := &state.Checks[0]
			c.Samples[len(c.Samples)-1].At = time.Now().Add(-2 * time.Minute)
			c.Gap = nil
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	due()
	waitInspection(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "fixture-notice"))
		return string(b) == "unavailable" && len(check().Samples) == 2
	})
	if c := check(); c.Samples[1].Status != "offline" || c.Gap == nil {
		t.Fatalf("missing offline incident: %+v", c)
	}
	// Simulate a second login launcher racing the running worker.
	if err := RunInspectionBackground(t.Context(), dir, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate a restart before the next due time, with the opt-in intact.
	host.stop()
	host.waitExit()
	configure("resume")
	if !status().Running || len(check().Samples) != 2 {
		t.Fatal("restart lost ownership or repeated the last sample")
	}
	desktop = open()
	defer desktop.Close()
	desktop.StartInspections(t.Context(), nil)
	configure("resume")
	waitInspection(t, func() bool {
		lock, err := inspectionLock(dir, "schedule")
		if lock != nil {
			lock.Close()
		}
		return lock == nil && err == nil
	})
	if n := len(check().Samples); n != 2 || host.launches != 2 {
		t.Fatalf("duplicate after reopen: %d", n)
	}
	due()
	desktop.inspection.wake <- struct{}{}
	waitInspection(t, func() bool { return len(check().Samples) == 3 })
	configure("disable")
	host.waitExit()
	if status() != (InspectionBackground{Installed: true}) || host.registered {
		t.Fatal("disable did not stop worker")
	}
	desktop.stopInspections()
	due()
	configure("resume")
	if err := RunInspectionBackground(t.Context(), dir, nil); err != nil {
		t.Fatal(err)
	}
	if len(check().Samples) != 3 || host.launches != 2 {
		t.Fatal("disabled worker sampled")
	}
	configure("enable")
	waitInspection(t, func() bool { return len(check().Samples) == 4 })
	configure("uninstall")
	host.waitExit()
	due()
	configure("resume")
	if err := RunInspectionBackground(t.Context(), dir, nil); err != nil {
		t.Fatal(err)
	}
	if status() != (InspectionBackground{}) || host.registered || len(check().Samples) != 4 || host.launches != 3 {
		t.Fatal("uninstall failed")
	}
}

func TestInspectionBackgroundReadOnly(t *testing.T) {
	s := newInspectionTestService(t)
	now := time.Now().UTC()
	rule := InspectionRule{ID: "container", Kind: "container", Target: strings.Repeat("a", 64), IntervalMinutes: 1}
	if err := s.settings.Set(inspectionBackgroundSetting, "enabled"); err != nil {
		t.Fatal(err)
	}
	if err := s.updateInspections(func(st *InspectionState) error {
		st.AutoRepair = true
		st.Checks = []InspectionCheck{{Rule: rule, Grant: &InspectionGrant{GrantedAt: now.Add(-time.Hour), ExpiresAt: now.Add(2 * time.Minute), Action: "start_container", CooldownMinutes: 5, TargetIdentity: "fixture"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	running := InspectionSample{Detail: "container_running", Status: "healthy", identity: "fixture"}
	stopped := InspectionSample{Detail: "container_exited", Status: "stopped", identity: "fixture"}
	next := running
	r := inspectionRunner{service: s, background: true, live: map[string]InspectionSample{}, now: func() time.Time { return now },
		sample: func(context.Context, InspectionRule) InspectionSample { return next },
		prepare: func(context.Context, InspectionRule) (inspectionStart, error) {
			t.Fatal("unauthorized write")
			return inspectionStart{}, nil
		},
	}
	tick := func() {
		if err := r.tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	now = now.Add(time.Minute)
	next = stopped
	tick() // A fresh stop with a valid desktop grant cannot authorize the worker.
	now = now.Add(time.Minute)
	next = running
	tick()
	r.background = false
	r.live = map[string]InspectionSample{}
	now = now.Add(time.Minute)
	next = stopped
	tick() // The reopened desktop cannot replay an expired action.
	if err := s.RevokeInspectionStart(rule.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	next = running
	tick()
	now = now.Add(time.Minute)
	next = stopped
	tick()
	state, err := s.GetInspections()
	if err != nil || !state.AutoRepair || state.Checks[0].Grant != nil || !state.Checks[0].LastWrite.IsZero() || len(state.Checks[0].Samples) != 6 {
		t.Fatalf("unexpected state: %+v %v", state, err)
	}
}

func TestInspectionBackgroundLaunchFailure(t *testing.T) {
	s := newInspectionTestService(t)
	host := &fixtureInspectionHost{launchErr: errors.New("fixture launch failure")}
	if err := s.ConfigureInspectionBackground(host, "enable"); !errors.Is(err, host.launchErr) {
		t.Fatal(err)
	}
	if st, err := s.InspectionBackground(); err != nil || st.Enabled || st.Running || host.registered {
		t.Fatalf("still enabled: %+v %v", st, err)
	}
}
