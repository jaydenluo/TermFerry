package database

import (
	"context"
	"fmt"
	"time"

	"termferry/internal/service"
)

func (a *Database) ListDatabaseProfiles(workspaceID string) ([]service.DatabaseProfile, error) {
	return a.svc.ListDatabaseProfiles(workspaceID)
}

func (a *Database) ListSavedDatabaseProfiles() ([]service.DatabaseProfile, error) {
	return a.svc.ListSavedDatabaseProfiles()
}

func (a *Database) SaveDatabaseProfile(workspaceID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.SaveDatabaseProfile(workspaceID, input)
}

func (a *Database) CreateDatabaseProfile(serverID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.CreateDatabaseProfile(serverID, input)
}

func (a *Database) UpdateSavedDatabaseProfile(previousServerID string, input service.DatabaseConnectionInput) (service.DatabaseProfile, error) {
	return a.svc.UpdateSavedDatabaseProfile(previousServerID, input)
}

func (a *Database) DeleteSavedDatabaseProfile(serverID, profileID string) error {
	return a.svc.DeleteSavedDatabaseProfile(serverID, profileID)
}

func (a *Database) DisconnectSavedDatabaseProfile(serverID, profileID string) error {
	return a.svc.DisconnectSavedDatabaseProfile(serverID, profileID)
}

func (a *Database) GetSavedDatabaseProfilePassword(serverID, profileID string) (string, error) {
	return a.svc.GetSavedDatabaseProfilePassword(serverID, profileID)
}

func (a *Database) DeleteDatabaseProfile(workspaceID, profileID string) error {
	return a.svc.DeleteDatabaseProfile(workspaceID, profileID)
}

func (a *Database) GetSavedDatabasePassword(workspaceID, profileID string) (string, error) {
	return a.svc.GetSavedDatabasePassword(workspaceID, profileID)
}

func (a *Database) TestDatabaseConnection(workspaceID string, input service.DatabaseConnectionInput) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.TestDatabaseConnection(ctx, workspaceID, input)
}

func (a *Database) OpenDatabaseConnection(workspaceID, profileID, password string) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.OpenDatabaseConnection(ctx, workspaceID, profileID, password)
}

func (a *Database) OpenDatabaseConnectionAndRemember(workspaceID, profileID, password string) (service.DatabaseConnectionInfo, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.OpenDatabaseConnectionAndRemember(ctx, workspaceID, profileID, password)
}

func (a *Database) CloseDatabaseConnection(workspaceID, profileID string) error {
	return a.svc.CloseDatabaseConnection(workspaceID, profileID)
}

func (a *Database) DatabaseDockerNetworks(workspaceID, containerID string) ([]service.DatabaseDockerNetwork, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.DatabaseDockerNetworks(ctx, workspaceID, containerID)
}

func (a *Database) DiscoverDatabases(workspaceID, requestID string) (service.DatabaseDiscoveryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseDiscoveryResult, error) {
		return a.svc.DiscoverDatabases(ctx, workspaceID)
	})
}

type databaseRequestKey struct {
	workspaceID string
	requestID   string
}

type databaseRequest struct{ cancel context.CancelFunc }

func withDatabaseRequest[T any](a *Database, workspaceID, requestID string, timeout time.Duration, run func(context.Context) (T, error)) (T, error) {
	var empty T
	if len(requestID) < 1 || len(requestID) > 100 || workspaceID == "" {
		return empty, fmt.Errorf("无效的数据库请求 ID")
	}
	key := databaseRequestKey{workspaceID: workspaceID, requestID: requestID}
	ctx, cancel := context.WithTimeout(a.ctx(), timeout)
	defer cancel()
	request := &databaseRequest{cancel: cancel}
	if _, exists := a.databaseRequests.LoadOrStore(key, request); exists {
		return empty, context.Canceled
	}
	defer a.databaseRequests.CompareAndDelete(key, request)
	return run(ctx)
}

func (a *Database) CancelDatabaseRequest(workspaceID, requestID string) {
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

func (a *Database) ListDatabaseCatalog(workspaceID string, input service.DatabaseCatalogInput, requestID string) (service.DatabaseCatalog, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseCatalog, error) {
		return a.svc.ListDatabaseCatalog(ctx, workspaceID, input)
	})
}

func (a *Database) GetDatabaseRoutine(workspaceID string, input service.DatabaseRoutineInput, requestID string) (service.DatabaseRoutineDetail, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseRoutineDetail, error) {
		return a.svc.GetDatabaseRoutine(ctx, workspaceID, input)
	})
}

func (a *Database) GetDatabaseTableStructure(workspaceID string, input service.DatabaseTableInput, requestID string) (service.DatabaseTableStructure, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseTableStructure, error) {
		return a.svc.GetDatabaseTableStructure(ctx, workspaceID, input)
	})
}

func (a *Database) PreviewDatabaseTable(workspaceID string, input service.DatabasePreviewInput, requestID string) (service.DatabaseQueryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (service.DatabaseQueryResult, error) {
		return a.svc.PreviewDatabaseTable(ctx, workspaceID, input)
	})
}

func (a *Database) RunDatabaseQuery(workspaceID string, input service.DatabaseQueryInput, requestID string) (service.DatabaseQueryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (service.DatabaseQueryResult, error) {
		return a.svc.RunDatabaseQuery(ctx, workspaceID, input)
	})
}

func (a *Database) UpdateDatabaseCell(workspaceID string, input service.DatabaseCellEditInput) error {
	ctx, cancel := context.WithTimeout(a.ctx(), 20*time.Second)
	defer cancel()
	return a.svc.UpdateDatabaseCell(ctx, workspaceID, input)
}

func (a *Database) UpdateDatabaseCells(workspaceID string, input service.DatabaseBatchEditInput) error {
	ctx, cancel := context.WithTimeout(a.ctx(), time.Minute)
	defer cancel()
	return a.svc.UpdateDatabaseCells(ctx, workspaceID, input)
}

func (a *Database) UpdateDatabaseCellsInTab(workspaceID string, input service.DatabaseBatchEditInput, requestID string) error {
	_, err := withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, a.svc.UpdateDatabaseCells(ctx, workspaceID, input)
	})
	return err
}
