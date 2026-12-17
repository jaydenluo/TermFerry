package main

import (
	"context"
	"fmt"
	"time"

	"termferry/internal/service"
)

func (a *App) ListDatabaseProfiles(workspaceID string) ([]service.DatabaseProfile, error) {
	return a.svc.ListDatabaseProfiles(workspaceID)
}

func (a *App) ListSavedDatabaseProfiles() ([]service.DatabaseProfile, error) {
	return a.svc.ListSavedDatabaseProfiles()
}

func (a *App) SaveDatabaseProfile(workspaceID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.SaveDatabaseProfile(workspaceID, input)
}

func (a *App) CreateDatabaseProfile(serverID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.CreateDatabaseProfile(serverID, input)
}

func (a *App) UpdateSavedDatabaseProfile(previousServerID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.UpdateSavedDatabaseProfile(previousServerID, input)
}

func (a *App) DeleteSavedDatabaseProfile(serverID, profileID string) error {
	return a.svc.DeleteSavedDatabaseProfile(serverID, profileID)
}

func (a *App) DisconnectSavedDatabaseProfile(serverID, profileID string) error {
	return a.svc.DisconnectSavedDatabaseProfile(serverID, profileID)
}

func (a *App) GetSavedDatabaseProfilePassword(serverID, profileID string) (string, error) {
	return a.svc.GetSavedDatabaseProfilePassword(serverID, profileID)
}

func (a *App) DeleteDatabaseProfile(workspaceID, profileID string) error {
	return a.svc.DeleteDatabaseProfile(workspaceID, profileID)
}

func (a *App) GetSavedDatabasePassword(workspaceID, profileID string) (string, error) {
	return a.svc.GetSavedDatabasePassword(workspaceID, profileID)
}

func (a *App) TestDatabaseConnection(workspaceID string, input service.DatabaseConnectionInput) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.TestDatabaseConnection(ctx, workspaceID, input)
}

func (a *App) OpenDatabaseConnection(workspaceID, profileID, password string) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.OpenDatabaseConnection(ctx, workspaceID, profileID, password)
}

func (a *App) OpenDatabaseConnectionAndRemember(workspaceID, profileID, password string) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.OpenDatabaseConnectionAndRemember(ctx, workspaceID, profileID, password)
}

func (a *App) CloseDatabaseConnection(workspaceID, profileID string) error {
	return a.svc.CloseDatabaseConnection(workspaceID, profileID)
}

func (a *App) DatabaseDockerNetworks(workspaceID, containerID string) ([]service.DatabaseDockerNetwork, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.DatabaseDockerNetworks(ctx, workspaceID, containerID)
}

func (a *App) DiscoverDatabases(workspaceID, requestID string) (service.DatabaseDiscoveryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseDiscoveryResult, error) {
		return a.svc.DiscoverDatabases(ctx, workspaceID)
	})
}

type databaseRequestKey struct {
	workspaceID string
	requestID   string
}

type databaseRequest struct{ cancel context.CancelFunc }

func withDatabaseRequest[T any](a *App, workspaceID, requestID string, timeout time.Duration, run func(context.Context) (T, error)) (T, error) {
	var empty T
	if len(requestID) < 1 || len(requestID) > 100 || workspaceID == "" {
		return empty, fmt.Errorf("无效的数据库请求 ID")
	}
	key := databaseRequestKey{workspaceID: workspaceID, requestID: requestID}
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	defer cancel()
	request := &databaseRequest{cancel: cancel}
	if _, exists := a.databaseRequests.LoadOrStore(key, request); exists {
		return empty, context.Canceled
	}
	defer a.databaseRequests.CompareAndDelete(key, request)
	return run(ctx)
}

func (a *App) CancelDatabaseRequest(workspaceID, requestID string) {
	if len(requestID) < 1 || len(requestID) > 100 || workspaceID == "" {
		return
	}
	key := databaseRequestKey{workspaceID: workspaceID, requestID: requestID}
	// Keep a short-lived record if cancellation arrives before Wails starts the request.
	cancelled := &databaseRequest{}
	if entry, exists := a.databaseRequests.LoadOrStore(key, cancelled); exists {
		if cancel := entry.(*databaseRequest).cancel; cancel != nil {
			cancel()
		}
		return
	}
	time.AfterFunc(30*time.Second, func() { a.databaseRequests.CompareAndDelete(key, cancelled) })
}

func (a *App) ListDatabaseCatalog(workspaceID string, input service.DatabaseCatalogInput, requestID string) (service.DatabaseCatalog, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseCatalog, error) {
		return a.svc.ListDatabaseCatalog(ctx, workspaceID, input)
	})
}

func (a *App) GetDatabaseTableStructure(workspaceID string, input service.DatabaseTableInput, requestID string) (service.DatabaseTableStructure, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseTableStructure, error) {
		return a.svc.GetDatabaseTableStructure(ctx, workspaceID, input)
	})
}

func (a *App) PreviewDatabaseTable(workspaceID string, input service.DatabasePreviewInput, requestID string) (service.DatabaseQueryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (service.DatabaseQueryResult, error) {
		return a.svc.PreviewDatabaseTable(ctx, workspaceID, input)
	})
}

func (a *App) RunDatabaseQuery(workspaceID string, input service.DatabaseQueryInput, requestID string) (service.DatabaseQueryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (service.DatabaseQueryResult, error) {
		return a.svc.RunDatabaseQuery(ctx, workspaceID, input)
	})
}

func (a *App) UpdateDatabaseCell(workspaceID string, input service.DatabaseCellEditInput) error {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	return a.svc.UpdateDatabaseCell(ctx, workspaceID, input)
}

func (a *App) UpdateDatabaseCells(workspaceID string, input service.DatabaseBatchEditInput) error {
	ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
	defer cancel()
	return a.svc.UpdateDatabaseCells(ctx, workspaceID, input)
}

func (a *App) UpdateDatabaseCellsInTab(workspaceID string, input service.DatabaseBatchEditInput, requestID string) error {
	_, err := withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.svc.UpdateDatabaseCells(ctx, workspaceID, input)
	})
	return err
}
