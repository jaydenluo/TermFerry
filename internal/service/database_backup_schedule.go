package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Wall-clock minutes are also the persistent deduplication key. A repeated
// local minute (DST or a clock correction) must not run a second time.
const backupMinute = "2006-01-02 15:04"

func (p *DatabaseBackupPreset) normalizeSchedule() error {
	switch p.Frequency {
	case "":
		if p.DailyAt == "" {
			p.ScheduleDay = 0
			return nil
		}
		p.Frequency = "daily" // original presets
	case "daily", "custom":
	case "weekly":
		if p.ScheduleDay < 1 || p.ScheduleDay > 7 {
			return errors.New("请选择每周的备份日")
		}
	case "monthly":
		if p.ScheduleDay < 1 || p.ScheduleDay > 31 {
			return errors.New("每月备份日应为 1 到 31")
		}
	default:
		return errors.New("无效的备份周期")
	}
	if p.Frequency == "daily" || p.Frequency == "custom" {
		p.ScheduleDay = 0
	}
	times := strings.Split(strings.ReplaceAll(p.DailyAt, "，", ","), ",")
	if p.Frequency != "custom" && len(times) != 1 {
		return errors.New("多个时间请使用自定义计划")
	}
	for i, value := range times {
		value = strings.TrimSpace(value)
		at, err := time.Parse("15:04", value)
		if err != nil || at.Format("15:04") != value {
			return errors.New("请输入有效的备份时间，格式为 HH:MM")
		}
		times[i] = value
	}
	sort.Strings(times)
	for i := 1; i < len(times); i++ {
		if times[i-1] == times[i] {
			return errors.New("备份时间不能重复")
		}
	}
	p.DailyAt = strings.Join(times, ",")
	return nil
}

func (p DatabaseBackupPreset) matchesDate(day time.Time) bool {
	switch p.Frequency {
	case "weekly":
		return int(day.Weekday()) == p.ScheduleDay%7
	case "monthly":
		last := time.Date(day.Year(), day.Month()+1, 0, 12, 0, 0, 0, day.Location())
		return day.Day() == min(p.ScheduleDay, last.Day())
	}
	return true
}

func (p DatabaseBackupPreset) nextBackupMinute(after time.Time) string {
	if p.DailyAt == "" {
		return ""
	}
	times := strings.Split(p.DailyAt, ",")
	day := time.Date(after.Year(), after.Month(), after.Day(), 12, 0, 0, 0, after.Location())
	for i := 0; i <= 31; i++ {
		if p.matchesDate(day) {
			for _, at := range times {
				if i > 0 || at > after.Format("15:04") {
					return day.Format(time.DateOnly) + " " + at
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return ""
}

func (r databaseBackupPresetRecord) scheduledJob(now time.Time, at string) DatabaseBackupJob {
	return DatabaseBackupJob{
		ID: uuid.NewString(), Kind: "backup", Status: "running", Stage: "preflight",
		ProfileID: r.ProfileID, Engine: r.Engine, Database: r.Input.Database, Note: r.Input.Note,
		StartedAt: now.UTC(), ScheduledAt: at, PresetName: r.Name, ScheduleReason: "到达计划时间",
	}
}

type scheduledBackupRun struct {
	record       databaseBackupPresetRecord
	preflightErr error
	ctx          context.Context
}

// Persist the next slot before opening connections. Collapse a prolonged sleep
// into one history entry per preset instead of launching a backlog of dumps.
func (s *Service) claimDatabaseBackups(ctx context.Context, now time.Time) ([]scheduledBackupRun, error) {
	s.databaseBackupPresetMu.Lock()
	defer s.databaseBackupPresetMu.Unlock()
	due, err := s.claimDatabaseBackupSlots(ctx, now)
	if errors.Is(err, errBackupPresetsChanged) {
		// A concurrent edit can leave other presets due in this minute.
		return s.claimDatabaseBackupSlots(ctx, now)
	}
	return due, err
}

func (s *Service) claimDatabaseBackupSlots(ctx context.Context, now time.Time) ([]scheduledBackupRun, error) {
	records, revision, err := s.databaseBackupPresets()
	if err != nil {
		return nil, err
	}
	stamp := now.Format(backupMinute)
	var due []scheduledBackupRun
	var missed []DatabaseBackupJob
	changed := false
	for i := range records {
		r := &records[i]
		if r.DailyAt == "" || r.NextRun > stamp || s.databaseBackupActive[r.ID] != nil {
			continue
		}
		if err := r.normalizeSchedule(); err != nil {
			return nil, err
		}
		if r.NextRun == "" {
			// Old versions tracked only the day of the last execution.
			r.NextRun = r.nextBackupMinute(now.Add(-time.Minute))
			if r.LastScheduled == now.Format(time.DateOnly) {
				r.NextRun = r.nextBackupMinute(now)
			}
		} else if r.NextRun < stamp {
			job := r.scheduledJob(now, r.NextRun)
			job.Status, job.Stage, job.FinishedAt = "missed", "schedule", now.UTC()
			job.ScheduleReason = fmt.Sprintf("截至 %s 前的计划未触发（应用未运行、休眠或调度忙），已跳过，可手动运行", stamp)
			missed = append(missed, job)
		}
		if r.NextRun <= stamp && r.matchesDate(now) && strings.Contains(","+r.DailyAt+",", ","+now.Format("15:04")+",") {
			preflightErr := s.migrateBackupEndpoint(r)
			due = append(due, scheduledBackupRun{record: *r, preflightErr: preflightErr})
		}
		r.NextRun = r.nextBackupMinute(now)
		changed = true
	}
	if changed {
		if err := s.writeDatabaseBackupPresets(records, revision); err != nil {
			if !backupDiskFull(err) || os.Remove(s.backupHistoryReserve()) != nil {
				return nil, err
			}
			// Persist the claim before recording the failure. Do not start
			// an archive with the space reserved for its failure history.
			if retry := s.writeDatabaseBackupPresets(records, revision); retry != nil {
				return nil, retry
			}
			for i := range due {
				due[i].preflightErr = err
			}
		}
	}
	// Only the instance that advanced NextRun may publish missed history.
	// A history error must not discard the already claimed current slot.
	for _, job := range missed {
		err = errors.Join(err, s.saveDatabaseBackupJob(job))
	}
	if len(due) > 0 && s.databaseBackupActive == nil {
		s.databaseBackupActive = make(map[string]context.CancelFunc)
	}
	for i := range due {
		due[i].ctx, s.databaseBackupActive[due[i].record.ID] = context.WithCancel(ctx)
	}
	return due, err
}

func (s *Service) runScheduledDatabaseBackups(ctx context.Context, now time.Time) error {
	// Close waits for running callbacks. Other presets can start on time
	// even when an earlier dump is still in progress.
	s.databaseBackupRunMu.RLock()
	defer s.databaseBackupRunMu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	due, err := s.claimDatabaseBackups(ctx, now)
	for _, run := range due {
		err = errors.Join(err, s.runScheduledDatabaseBackup(run, now))
		s.databaseBackupPresetMu.Lock()
		s.databaseBackupActive[run.record.ID]()
		delete(s.databaseBackupActive, run.record.ID)
		s.databaseBackupPresetMu.Unlock()
	}
	return err
}
