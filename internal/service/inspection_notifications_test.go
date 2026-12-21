package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInspectionCommittedNotifications(t *testing.T) {
	s := newInspectionTestService(t)
	rule := InspectionRule{ID: "fixture", Kind: "disk", ServerID: "private-host", Target: "private-mount", IntervalMinutes: 1}
	if err := s.updateInspections(func(state *InspectionState) error {
		state.Checks = []InspectionCheck{{Rule: rule}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var status string
	now := time.Now()
	r := inspectionRunner{service: s, now: func() time.Time { return now }, live: map[string]InspectionSample{},
		sample: func(context.Context, InspectionRule) InspectionSample {
			return InspectionSample{Status: status, Detail: "private-detail", Observed: "private-observation"}
		},
		notify: func(notices []InspectionNotice) {
			state, err := s.GetInspections()
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(notices)
			if strings.Contains(string(raw), "private") {
				t.Fatal("private fields entered notification")
			}
			for _, n := range notices {
				if !slices.ContainsFunc(state.Events, func(e InspectionEvent) bool { return e.ID == n.ID && e.Kind == n.Kind }) {
					t.Fatal("notification missing from history")
				}
				kinds = append(kinds, n.Kind)
			}
		},
	}
	for _, status = range []string{"alarm", "alarm", "offline", "offline", "healthy", "healthy", "alarm"} {
		now = now.Add(time.Minute)
		if err := r.tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.update(func(state *InspectionState) error {
		state.finishStart(&state.Checks[0], InspectionSample{Status: "healthy"}, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.update(func(state *InspectionState) error {
		state.event(&state.Checks[0], "alarm", InspectionSample{})
		return errors.New("aborted")
	}); err == nil {
		t.Fatal("expected abort")
	}
	if err := s.updateInspections(func(state *InspectionState) error { state.Checks[0].Pending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.recover(); err != nil {
			t.Fatal(err)
		}
	}
	state, err := s.GetInspections()
	if err != nil || len(state.Events) != 8 || !slices.Equal(kinds, []string{"alarm", "unavailable", "recovered", "alarm", "recovered", "repair_failed"}) {
		t.Fatalf("history=%d, notices=%v err=%v", len(state.Events), kinds, err)
	}
}
