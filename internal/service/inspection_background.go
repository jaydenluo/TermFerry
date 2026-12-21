package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"termferry/internal/store"
	"termferry/internal/vault"
)

const inspectionBackgroundSetting = "inspection_background_v1"

type InspectionBackground struct {
	Installed bool `json:"installed"`
	Enabled   bool `json:"enabled"`
	Running   bool `json:"running"`
}

// The desktop supplies the per-user login item. Tests substitute an isolated host.
type InspectionHost interface {
	Register() error
	Launch() error
	Remove() error
}

func (s *Service) InspectionBackground() (InspectionBackground, error) {
	var mode string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", inspectionBackgroundSetting).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return InspectionBackground{}, nil
	}
	if err != nil {
		return InspectionBackground{}, err
	}
	lock, err := inspectionLock(s.dataDir, "worker")
	if lock != nil {
		lock.Close()
	}
	return InspectionBackground{Installed: true, Enabled: mode == "enabled", Running: lock == nil && err == nil}, err
}

func (s *Service) ConfigureInspectionBackground(host InspectionHost, action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	control, err := waitInspectionLock(ctx, s.dataDir, "control")
	if err != nil {
		return err
	}
	defer control.Close()
	status, err := s.InspectionBackground()
	if err != nil {
		return err
	}
	switch action {
	case "resume":
		if !status.Enabled || status.Running {
			return nil
		}
		return s.launchInspectionWorker(ctx, host)
	case "enable":
		if status.Enabled && status.Running {
			return nil
		}
		// A crash during registration leaves a removable, inactive entry.
		if err := s.settings.Set(inspectionBackgroundSetting, "disabled"); err != nil {
			return err
		}
		if err := host.Register(); err != nil {
			if !status.Installed {
				return errors.Join(err, s.settings.Delete(inspectionBackgroundSetting))
			}
			return err
		}
		if err := s.settings.Set(inspectionBackgroundSetting, "enabled"); err != nil {
			return errors.Join(err, host.Remove())
		}
		if err := s.launchInspectionWorker(ctx, host); err != nil {
			return errors.Join(err, s.stopInspectionWorker(ctx, host))
		}
		return nil
	case "disable", "uninstall":
		if !status.Installed {
			return nil
		}
		if err := s.stopInspectionWorker(ctx, host); err != nil {
			return err
		}
		if action == "uninstall" {
			return s.settings.Delete(inspectionBackgroundSetting)
		}
		return nil
	default:
		return errors.New("无效的后台巡检操作")
	}
}

func (s *Service) launchInspectionWorker(ctx context.Context, host InspectionHost) error {
	if err := host.Launch(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return errors.New("后台巡检启动超时")
		case <-time.After(100 * time.Millisecond):
			status, err := s.InspectionBackground()
			if err != nil || status.Running {
				return err
			}
		}
	}
}

func (s *Service) stopInspectionWorker(ctx context.Context, host InspectionHost) error {
	if err := s.settings.Set(inspectionBackgroundSetting, "disabled"); err != nil {
		return err
	}
	removeErr := host.Remove()
	// Do not acknowledge stop until the sampling loop has released ownership.
	lock, err := waitInspectionLock(ctx, s.dataDir, "worker")
	if lock != nil {
		lock.Close()
	}
	return errors.Join(removeErr, err)
}

func (s *Service) backgroundEnabled() bool {
	return s.settings.Get(inspectionBackgroundSetting, "") == "enabled"
}

// RunInspectionBackground opens only existing inspection dependencies. Never
// start desktop cron, database backups, tool servers or authorization flows.
func RunInspectionBackground(ctx context.Context, dir string, notify func([]InspectionNotice)) error {
	path := filepath.Join(dir, "skmanager.db")
	db, err := store.OpenExisting(path)
	if err != nil {
		return err
	}
	defer db.Close()
	s := &Service{dataDir: dir, db: db, settings: store.NewSettingRepo(db),
		keys: store.NewKeyRepo(db), servers: store.NewServerRepo(db), bindings: store.NewBindingRepo(db)}
	if !s.backgroundEnabled() {
		return nil
	}
	credentials, err := vault.OpenForInspection(dir)
	if err != nil {
		return err
	}
	defer credentials.Close()
	s.credentials, s.vault = credentials, credentials.Namespace(vault.Server)
	// A concurrent status read may briefly hold this lock.
	ready, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	worker, err := waitInspectionLock(ready, dir, "worker")
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	if err != nil {
		return err
	}
	defer worker.Close()
	return s.runBackgroundInspections(ctx, notify)
}

func (s *Service) runBackgroundInspections(parent context.Context, notify func([]InspectionNotice)) error {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !s.backgroundEnabled() {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	// No prepare/start capability and no live desktop observations.
	runner := inspectionRunner{service: s, now: time.Now, sample: s.sampleInspection,
		live: map[string]InspectionSample{}, notify: notify, background: true}
	for ctx.Err() == nil && s.backgroundEnabled() {
		owner, err := inspectionLock(s.dataDir, "schedule")
		if err != nil {
			return err
		}
		if owner != nil {
			err = runner.recover()
			if err == nil {
				err = runner.tick(ctx)
			}
			owner.Close()
			if err != nil {
				return fmt.Errorf("后台巡检失败: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}
