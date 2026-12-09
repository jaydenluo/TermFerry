package store

import "termferry/internal/model"

// ImportConfiguration adds groups, server profiles and sync tasks in one transaction.
func (d *DB) ImportConfiguration(groups []string, servers []model.Server, syncKey, syncTasks string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, group := range groups {
		if _, err = tx.Exec(`INSERT INTO server_groups(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, group); err != nil {
			return err
		}
	}
	for i := range servers {
		if err = insertServer(tx, &servers[i]); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, syncKey, syncTasks); err != nil {
		return err
	}
	return tx.Commit()
}
