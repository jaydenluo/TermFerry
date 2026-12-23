package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) ExecuteDatabaseRoutine(workspaceID string, input service.DatabaseRoutineAction, requestID string) (service.DatabaseQueryResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (service.DatabaseQueryResult, error) {
		return a.svc.ExecuteDatabaseRoutine(ctx, workspaceID, input)
	})
}
