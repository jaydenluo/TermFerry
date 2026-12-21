package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) CompareDatabaseStructure(input service.DatabaseStructureCompareInput, requestID string) (service.DatabaseStructureCompareResult, error) {
	return withDatabaseRequest(a, input.Source.WorkspaceID, requestID, 10*time.Minute, func(ctx context.Context) (service.DatabaseStructureCompareResult, error) {
		return a.svc.CompareDatabaseStructure(ctx, input)
	})
}

func (a *Database) CompareDatabaseData(input service.DatabaseDataCompareInput, requestID string) (service.DatabaseDataCompareResult, error) {
	return withDatabaseRequest(a, input.Source.WorkspaceID, requestID, 24*time.Hour, func(ctx context.Context) (service.DatabaseDataCompareResult, error) {
		return a.svc.CompareDatabaseData(ctx, input)
	})
}
