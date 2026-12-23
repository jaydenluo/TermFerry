package database

import (
	"context"
	"termferry/internal/service"
	"time"
)

func (a *Database) ListDatabaseViews(workspaceID string, input service.DatabaseViewInput, requestID string) ([]service.DatabaseView, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) ([]service.DatabaseView, error) {
		return a.svc.ListDatabaseViews(ctx, workspaceID, input)
	})
}
func (a *Database) GetDatabaseView(workspaceID string, input service.DatabaseViewInput, requestID string) (service.DatabaseViewDetail, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Second, func(ctx context.Context) (service.DatabaseViewDetail, error) {
		return a.svc.GetDatabaseView(ctx, workspaceID, input)
	})
}
func (a *Database) ChangeDatabaseView(workspaceID string, input service.DatabaseViewChange, apply bool, requestID string) (service.DatabaseViewPlan, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 2*time.Minute, func(ctx context.Context) (service.DatabaseViewPlan, error) {
		return a.svc.ChangeDatabaseView(ctx, workspaceID, input, apply)
	})
}
