package main

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *App) PreviewDatabaseSync(input service.DatabaseSyncInput, requestID string) (service.DatabaseSyncJob, error) {
	return withDatabaseRequest(a, input.Comparison.Source.WorkspaceID, requestID, 10*time.Minute, func(ctx context.Context) (service.DatabaseSyncJob, error) {
		return a.svc.PreviewDatabaseSync(ctx, input)
	})
}

func (a *App) RunDatabaseSync(input service.DatabaseSyncRunInput, requestID string) (service.DatabaseSyncJob, error) {
	return withDatabaseRequest(a, input.SourceWorkspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseSyncJob, error) {
		return a.svc.RunDatabaseSync(ctx, input)
	})
}

func (a *App) GetDatabaseSync(jobID string) (service.DatabaseSyncJob, error) {
	return a.svc.GetDatabaseSync(jobID)
}

func (a *App) GetDatabaseSyncGroup(jobID string) ([]service.DatabaseSyncJob, error) {
	return a.svc.GetDatabaseSyncGroup(jobID)
}

func (a *App) SaveDatabaseSyncSelection(input service.DatabaseSyncSelectionInput) (service.DatabaseSyncJob, error) {
	return a.svc.SaveDatabaseSyncSelection(input)
}
