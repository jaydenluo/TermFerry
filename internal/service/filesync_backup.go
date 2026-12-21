package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"termferry/internal/filesync"
)

type FileSyncBackup struct {
	ID        string    `json:"id"`
	RunID     string    `json:"runId"`
	Path      string    `json:"path"`
	CreatedAt time.Time `json:"createdAt"`
}

type fileSyncBackupRecord struct {
	FileSyncBackup
	Target filesync.Endpoint
	Root   string
	Host   string
	File   filesync.OverwriteBackup
}

func syncDestination(task filesync.Task) filesync.Endpoint {
	if task.Direction == "left" {
		return task.Left
	}
	return task.Right
}

func syncBackupEnabled(task filesync.Task) bool {
	if !task.BackupBeforeOverwrite || task.ID == "" {
		return false
	}
	_, err := uploadSource(task)
	return err == nil
}

func (s *Service) syncBackupDir(taskID string) (string, error) {
	if id, err := uuid.Parse(taskID); err != nil || id.String() != taskID {
		return "", errors.New("同步任务标识无效")
	}
	return filepath.Join(s.dataDir, "file-sync-backups", taskID), nil
}

func (s *Service) saveFileSyncBackup(task filesync.Task, runID string, tree *syncTree) filesync.BeforeOverwrite {
	return func(ctx context.Context, target filesync.Tree, name, staged string) error {
		root, err := s.syncBackupDir(task.ID)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(root, 0700); err != nil {
			return err
		}
		id := uuid.NewString()
		dir := filepath.Join(root, id)
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		saved := false
		defer func() {
			if !saved {
				_ = os.RemoveAll(dir)
			}
		}()
		output, err := os.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		old, backupErr := filesync.SaveOverwriteBackup(ctx, target, name, staged, output)
		if backupErr == nil {
			backupErr = output.Sync()
		}
		if err := errors.Join(backupErr, output.Close()); err != nil {
			return err
		}
		data, err := json.Marshal(fileSyncBackupRecord{
			FileSyncBackup: FileSyncBackup{ID: id, RunID: runID, Path: name, CreatedAt: time.Now().UTC()},
			Target:         syncDestination(task), Root: tree.root, Host: syncHostIdentity(tree), File: old,
		})
		if err != nil {
			return err
		}
		journal, err := os.OpenFile(filepath.Join(dir, "record.tmp"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := journal.Write(data)
		if err := errors.Join(writeErr, journal.Sync(), journal.Close()); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(dir, "record.tmp"), filepath.Join(dir, "record.json")); err != nil {
			return err
		}
		saved = true
		return nil
	}
}

func readSyncBackup(dir string) (fileSyncBackupRecord, error) {
	var record fileSyncBackupRecord
	data, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, err
	}
	if record.ID != filepath.Base(dir) || record.Path != record.File.Path {
		return record, errors.New("同步备份记录无效")
	}
	return record, nil
}

func (s *Service) ListFileSyncBackups(taskID string) ([]FileSyncBackup, error) {
	root, err := s.syncBackupDir(taskID)
	if err != nil {
		return nil, err
	}
	backups := []FileSyncBackup{}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return backups, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		record, err := readSyncBackup(filepath.Join(root, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		backups = append(backups, record.FileSyncBackup)
	}
	slices.SortFunc(backups, func(a, b FileSyncBackup) int {
		if byTime := b.CreatedAt.Compare(a.CreatedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.Path, b.Path)
	})
	return backups, nil
}

func (s *Service) RestoreFileSyncBackup(task filesync.Task, backupID string, prompt AuthPrompt) error {
	if id, err := uuid.Parse(backupID); err != nil || id.String() != backupID {
		return errors.New("同步备份标识无效")
	}
	root, err := s.syncBackupDir(task.ID)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, backupID)
	record, err := readSyncBackup(dir)
	if err != nil {
		return fmt.Errorf("读取同步备份: %w", err)
	}
	if record.Target.ServerID == "" || record.Target != syncDestination(task) {
		return errors.New("任务的远程目录已变更，无法恢复此版本")
	}
	state := &s.fileSync
	state.mu.Lock()
	if state.cancel != nil || state.comparison != nil {
		state.mu.Unlock()
		return errors.New("请等待当前文件同步操作结束")
	}
	if err := s.validateSavedUploadTask(task); err != nil {
		state.mu.Unlock()
		return err
	}
	ctx, operation := filesync.NewOperation(15 * time.Minute)
	state.comparison = operation
	state.mu.Unlock()
	defer func() {
		operation.Stop()
		state.mu.Lock()
		state.comparison = nil
		state.mu.Unlock()
	}()
	source, _, err := filesync.OpenLocal(dir)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := s.openSyncTree(ctx, record.Target, prompt)
	if err != nil {
		return err
	}
	defer target.close()
	if target.root != record.Root || syncHostIdentity(target) != record.Host {
		return errors.New("任务的远程目录已变更，无法恢复此版本")
	}
	return filesync.RestoreOverwriteBackup(ctx, source, target.Tree, record.File)
}
