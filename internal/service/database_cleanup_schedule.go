package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A schedule is immutable. Changing the scope requires a new confirmed preview.
// Rows are selected anew each day, but the table identity and predicate stay fixed.
type DatabaseCleanupSchedule struct {
	ID          string                `json:"id"`
	Input       DatabaseCleanupInput  `json:"input"`
	At          string                `json:"at"`
	Filter      string                `json:"filter"`
	Bounds      string                `json:"bounds"`
	NextRun     string                `json:"nextRun"`
	LastRun     string                `json:"lastRun"`
	LastFailure string                `json:"lastFailure"`
	Result      DatabaseCleanupResult `json:"result"`
}

type cleanupRule struct {
	Input              DatabaseCleanupInput
	At, Filter, Bounds string
	Shape              [32]byte
	Target             databaseBackupPresetRecord
}

func (s *Service) cleanupStore() error {
	_, err := s.db.SQL().Exec(`CREATE TABLE IF NOT EXISTS database_cleanup_rules (
 id TEXT PRIMARY KEY, profile TEXT NOT NULL, target TEXT NOT NULL UNIQUE, rule BLOB NOT NULL,
 next TEXT NOT NULL, last TEXT NOT NULL DEFAULT '', failure TEXT NOT NULL DEFAULT '', result BLOB, running INTEGER NOT NULL DEFAULT 0, expires INTEGER NOT NULL DEFAULT 0)`)
	return err
}

func (s *Service) ScheduleDatabaseCleanup(ctx context.Context, workspaceID, profileID, version string, input DatabaseCleanupInput, at string) error {
	return s.scheduleCleanupAt(ctx, time.Now(), workspaceID, profileID, version, input, at)
}

func (s *Service) scheduleCleanupAt(ctx context.Context, now time.Time, workspaceID, profileID, version string, input DatabaseCleanupInput, at string) error {
	clock, err := time.Parse("15:04", at)
	if err != nil || clock.Format("15:04") != at {
		return errors.New("请输入有效的清理时间，格式为 HH:MM")
	}
	pool, life, engine, err := s.databaseTargetSession(workspaceID, profileID, input.Database, true)
	if err != nil {
		return err
	}
	ctx, finish := withDatabaseLifetime(ctx, life)
	defer finish()
	plan, err := s.prepareDatabaseCleanup(ctx, pool, workspaceID, profileID, engine, input)
	if err != nil {
		return err
	}
	endpoint, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return err
	}
	if plan.preview.Version != version || endpoint.lifetime != life || plan.session != endpoint.restoreKey {
		return errors.New("清理预览已失效，请重新检查")
	}
	r := cleanupRule{Input: plan.input, At: at, Filter: plan.preview.Filter, Bounds: plan.preview.Bounds, Shape: databaseSyncFingerprint(plan.shape)}
	r.Target = databaseBackupPresetRecord{Signature: databaseBackupProfileSignature(endpoint.profile), Engine: engine, ServerID: endpoint.profile.ServerID, NeedsPassword: endpoint.password != ""}
	r.Target.ProfileID = profileID
	if endpoint.profile.ServerID != "" {
		ssh := endpoint.workspace.transferTarget
		if ssh.HostKey == "" {
			return errors.New("请重新连接 SSH 并确认主机指纹后再保存计划")
		}
		r.Target.SSH = &ssh
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err = s.cleanupStore(); err != nil {
		return err
	}
	next := DatabaseBackupPreset{DailyAt: at}.nextBackupMinute(now)
	target := fmt.Sprintf("%x", databaseSyncFingerprint([]string{profileID, input.Database, plan.input.Schema, input.Table}))
	res, err := s.db.SQL().ExecContext(ctx, "INSERT INTO database_cleanup_rules(id,profile,target,rule,next) VALUES(?,?,?,?,?) ON CONFLICT(target) DO NOTHING", fmt.Sprintf("%s-%x", uuid.NewString(), sha256.Sum256(raw)), profileID, target, raw, next)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("该表已有清理计划，请先移除旧计划")
	}
	return nil
}

func (s *Service) ListDatabaseCleanupSchedules(profileID string) ([]DatabaseCleanupSchedule, error) {
	if err := s.cleanupStore(); err != nil {
		return nil, err
	}
	rows, err := s.db.SQL().Query("SELECT id,rule,next,last,failure,result,running FROM database_cleanup_rules WHERE profile=? ORDER BY next,id", profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DatabaseCleanupSchedule{}
	for rows.Next() {
		var item DatabaseCleanupSchedule
		var raw, result []byte
		var r cleanupRule
		var running bool
		if err := rows.Scan(&item.ID, &raw, &item.NextRun, &item.LastRun, &item.LastFailure, &result, &running); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		item.Input, item.At, item.Filter, item.Bounds = r.Input, r.At, r.Filter, r.Bounds
		if len(result) > 0 {
			if err := json.Unmarshal(result, &item.Result); err != nil {
				return nil, err
			}
		}
		if running {
			item.Result = DatabaseCleanupResult{Status: "running", Recovery: "unknown"}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// First stop the schedule (including any active run), then allow removing its history.
func (s *Service) StopDatabaseCleanupSchedule(profileID, id string, remove bool) error {
	query := "UPDATE database_cleanup_rules SET next='' WHERE profile=? AND id=?"
	if remove {
		query = "DELETE FROM database_cleanup_rules WHERE profile=? AND id=? AND next='' AND running=0"
	}
	res, err := s.db.SQL().Exec(query, profileID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("清理计划状态已变化，请刷新后重试")
	}
	if cancel, ok := s.databaseCleanupActive.Load(id); ok {
		cancel.(context.CancelFunc)()
	}
	return nil
}

func (s *Service) startDatabaseCleanupSchedule(ctx context.Context) {
	_, _ = s.cron.AddFunc("* * * * *", func() {
		if err := s.runScheduledCleanups(ctx, time.Now()); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "定时清理: %v\n", err)
		}
	})
}

func (s *Service) runScheduledCleanups(ctx context.Context, now time.Time) error {
	s.databaseBackupRunMu.RLock()
	defer s.databaseBackupRunMu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.cleanupStore(); err != nil {
		return err
	}
	// Do not replay an interrupted destructive operation after a process crash.
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE database_cleanup_rules SET next='',running=0,
		result='{"status":"interrupted","recovery":"unknown"}',failure=last||' · 清理中断，提交结果未知，请核对后重新预览'
		WHERE running=1 AND expires<=?`, now.Unix()); err != nil {
		return err
	}
	stamp := now.Format(backupMinute)
	rows, err := s.db.SQL().QueryContext(ctx, "SELECT id,rule,next FROM database_cleanup_rules WHERE next<>'' AND next<=? AND running=0", stamp)
	if err != nil {
		return err
	}
	defer rows.Close()
	type slot struct {
		id, next string
		raw      []byte
	}
	var due []slot
	for rows.Next() {
		var d slot
		if err := rows.Scan(&d.id, &d.raw, &d.next); err != nil {
			return err
		}
		due = append(due, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range due {
		err = errors.Join(err, s.claimCleanup(ctx, now, d.id, d.next, d.raw))
	}
	return err
}

func (s *Service) claimCleanup(ctx context.Context, now time.Time, id, slot string, raw []byte) error {
	var rule cleanupRule
	if err := json.Unmarshal(raw, &rule); err != nil {
		return err
	}
	stamp := now.Format(backupMinute)
	next := DatabaseBackupPreset{DailyAt: rule.At}.nextBackupMinute(now)
	// Claim durably before opening a connection, including across app instances.
	res, err := s.db.SQL().ExecContext(ctx, "UPDATE database_cleanup_rules SET running=1,last=?,next=?,expires=? WHERE id=? AND rule=? AND next=? AND running=0", slot, next, now.Add(24*time.Hour).Unix(), id, raw, slot)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	run, cancel := context.WithTimeout(ctx, 23*time.Hour)
	defer cancel()
	s.databaseCleanupActive.Store(id, cancel)
	defer s.databaseCleanupActive.Delete(id)
	guard := func(ctx context.Context) error {
		var valid bool
		if err := s.db.SQL().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM database_cleanup_rules WHERE id=? AND rule=? AND last=? AND next=? AND running=1)", id, raw, slot, next).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errors.New("清理计划已停止或版本发生变化")
		}
		profile, err := s.databaseProfile(rule.Target.ServerID, rule.Target.ProfileID)
		if err != nil {
			return err
		}
		if profile.ReadOnly {
			return errDatabaseProfileReadOnly
		}
		if databaseBackupProfileSignature(profile) != rule.Target.Signature {
			return errors.New("数据库连接配置已变化，请重新预览清理")
		}
		return ctx.Err()
	}
	result := DatabaseCleanupResult{Status: "missed", Recovery: "unknown", Message: "已错过计划时间，未执行清理。"}
	if !strings.HasSuffix(id, fmt.Sprintf("-%x", sha256.Sum256(raw))) {
		result.Status, result.Message = "stale", "清理规则版本不一致，请重新预览清理"
	} else if slot == stamp && now.Format("15:04") == rule.At {
		result, err = s.executeCleanupRule(run, rule, guard)
		if err != nil {
			result.Status, result.Message = "failed", err.Error()
		}
		if run.Err() != nil && result.Status != "complete" {
			result.Status = "interrupted"
			if result.Message == "" {
				result.Message = run.Err().Error()
			}
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	failure := ""
	if result.Status != "complete" {
		failure = slot + " · " + result.Message
	}
	// A named partition is a one-shot operation. Never follow a reused name.
	stop := rule.Input.Action == "partition" || result.Status != "complete" && result.Status != "missed"
	_, err = s.db.SQL().Exec(`UPDATE database_cleanup_rules SET running=0,result=?,failure=CASE WHEN ?='' THEN failure ELSE ? END,
 next=CASE WHEN ? THEN '' ELSE next END WHERE id=? AND last=? AND running=1`, data, failure, failure, stop, id, slot)
	return err
}

func (s *Service) executeCleanupRule(ctx context.Context, r cleanupRule, guard func(context.Context) error) (DatabaseCleanupResult, error) {
	failed := DatabaseCleanupResult{Status: "failed", Recovery: "unknown"}
	if err := guard(ctx); err != nil {
		return failed, err
	}
	ws, key := s.reusableBackupWorkspace(r.Target)
	if ws == "" {
		var err error
		ws, err = s.openScheduledWorkspace(ctx, r.Target)
		if err != nil {
			return failed, err
		}
		defer s.CloseWorkspace(ws)
	}
	id := r.Target.ProfileID
	target, err := s.databaseBackupTarget(ws, id)
	if err != nil {
		return failed, err
	}
	if !r.Target.matchesBackupTarget(target) || key != nil && *key != target.restoreKey {
		return failed, errors.New("清理目标连接已变化")
	}
	ctx, finish := withDatabaseLifetime(ctx, target.lifetime)
	defer finish()
	input := r.Input
	if input.Backup != nil {
		backup := *input.Backup
		backup.Path = databaseBackupPresetPath(filepath.Dir(backup.Path), time.Now())
		input.Backup = &backup
	}
	pool, life, engine, err := s.databaseTargetSession(ws, id, input.Database, true)
	if err != nil {
		return failed, err
	}
	if life != target.lifetime {
		return failed, errors.New("清理目标会话已切换")
	}
	plan, err := s.prepareDatabaseCleanup(ctx, pool, ws, id, engine, input)
	if err != nil {
		return failed, err
	}
	if plan.session != target.restoreKey || databaseSyncFingerprint(plan.shape) != r.Shape || plan.preview.Filter != r.Filter || plan.preview.Bounds != r.Bounds {
		return failed, errors.New("清理目标、筛选条件或分区已变化，请重新预览清理")
	}
	return s.runDatabaseCleanup(ctx, ws, id, plan.preview.Version, input, nil, guard)
}
