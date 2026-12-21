package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const inspectionSetting = "desktop_inspection_v1"

type InspectionRule struct {
	ID              string  `json:"id"`
	Kind            string  `json:"kind"`
	ServerID        string  `json:"serverId"`
	Target          string  `json:"target"`
	IntervalMinutes int     `json:"intervalMinutes"`
	Threshold       float64 `json:"threshold"`
}

type InspectionSample struct {
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Detail   string    `json:"detail"`
	Observed string    `json:"observed,omitempty"`
	Value    *float64  `json:"value,omitempty"`
	Baseline *float64  `json:"baseline,omitempty"`
	Started  time.Time `json:"started,omitempty"`
	identity string
}

type InspectionEvent struct {
	ID      string           `json:"id"`
	Rule    InspectionRule   `json:"rule"`
	Kind    string           `json:"kind"`
	Sample  InspectionSample `json:"sample"`
	Ignored bool             `json:"ignored"`
}

type InspectionGrant struct {
	Action          string    `json:"action"`
	CooldownMinutes int       `json:"cooldownMinutes"`
	GrantedAt       time.Time `json:"grantedAt"`
	ExpiresAt       time.Time `json:"expiresAt"`
	LastAttempt     time.Time `json:"lastAttempt"`
	TargetIdentity  string    `json:"targetIdentity"`
	Paused          bool      `json:"paused"`
}

type InspectionCheck struct {
	Rule      InspectionRule     `json:"rule"`
	Samples   []InspectionSample `json:"samples"`
	Open      *InspectionEvent   `json:"open,omitempty"`
	Gap       *InspectionEvent   `json:"gap,omitempty"`
	Grant     *InspectionGrant   `json:"grant,omitempty"`
	Pending   bool               `json:"pending"`
	LastWrite time.Time          `json:"lastWrite"`
}

// InspectionNotice is the only event data passed to the desktop notifier.
type InspectionNotice struct {
	ID, Kind string
}

type InspectionState struct {
	// Transient per write. Never replay history when reading saved settings.
	notices    []InspectionNotice
	AutoRepair bool              `json:"autoRepair"`
	EnabledAt  time.Time         `json:"enabledAt"`
	Checks     []InspectionCheck `json:"checks"`
	Events     []InspectionEvent `json:"events"`
}

type inspectionRuntime struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
}

func (s *Service) readInspections() (InspectionState, error) {
	state := InspectionState{Checks: []InspectionCheck{}, Events: []InspectionEvent{}}
	var raw string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", inspectionSetting).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal([]byte(raw), &state)
}

func (s *Service) writeInspections(state InspectionState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.settings.Set(inspectionSetting, string(raw))
}

func (s *Service) GetInspections() (InspectionState, error) {
	s.inspection.mu.Lock()
	defer s.inspection.mu.Unlock()
	return s.readInspections()
}

func (s *Service) DiagnoseInspection(ctx context.Context, id string) (InspectionSample, error) {
	state, err := s.GetInspections()
	if err != nil {
		return InspectionSample{}, err
	}
	check := state.find(id)
	if check == nil {
		return InspectionSample{}, errors.New("巡检已删除")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	sample := s.sampleInspection(ctx, check.Rule)
	sample.At = time.Now().UTC()
	return evaluateInspection(*check, sample), nil
}

func (s *Service) updateInspections(change func(*InspectionState) error) error {
	lock, err := s.lockInspectionState()
	if err != nil {
		return err
	}
	defer lock.Close()
	s.inspection.mu.Lock()
	defer s.inspection.mu.Unlock()
	state, err := s.readInspections()
	if err != nil {
		return err
	}
	if err := change(&state); err != nil {
		return err
	}
	return s.writeInspections(state)
}

func (state *InspectionState) find(id string) *InspectionCheck {
	for i := range state.Checks {
		if state.Checks[i].Rule.ID == id {
			return &state.Checks[i]
		}
	}
	return nil
}

func (s *Service) AddInspection(rule InspectionRule) error {
	return s.AddInspections([]InspectionRule{rule})
}

// Validate the whole template before committing any of its checks.
func (s *Service) AddInspections(rules []InspectionRule) error {
	if len(rules) == 0 || len(rules) > 32 {
		return errors.New("请选择 1 至 32 项巡检")
	}
	for i := range rules {
		rule := &rules[i]
		rule.ID = uuid.NewString()
		rule.Target = strings.TrimSpace(rule.Target)
		if err := s.validateInspection(rule); err != nil {
			return err
		}
	}
	err := s.updateInspections(func(state *InspectionState) error {
		if len(state.Checks)+len(rules) > 32 {
			return errors.New("最多配置 32 项巡检")
		}
		for _, rule := range rules {
			for _, check := range state.Checks {
				if found := check.Rule; found.Kind == rule.Kind && found.ServerID == rule.ServerID && found.Target == rule.Target {
					return errors.New("该目标已经配置相同的巡检")
				}
			}
			state.Checks = append(state.Checks, InspectionCheck{Rule: rule, Samples: []InspectionSample{}})
		}
		return nil
	})
	if err == nil {
		s.inspection.mu.Lock()
		select {
		case s.inspection.wake <- struct{}{}:
		default:
		}
		s.inspection.mu.Unlock()
	}
	return err
}

// Editing a cadence or threshold keeps the target, history and pending incidents together.
func (s *Service) EditInspection(original InspectionRule, interval int, threshold float64) error {
	next := original
	next.IntervalMinutes, next.Threshold = interval, threshold
	if err := s.validateInspection(&next); err != nil {
		return err
	}
	return s.updateInspections(func(state *InspectionState) error {
		check := state.find(original.ID)
		if check == nil || check.Rule != original {
			return errors.New("巡检配置已变化，请刷新后重试")
		}
		if check.Pending || check.Grant != nil {
			return errors.New("请等待处置结束并撤销预授权后再编辑")
		}
		check.Rule = next
		return nil
	})
}

func (s *Service) RemoveInspection(id string) error {
	return s.updateInspections(func(state *InspectionState) error {
		state.Checks = slices.DeleteFunc(state.Checks, func(check InspectionCheck) bool {
			return check.Rule.ID == id
		})
		return nil
	})
}

func (s *Service) IgnoreInspectionEvent(id string) error {
	return s.updateInspections(func(state *InspectionState) error {
		for i := range state.Events {
			if state.Events[i].ID == id {
				state.Events[i].Ignored = true
			}
		}
		for i := range state.Checks {
			for _, event := range []*InspectionEvent{state.Checks[i].Open, state.Checks[i].Gap} {
				if event != nil && event.ID == id {
					event.Ignored = true
				}
			}
		}
		return nil
	})
}

func (s *Service) SetInspectionAutoRepair(enabled bool) error {
	return s.updateInspections(func(state *InspectionState) error {
		if enabled && !state.AutoRepair {
			state.EnabledAt = time.Now().UTC()
		}
		state.AutoRepair = enabled
		return nil
	})
}

// AuthorizeInspectionStart is a desktop-only entry point for the fixed container action.
func (s *Service) AuthorizeInspectionStart(id string, cooldownMinutes, validMinutes int) error {
	if cooldownMinutes < 5 || cooldownMinutes > 1440 || validMinutes < 5 || validMinutes > 1440 {
		return errors.New("请指定有效期（5–1440 分钟）和最短执行间隔（5–1440 分钟）")
	}
	return s.updateInspections(func(state *InspectionState) error {
		check := state.find(id)
		if check == nil || check.Rule.Kind != "container" || !dockerContainerID.MatchString(check.Rule.Target) || check.Pending {
			return errors.New("此巡检无法授权启动容器")
		}
		_, _, identity, err := s.inspectionSSHTarget(check.Rule.ServerID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		check.Grant = &InspectionGrant{
			Action: "start_container", CooldownMinutes: cooldownMinutes,
			GrantedAt: now, ExpiresAt: now.Add(time.Duration(validMinutes) * time.Minute),
			LastAttempt: check.LastWrite, TargetIdentity: identity,
		}
		return nil
	})
}

func (s *Service) RevokeInspectionStart(id string) error {
	return s.updateInspections(func(state *InspectionState) error {
		if check := state.find(id); check != nil {
			check.Grant = nil
		}
		return nil
	})
}

func (state *InspectionState) event(check *InspectionCheck, kind string, sample InspectionSample) InspectionEvent {
	event := InspectionEvent{ID: uuid.NewString(), Rule: check.Rule, Kind: kind, Sample: sample}
	state.Events = append(state.Events, event)
	// Recovery and alarm supersede a simultaneous data-resumed notice.
	// Keep every event, including repair details, in the in-app history.
	if kind != "repair_started" && kind != "repair_succeeded" {
		if n := len(state.notices); n > 0 && state.notices[n-1].Kind == "data_resumed" && (kind == "alarm" || kind == "recovered") {
			state.notices = state.notices[:n-1]
		}
		state.notices = append(state.notices, InspectionNotice{ID: event.ID, Kind: kind})
	}
	state.Events = slices.Delete(state.Events, 0, max(len(state.Events)-300, 0))
	return event
}

func (state *InspectionState) record(check *InspectionCheck, sample InspectionSample) {
	check.Samples = append(check.Samples, sample)
	check.Samples = slices.Delete(check.Samples, 0, max(len(check.Samples)-120, 0))
	switch sample.Status {
	case "alarm", "stopped":
		if check.Gap != nil {
			state.event(check, "data_resumed", sample)
		}
		check.Gap = nil
		if check.Open == nil {
			event := state.event(check, "alarm", sample)
			check.Open = &event
		}
	case "healthy", "watching":
		if check.Gap != nil && (sample.Status == "healthy" || check.Gap.Sample.Status != "no_data") {
			state.event(check, "data_resumed", sample)
			check.Gap = nil
		}
		if sample.Status == "healthy" && check.Open != nil {
			state.event(check, "recovered", sample)
			check.Open = nil
		}
	case "offline", "no_data":
		if check.Gap == nil || check.Gap.Sample.Status != sample.Status {
			event := state.event(check, "unavailable", sample)
			check.Gap = &event
		}
	}
}

func evaluateInspection(check InspectionCheck, sample InspectionSample) InspectionSample {
	if sample.Status != "" {
		return sample
	}
	sample.Status = "healthy"
	if sample.Value == nil {
		sample.Status = "no_data"
		return sample
	}
	value := *sample.Value
	switch check.Rule.Kind {
	case "certificate":
		if value <= check.Rule.Threshold {
			sample.Status = "alarm"
		}
	case "disk":
		if value >= check.Rule.Threshold {
			sample.Status = "alarm"
		}
	case "container":
		for i := len(check.Samples) - 1; i >= 0; i-- {
			previous := check.Samples[i]
			if previous.Value == nil || !previous.At.Before(sample.At) {
				continue
			}
			if value >= *previous.Value+check.Rule.Threshold || (!previous.Started.IsZero() && sample.Started.After(previous.Started)) {
				sample.Status = "alarm"
				sample.Detail = "container_restarted"
			}
			break
		}
	case "latency", "growth":
		if check.Rule.Kind == "latency" && value >= check.Rule.Threshold {
			sample.Status = "alarm"
		}
		values := make([]float64, 0, 12)
		for i := len(check.Samples) - 1; i >= 0 && len(values) < 12; i-- {
			entry := check.Samples[i]
			if age := sample.At.Sub(entry.At); age > 24*time.Hour {
				break
			} else if age > 0 && entry.Value != nil && (entry.Status == "healthy" || entry.Status == "watching") {
				values = append(values, *entry.Value)
			}
		}
		if len(values) < 3 {
			if sample.Status == "healthy" {
				sample.Status = "watching"
			}
			break
		}
		slices.Sort(values)
		baseline := (values[(len(values)-1)/2] + values[len(values)/2]) / 2
		sample.Baseline = &baseline
		if check.Rule.Kind == "growth" {
			if value > baseline && (value-baseline)*100 >= math.Max(1, baseline)*check.Rule.Threshold {
				sample.Status = "alarm"
			}
		} else if value >= 2*baseline && value >= baseline+50 {
			sample.Status = "alarm"
		}
	}
	return sample
}

func (s *Service) StartInspections(ctx context.Context, notify func([]InspectionNotice)) {
	s.inspection.mu.Lock()
	defer s.inspection.mu.Unlock()
	if s.inspection.cancel != nil {
		return
	}
	ctx, s.inspection.cancel = context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	s.inspection.wake, s.inspection.done = wake, done
	go func() {
		defer close(done)
		// Hold ownership for this desktop session, including recovery.
		desktop, err := waitInspectionLock(ctx, s.dataDir, "desktop")
		if err != nil {
			return
		}
		defer desktop.Close()
		owner, err := waitInspectionLock(ctx, s.dataDir, "schedule")
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("inspection ownership: %v", err)
			}
			return
		}
		defer owner.Close()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		runner := inspectionRunner{
			service: s, now: time.Now, sample: s.sampleInspection,
			prepare: s.prepareInspectionStart, live: map[string]InspectionSample{}, notify: notify,
		}
		if err := runner.recover(); err != nil {
			log.Printf("inspection recovery: %v", err)
		}
		for ctx.Err() == nil {
			if err := runner.tick(ctx); err != nil {
				log.Printf("inspection sampling: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-wake:
			}
		}
	}()
}

func (s *Service) stopInspections() {
	s.inspection.mu.Lock()
	cancel, done := s.inspection.cancel, s.inspection.done
	s.inspection.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

type inspectionRunner struct {
	background bool
	service    *Service
	now        func() time.Time
	sample     func(context.Context, InspectionRule) InspectionSample
	prepare    func(context.Context, InspectionRule) (inspectionStart, error)
	live       map[string]InspectionSample
	notify     func([]InspectionNotice)
}

// Deliver only after persistence, outside the inspection lock. A single write
// can include data_resumed, recovered and repair_succeeded for the same check.
func (r *inspectionRunner) update(change func(*InspectionState) error) error {
	var notices []InspectionNotice
	err := r.service.updateInspections(func(state *InspectionState) error {
		if err := change(state); err != nil {
			return err
		}
		notices = state.notices
		return nil
	})
	if err == nil && r.notify != nil && len(notices) > 0 {
		r.notify(notices)
	}
	return err
}

func (r *inspectionRunner) recover() error {
	state, err := r.service.GetInspections()
	if err != nil || !slices.ContainsFunc(state.Checks, func(c InspectionCheck) bool { return c.Pending }) {
		return err
	}
	return r.update(func(state *InspectionState) error {
		for i := range state.Checks {
			check := &state.Checks[i]
			if check.Pending {
				state.finishStart(check, InspectionSample{At: r.now().UTC(), Status: "no_data", Detail: "repair_interrupted"}, false)
			}
		}
		return nil
	})
}

func (r *inspectionRunner) tick(ctx context.Context) error {
	state, err := r.service.GetInspections()
	if err != nil {
		return err
	}
	for id := range r.live {
		if state.find(id) == nil {
			delete(r.live, id)
		}
	}
	for _, check := range state.Checks {
		if ctx.Err() != nil {
			return nil
		}
		now := r.now().UTC()
		previous, seen := r.live[check.Rule.ID]
		// History determines the next due time across handovers. It must
		// never count as a live observation for an authorized write.
		if n := len(check.Samples); n > 0 && now.Sub(check.Samples[n-1].At) < check.Rule.interval() {
			continue
		}
		if r.background {
			// Yield to a reopening desktop between probes.
			desktop, err := inspectionLock(r.service.dataDir, "desktop")
			if desktop == nil {
				return err
			}
			desktop.Close()
			if !r.service.backgroundEnabled() {
				return nil
			}
			// A long batch may overlap deletion from another desktop.
			latest, err := r.service.GetInspections()
			if err != nil {
				return err
			}
			if current := latest.find(check.Rule.ID); current == nil || current.Rule != check.Rule {
				continue
			}
		}
		probe, cancel := context.WithTimeout(ctx, 8*time.Second)
		sample := r.sample(probe, check.Rule)
		if probe.Err() != nil && ctx.Err() == nil {
			sample = inspectionUnavailable("offline", "inspection_timeout")
		}
		cancel()
		if ctx.Err() != nil || (r.background && !r.service.backgroundEnabled()) {
			return nil
		}
		sample.At = r.now().UTC()
		sample = evaluateInspection(check, sample)
		// Reuse a recent running observation from this desktop session only.
		freshStop := !r.background && r.prepare != nil && seen && previous.Detail == "container_running" && sample.Status == "stopped" &&
			previous.identity == sample.identity && !now.Before(previous.At) &&
			sample.At.Sub(previous.At) <= check.Rule.interval()+20*time.Second
		r.live[check.Rule.ID] = sample
		if err := r.update(func(state *InspectionState) error {
			if current := state.find(check.Rule.ID); current != nil && current.Rule == check.Rule {
				state.record(current, sample)
				freshStop = freshStop && state.canStart(current, previous.At, sample.At)
			} else {
				freshStop = false
			}
			return nil
		}); err != nil {
			return err
		}
		if freshStop {
			if err := r.tryStart(ctx, check.Rule, previous.At, sample); err != nil {
				return err
			}
		}
	}
	return nil
}

func (rule InspectionRule) interval() time.Duration {
	return time.Duration(rule.IntervalMinutes) * time.Minute
}

type inspectionStart struct {
	identity string
	start    func(context.Context) error
	retest   func(context.Context) InspectionSample
	close    func()
}

func (state *InspectionState) canStart(check *InspectionCheck, previous, now time.Time) bool {
	grant := check.Grant
	return state.AutoRepair && check.Rule.Kind == "container" && dockerContainerID.MatchString(check.Rule.Target) &&
		check.Open != nil && !check.Open.Ignored && !check.Pending && grant != nil && !grant.Paused &&
		grant.Action == "start_container" && grant.CooldownMinutes >= 5 &&
		!previous.Before(grant.GrantedAt) && !previous.Before(state.EnabledAt) && now.Before(grant.ExpiresAt) &&
		(check.LastWrite.IsZero() || now.Sub(check.LastWrite) >= time.Duration(grant.CooldownMinutes)*time.Minute)
}

func (r *inspectionRunner) tryStart(ctx context.Context, rule InspectionRule, previous time.Time, trigger InspectionSample) error {
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	action, prepareErr := r.prepare(probe, rule)
	cancel()
	if action.close != nil {
		defer action.close()
	}
	dispatched, commandErr := r.dispatchStart(ctx, rule, previous, trigger, action, prepareErr)
	if !dispatched {
		return commandErr
	}
	result := InspectionSample{Status: "no_data"}
	if ctx.Err() == nil {
		verify, cancel := context.WithTimeout(ctx, 8*time.Second)
		result = action.retest(verify)
		cancel()
	}
	ok := commandErr == nil && result.Status == "" && result.Detail == "container_running"
	observed := result.Detail
	switch {
	case commandErr != nil:
		result.Detail = "repair_start_failed"
	case !ok:
		result.Detail = "repair_verification_failed"
	}
	if !ok {
		result.Observed = observed
		result.Status = "no_data"
	}
	result.At = r.now().UTC()
	if ok {
		result.Status = "healthy"
		r.live[rule.ID] = result
	}
	return r.update(func(state *InspectionState) error {
		if check := state.find(rule.ID); check != nil {
			state.finishStart(check, result, ok)
		} else {
			state.finishStart(&InspectionCheck{Rule: rule}, result, ok)
		}
		return nil
	})
}

func (r *inspectionRunner) dispatchStart(ctx context.Context, rule InspectionRule, previous time.Time, trigger InspectionSample, action inspectionStart, prepareErr error) (bool, error) {
	// This lock serializes dispatch with revoke, removal and the global switch.
	lock, err := r.service.lockInspectionState()
	if err != nil {
		return false, err
	}
	r.service.inspection.mu.Lock()
	var failed []InspectionNotice
	defer func() {
		r.service.inspection.mu.Unlock()
		lock.Close()
		if failed != nil && r.notify != nil {
			r.notify(failed)
		}
	}()
	state, err := r.service.readInspections()
	if err != nil {
		return false, err
	}
	check := state.find(rule.ID)
	now := r.now().UTC()
	if ctx.Err() != nil || check == nil || now.Before(trigger.At) || now.Sub(trigger.At) > 10*time.Second ||
		!state.canStart(check, previous, now) {
		return false, nil
	}
	if prepareErr != nil || action.identity != check.Grant.TargetIdentity || action.identity != trigger.identity {
		if errors.Is(prepareErr, errInspectionStateChanged) {
			return false, nil
		}
		state.finishStart(check, InspectionSample{At: now, Status: "no_data", Detail: "repair_preflight_failed"}, false)
		err = r.service.writeInspections(state)
		if err == nil {
			failed = state.notices
		}
		return false, err
	}
	check.Grant.LastAttempt, check.LastWrite, check.Pending = now, now, true
	state.event(check, "repair_started", InspectionSample{At: now, Status: "stopped", Detail: "container_exited"})
	if err := r.service.writeInspections(state); err != nil {
		return false, fmt.Errorf("persist inspection attempt: %w", err)
	}
	deadline := now.Add(5 * time.Second)
	if check.Grant.ExpiresAt.Before(deadline) {
		deadline = check.Grant.ExpiresAt
	}
	commandCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := commandCtx.Err(); err != nil {
		return true, err
	}
	return true, action.start(commandCtx)
}

func (state *InspectionState) finishStart(check *InspectionCheck, sample InspectionSample, ok bool) {
	check.Pending = false
	if ok {
		state.record(check, sample)
		state.event(check, "repair_succeeded", sample)
		return
	}
	if check.Grant != nil {
		check.Grant.Paused = true
	}
	state.event(check, "repair_failed", sample)
}
