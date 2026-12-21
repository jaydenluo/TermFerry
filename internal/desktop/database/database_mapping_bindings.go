package database

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *Database) ConfigureDatabaseMapping(input service.DatabaseMappingInput, requestID string) (service.DatabaseMappingResult, error) {
	return withDatabaseRequest(a, input.Source.WorkspaceID, requestID, 2*time.Minute, func(ctx context.Context) (service.DatabaseMappingResult, error) {
		return a.svc.ConfigureDatabaseMapping(ctx, input)
	})
}
