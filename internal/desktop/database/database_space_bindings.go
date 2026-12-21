package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) ReadDatabaseSpace(workspaceID, profileID string, input service.DatabaseSpaceInput, requestID string) (service.DatabaseSpaceResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Second, func(ctx context.Context) (service.DatabaseSpaceResult, error) {
		return a.svc.ReadDatabaseSpace(ctx, workspaceID, profileID, input)
	})
}
