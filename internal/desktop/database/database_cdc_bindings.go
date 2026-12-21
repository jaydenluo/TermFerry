package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) InitializeDatabaseCDC(input service.DatabaseCDCInput, requestID string) (service.DatabaseCDCResult, error) {
	return withDatabaseRequest(a, input.Source.WorkspaceID, requestID, 20*time.Minute, func(ctx context.Context) (service.DatabaseCDCResult, error) {
		return a.svc.InitializeDatabaseCDC(ctx, input)
	})
}

func (a *Database) PollDatabaseCDC(input service.DatabaseCDCPollInput, requestID string) (service.DatabaseCDCResult, error) {
	return withDatabaseRequest(a, input.SourceWorkspaceID, requestID, time.Minute, func(ctx context.Context) (service.DatabaseCDCResult, error) {
		return a.svc.PollDatabaseCDC(ctx, input)
	})
}
