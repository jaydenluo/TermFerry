package service

import (
	"context"
	"database/sql"
	"errors"
)

var errDatabaseProfileReadOnly = errors.New("此连接已设为只读，禁止写入")

// Check the exact session supplying the pool, not a separately loaded profile.
// Editing a profile disconnects the old pool and can race with a new login.
func (s *Service) databaseTargetSession(workspaceID, profileID, database string, write bool) (*sql.DB, context.Context, string, error) {
	pool, life, engine, err := s.DatabaseSession(workspaceID, profileID, database)
	if err != nil || !write {
		return pool, life, engine, err
	}
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return nil, nil, "", err
	}
	if life != target.lifetime || life.Err() != nil {
		return nil, nil, "", context.Canceled
	}
	if target.profile.ReadOnly {
		return nil, nil, "", errDatabaseProfileReadOnly
	}
	return pool, life, engine, nil
}
