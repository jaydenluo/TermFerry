package database

import (
	"context"
	"errors"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/service"
)

func (a *Database) CreateDatabaseBackup(workspaceID, profileID string, input service.DatabaseBackupInput, requestID string) (service.DatabaseBackupResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseBackupResult, error) {
		return a.svc.CreateDatabaseBackup(ctx, workspaceID, profileID, input, func(progress service.DatabaseBackupProgress) {
			wailsruntime.EventsEmit(a.ctx(), "database:backup:progress:"+requestID, progress)
		})
	})
}

func (a *Database) VerifyDatabaseBackup(workspaceID, path, requestID string) (service.DatabaseBackupManifest, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseBackupManifest, error) {
		return a.svc.VerifyDatabaseBackup(ctx, path)
	})
}

func (a *Database) PreviewDatabaseRestore(workspaceID, profileID string, input service.DatabaseRestoreInput, requestID string) (service.DatabaseRestorePreview, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseRestorePreview, error) {
		return a.svc.PreviewDatabaseRestore(ctx, workspaceID, profileID, input)
	})
}

func (a *Database) RestoreDatabaseBackup(workspaceID, profileID string, input service.DatabaseRestoreInput, requestID string) (service.DatabaseRestoreResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseRestoreResult, error) {
		return a.svc.RestoreDatabaseBackup(ctx, workspaceID, profileID, input)
	})
}

func (a *Database) ListDatabaseBackupJobs() ([]service.DatabaseBackupJob, error) {
	return a.svc.ListDatabaseBackupJobs()
}

func (a *Database) ListDatabaseBackupPresets(profileID string) ([]service.DatabaseBackupPreset, error) {
	return a.svc.ListDatabaseBackupPresets(profileID)
}

func (a *Database) SaveDatabaseBackupPreset(workspaceID string, input service.DatabaseBackupPreset) (service.DatabaseBackupPreset, error) {
	return a.svc.SaveDatabaseBackupPreset(workspaceID, input)
}

func (a *Database) DeleteDatabaseBackupPreset(profileID, id string) error {
	return a.svc.DeleteDatabaseBackupPreset(profileID, id)
}

func (a *Database) CreateDatabaseBackupFromPreset(workspaceID, profileID, presetID, requestID string) (service.DatabaseBackupResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseBackupResult, error) {
		return a.svc.CreateDatabaseBackupFromPreset(ctx, workspaceID, profileID, presetID, func(progress service.DatabaseBackupProgress) {
			wailsruntime.EventsEmit(a.ctx(), "database:backup:progress:"+requestID, progress)
		})
	})
}

func (a *Database) PreviewDatabaseBackupRetention(workspaceID, profileID, presetID, requestID string) (service.DatabaseRetentionReport, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseRetentionReport, error) {
		return a.svc.PreviewDatabaseBackupRetention(ctx, workspaceID, profileID, presetID)
	})
}

// Keep the one-time passphrase outside the serializable preset input.
func (a *Database) CreateEncryptedDatabaseBackup(workspaceID, profileID string, input service.DatabaseBackupInput, passphrase, requestID string) (service.DatabaseBackupResult, error) {
	if passphrase == "" {
		return service.DatabaseBackupResult{}, errors.New("请输入备份口令")
	}
	input.Passphrase = passphrase
	return a.CreateDatabaseBackup(workspaceID, profileID, input, requestID)
}

func (a *Database) VerifyDatabaseBackupWithPassphrase(workspaceID, path, passphrase, requestID string) (service.DatabaseBackupManifest, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseBackupManifest, error) {
		return a.svc.VerifyDatabaseBackupWithPassphrase(ctx, path, passphrase)
	})
}

func (a *Database) RestoreSQLiteBackup(workspaceID, path, passphrase, digest, destination, requestID string) error {
	_, err := withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.svc.RestoreSQLiteBackup(ctx, path, passphrase, digest, destination)
	})
	return err
}
