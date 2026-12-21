package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) GetDorisTable(workspaceID, profileID, database, table, requestID string) (service.DorisTable, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (service.DorisTable, error) {
		return a.svc.GetDorisTable(ctx, workspaceID, profileID, database, table)
	})
}

func (a *Database) ProbeDorisStreamLoad(workspaceID, profileID, database, table, requestID string) (service.DorisStreamLoadProbe, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (service.DorisStreamLoadProbe, error) {
		return a.svc.ProbeDorisStreamLoad(ctx, workspaceID, profileID, database, table)
	})
}

func (a *Database) TransferDorisTable(workspaceID, profileID string, input service.DorisTransferInput, requestID string) (service.DorisStreamLoadResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Minute, func(ctx context.Context) (service.DorisStreamLoadResult, error) {
		return a.svc.TransferDorisTable(ctx, workspaceID, profileID, input)
	})
}

func (a *Database) GetDorisLoadState(workspaceID, profileID, database, label, requestID string) (string, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (string, error) {
		return a.svc.GetDorisLoadState(ctx, workspaceID, profileID, database, label)
	})
}

func (a *Database) ListDorisHistory(workspace, profile, database, table, batch, id string) ([]service.DorisStreamLoadResult, error) {
	return withDatabaseRequest(a, workspace, id, 30*time.Second, func(ctx context.Context) ([]service.DorisStreamLoadResult, error) {
		return a.svc.ListDorisHistory(ctx, workspace, profile, database, table, batch)
	})
}

func (a *Database) CheckDorisHistory(workspace, profile, database, table, batch, id string) (service.DorisStreamLoadResult, error) {
	return withDatabaseRequest(a, workspace, id, 30*time.Second, func(ctx context.Context) (service.DorisStreamLoadResult, error) {
		return a.svc.CheckDorisHistory(ctx, workspace, profile, database, table, batch)
	})
}
