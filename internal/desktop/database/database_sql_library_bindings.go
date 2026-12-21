package database

import "termferry/internal/service"

func (a *Database) ListDatabaseSQLRecords(profileID string) ([]service.DatabaseSQLRecord, error) {
	return a.svc.ListDatabaseSQLRecords(profileID)
}

func (a *Database) SaveDatabaseSQLFavorite(profileID string, record service.DatabaseSQLRecord) error {
	return a.svc.SaveDatabaseSQLFavorite(profileID, record)
}

func (a *Database) DeleteDatabaseSQLRecord(profileID, id string) error {
	return a.svc.DeleteDatabaseSQLRecord(profileID, id)
}

func (a *Database) ClearDatabaseSQLHistory(profileID string) error {
	return a.svc.ClearDatabaseSQLHistory(profileID)
}
