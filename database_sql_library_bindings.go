package main

import "termferry/internal/service"

func (a *App) ListDatabaseSQLRecords(profileID string) ([]service.DatabaseSQLRecord, error) {
	return a.svc.ListDatabaseSQLRecords(profileID)
}

func (a *App) SaveDatabaseSQLFavorite(profileID string, record service.DatabaseSQLRecord) error {
	return a.svc.SaveDatabaseSQLFavorite(profileID, record)
}

func (a *App) DeleteDatabaseSQLRecord(profileID, id string) error {
	return a.svc.DeleteDatabaseSQLRecord(profileID, id)
}

func (a *App) ClearDatabaseSQLHistory(profileID string) error {
	return a.svc.ClearDatabaseSQLHistory(profileID)
}
