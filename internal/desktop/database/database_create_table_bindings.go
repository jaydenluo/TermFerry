package database

import (
	"context"
	"termferry/internal/service"
	"time"
)

func (a *Database) CreateDatabaseTable(workspaceID string, input service.DatabaseCreateTableInput, apply bool, requestID string) (service.DatabaseCreateTablePlan, error) {
	return withDatabaseRequest(a, workspaceID, requestID, time.Minute, func(ctx context.Context) (service.DatabaseCreateTablePlan, error) {
		return a.svc.CreateDatabaseTable(ctx, workspaceID, input, apply)
	})
}
