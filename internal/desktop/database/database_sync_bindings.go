package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) PreviewDatabaseSync(input service.DatabaseSyncInput, requestID string) (service.DatabaseSyncJob, error) {
	return withDatabaseRequest(a, input.Comparison.Source.WorkspaceID, requestID, 10*time.Minute, func(ctx context.Context) (service.DatabaseSyncJob, error) {
		return a.svc.PreviewDatabaseSync(ctx, input)
	})
}

func (a *Database) RunDatabaseSync(input service.DatabaseSyncRunInput, requestID string) (service.DatabaseSyncJob, error) {
	return withDatabaseRequest(a, input.SourceWorkspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseSyncJob, error) {
		return a.svc.RunDatabaseSync(ctx, input)
	})
}

func (a *Database) GetDatabaseSync(jobID string) (service.DatabaseSyncJob, error) {
	return a.svc.GetDatabaseSync(jobID)
}

func (a *Database) GetDatabaseSyncGroup(jobID string) ([]service.DatabaseSyncJob, error) {
	return a.svc.GetDatabaseSyncGroup(jobID)
}

func (a *Database) SaveDatabaseSyncSelection(input service.DatabaseSyncSelectionInput) (service.DatabaseSyncJob, error) {
	return a.svc.SaveDatabaseSyncSelection(input)
}
