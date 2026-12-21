package database

import (
	"context"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/service"
)

func (a *Database) PreviewDatabaseCleanup(workspaceID, profileID string, input service.DatabaseCleanupInput, requestID string) (service.DatabaseCleanupPreview, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 25*time.Second, func(ctx context.Context) (service.DatabaseCleanupPreview, error) {
		return a.svc.PreviewDatabaseCleanup(ctx, workspaceID, profileID, input)
	})
}

func (a *Database) RunDatabaseCleanup(workspaceID, profileID, version string, input service.DatabaseCleanupInput, requestID string) (service.DatabaseCleanupResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseCleanupResult, error) {
		return a.svc.RunDatabaseCleanup(ctx, workspaceID, profileID, version, input, func(result service.DatabaseCleanupResult) {
			wailsruntime.EventsEmit(a.ctx(), "database:cleanup:progress:"+requestID, result)
		})
	})
}

func (a *Database) ScheduleDatabaseCleanup(workspaceID, profileID, version string, input service.DatabaseCleanupInput, at, requestID string) error {
	_, err := withDatabaseRequest(a, workspaceID, requestID, 25*time.Second, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.svc.ScheduleDatabaseCleanup(ctx, workspaceID, profileID, version, input, at)
	})
	return err
}

func (a *Database) ListDatabaseCleanupSchedules(profileID string) ([]service.DatabaseCleanupSchedule, error) {
	return a.svc.ListDatabaseCleanupSchedules(profileID)
}

func (a *Database) StopDatabaseCleanupSchedule(profileID, id string, remove bool) error {
	return a.svc.StopDatabaseCleanupSchedule(profileID, id, remove)
}
