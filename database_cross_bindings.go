package main

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *App) PreviewDatabaseCross(input service.DatabaseCrossInput, requestID string) (service.DatabaseCrossResult, error) {
	return withDatabaseRequest(a, input.Source.WorkspaceID, requestID, 10*time.Minute, func(ctx context.Context) (service.DatabaseCrossResult, error) {
		return a.svc.PreviewDatabaseCross(ctx, input)
	})
}

func (a *App) RunDatabaseCross(workspaceID string, input service.DatabaseCrossRunInput, requestID string) (service.DatabaseCrossResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 20*time.Minute, func(ctx context.Context) (service.DatabaseCrossResult, error) {
		return a.svc.RunDatabaseCross(ctx, input)
	})
}
