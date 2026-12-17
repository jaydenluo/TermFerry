package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

type DatabaseBackupPreset struct {
	RetentionMode  string              `json:"retentionMode,omitempty"`
	RetentionValue int                 `json:"retentionValue,omitempty"`
	ID             string              `json:"id"`
	ProfileID      string              `json:"profileId"`
	Name           string              `json:"name"`
	Directory      string              `json:"directory"`
	Frequency      string              `json:"frequency,omitempty"`
	ScheduleDay    int                 `json:"scheduleDay,omitempty"`
	NextRun        string              `json:"nextRun,omitempty"`
	DailyAt        string              `json:"dailyAt"`
	Input          DatabaseBackupInput `json:"input"`
}

type databaseBackupPresetRecord struct {
	DatabaseBackupPreset
	Signature     [32]byte
	Engine        string
	LastScheduled string // date only in legacy daily schedules
	SSH           *WorkspaceTransferTarget
	ServerID      string
	NeedsPassword bool
}

func databaseBackupProfileSignature(profile DatabaseProfile) [32]byte {
	profile.HasPassword = false
	profile.Name = ""
	return databaseSyncFingerprint(profile)
}

var errBackupPresetsChanged = errors.New("备份计划已由其他窗口更新，请刷新后重试")

// Keep the exact JSON as a revision, including legacy fields and formatting.
// A failed read must never be mistaken for an empty list on the next save.
func (s *Service) databaseBackupPresets() ([]databaseBackupPresetRecord, string, error) {
	var raw string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k='database_backup_presets'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var records []databaseBackupPresetRecord
	err = json.Unmarshal([]byte(raw), &records)
	return records, raw, err
}

// The process mutex cannot stop another TermFerry instance claiming the
// same minute or overwriting a concurrently edited preset.
func (s *Service) writeDatabaseBackupPresets(records []databaseBackupPresetRecord, revision string) error {
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	var result sql.Result
	if revision == "" {
		result, err = s.db.SQL().Exec("INSERT INTO settings(k,v) VALUES('database_backup_presets',?) ON CONFLICT(k) DO NOTHING", string(raw))
	} else {
		result, err = s.db.SQL().Exec("UPDATE settings SET v=? WHERE k='database_backup_presets' AND v=?", string(raw), revision)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errBackupPresetsChanged
	}
	for _, r := range records {
		if r.DailyAt != "" {
			s.reserveBackupHistory()
			break
		}
	}
	return nil
}

func (s *Service) ListDatabaseBackupPresets(profileID string) ([]DatabaseBackupPreset, error) {
	s.databaseBackupPresetMu.Lock()
	defer s.databaseBackupPresetMu.Unlock()
	records, _, err := s.databaseBackupPresets()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	presets := []DatabaseBackupPreset{}
	for _, record := range records {
		if record.ProfileID == profileID {
			if record.DailyAt != "" && record.NextRun <= now.Format(backupMinute) {
				record.NextRun = record.nextBackupMinute(now)
			}
			presets = append(presets, record.DatabaseBackupPreset)
		}
	}
	return presets, nil
}

func (s *Service) SaveDatabaseBackupPreset(workspaceID string, preset DatabaseBackupPreset) (DatabaseBackupPreset, error) {
	return s.saveDatabaseBackupPresetAt(time.Now(), workspaceID, preset)
}

func (s *Service) saveDatabaseBackupPresetAt(now time.Time, workspaceID string, preset DatabaseBackupPreset) (DatabaseBackupPreset, error) {
	if preset.Input.Passphrase != "" {
		return DatabaseBackupPreset{}, errors.New("备份口令仅用于本次手动备份")
	}
	if err := preset.Input.validateArchiveOptions(); err != nil {
		return DatabaseBackupPreset{}, err
	}
	target, err := s.databaseBackupTarget(workspaceID, preset.ProfileID)
	if err != nil {
		return preset, err
	}
	preset.Name = strings.TrimSpace(preset.Name)
	if preset.Name == "" || len(preset.Name) > 160 || len(preset.Input.Note) > 4096 {
		return preset, errors.New("请输入有效的备份配置名称和备注")
	}
	if !filepath.IsAbs(preset.Directory) {
		return preset, errors.New("请选择本机备份目录")
	}
	directory, err := os.Stat(preset.Directory)
	if err != nil {
		return preset, err
	}
	if !directory.IsDir() {
		return preset, errors.New("请选择本机备份目录")
	}
	preset.Directory = filepath.Clean(preset.Directory)
	if err := preset.validateRetention(); err != nil {
		return preset, err
	}
	if err := preset.normalizeSchedule(); err != nil {
		return preset, err
	}
	preset.NextRun = preset.nextBackupMinute(now)
	preset.Input.Path, preset.Input.Overwrite = "", false
	s.databaseBackupPresetMu.Lock()
	defer s.databaseBackupPresetMu.Unlock()
	records, revision, err := s.databaseBackupPresets()
	if err != nil {
		return preset, err
	}
	record := databaseBackupPresetRecord{DatabaseBackupPreset: preset, Signature: databaseBackupProfileSignature(target.profile), Engine: target.profile.Engine}
	record.ServerID = target.profile.ServerID
	record.NeedsPassword = target.password != ""
	if target.profile.ServerID != "" && target.profile.Transport != "local" {
		endpoint := target.workspace.transferTarget
		if preset.DailyAt != "" && endpoint.HostKey == "" {
			return preset, errors.New("请重新连接 SSH 并确认主机指纹后再保存计划")
		}
		record.SSH = &endpoint
	}
	for i, saved := range records {
		if saved.ID == preset.ID && saved.ProfileID == preset.ProfileID {
			if saved.Frequency == preset.Frequency && saved.ScheduleDay == preset.ScheduleDay && saved.DailyAt == preset.DailyAt && saved.NextRun != "" {
				record.NextRun = saved.NextRun
			}
			records[i] = record
			return record.DatabaseBackupPreset, s.replaceDatabaseBackupPreset(records, preset.ID, revision)
		}
	}
	if preset.ID != "" {
		return preset, errors.New("找不到备份配置")
	}
	if len(records) >= 100 {
		return preset, errors.New("最多可保存 100 个数据库备份配置")
	}
	preset.ID = uuid.NewString()
	record.ID = preset.ID
	return preset, s.writeDatabaseBackupPresets(append(records, record), revision)
}

// Called under databaseBackupPresetMu. A queued job must not open an
// obsolete target after an edit or deletion.
func (s *Service) replaceDatabaseBackupPreset(records []databaseBackupPresetRecord, id, revision string) error {
	if err := s.writeDatabaseBackupPresets(records, revision); err != nil {
		return err
	}
	if cancel := s.databaseBackupActive[id]; cancel != nil {
		cancel()
	}
	return nil
}

func (s *Service) DeleteDatabaseBackupPreset(profileID, id string) error {
	s.databaseBackupPresetMu.Lock()
	defer s.databaseBackupPresetMu.Unlock()
	records, revision, err := s.databaseBackupPresets()
	if err != nil {
		return err
	}
	for i, record := range records {
		if record.ID == id && record.ProfileID == profileID {
			return s.replaceDatabaseBackupPreset(append(records[:i], records[i+1:]...), id, revision)
		}
	}
	return nil
}

func databaseBackupPresetPath(directory string, now time.Time) string {
	return filepath.Join(directory, "backup-"+now.Format("20060102-150405")+"-"+uuid.NewString()+".tfbackup")
}

func (s *Service) CreateDatabaseBackupFromPreset(ctx context.Context, workspaceID, profileID, id string, progress func(DatabaseBackupProgress)) (DatabaseBackupResult, error) {
	s.databaseBackupPresetMu.Lock()
	records, _, err := s.databaseBackupPresets()
	s.databaseBackupPresetMu.Unlock()
	if err != nil {
		return DatabaseBackupResult{}, err
	}
	for _, record := range records {
		if record.ID != id || record.ProfileID != profileID {
			continue
		}
		input := record.Input
		input.preset = &record
		input.Path = databaseBackupPresetPath(record.Directory, time.Now())
		return s.CreateDatabaseBackup(ctx, workspaceID, profileID, input, progress)
	}
	return DatabaseBackupResult{}, errors.New("找不到备份配置")
}

func (s *Service) startDatabaseBackupSchedule() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelDatabaseBackupSchedule = cancel
	s.startDatabaseCleanupSchedule(ctx)
	_, _ = s.cron.AddFunc("* * * * *", func() {
		if err := s.runScheduledDatabaseBackups(ctx, time.Now()); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "定时备份: %v\n", err)
		}
	})
}
