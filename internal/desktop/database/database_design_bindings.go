package database

import (
	"context"
	"termferry/internal/service"
	"time"
)

func (a *Database) PreviewDatabaseDesign(workspaceID string, input service.DatabaseDesignInput, requestID string) (service.DatabaseDesignResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 60*time.Second, func(ctx context.Context) (service.DatabaseDesignResult, error) {
		return a.svc.PreviewDatabaseDesign(ctx, workspaceID, input)
	})
}
func (a *Database) ApplyDatabaseDesign(workspaceID string, input service.DatabaseDesignInput, requestID string) (service.DatabaseDesignResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 5*time.Minute, func(ctx context.Context) (service.DatabaseDesignResult, error) {
		return a.svc.ApplyDatabaseDesign(ctx, workspaceID, input)
	})
}
