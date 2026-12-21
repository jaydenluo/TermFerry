package store

import "termferry/internal/model"

// ImportConfiguration merges or replaces groups, server profiles and sync tasks in one transaction.
func (d *DB) ImportConfiguration(groups []string, servers []model.Server, syncKey, syncTasks, comparisonPrefix string, replace bool) ([]string, error) {
	return d.ImportConfigurationSections(groups, servers, syncKey, syncTasks, comparisonPrefix, ConfigurationImportOptions{
		WriteTasks: true, ReplaceServers: replace, ReplaceGroups: replace, ReplaceTasks: replace,
	})
}

type ConfigurationImportOptions struct {
	WriteTasks       bool
	ReplaceServers   bool
	ReplaceGroups    bool
	ReplaceTasks     bool
	DatabaseProfiles []DatabaseProfileRecord
}

// DatabaseProfileRecord carries connection metadata and any locally retained encrypted password.
type DatabaseProfileRecord struct {
	ID, ServerID      string
	JSON              []byte
	EncryptedPassword []byte
}

func (d *DB) ImportConfigurationSections(groups []string, servers []model.Server, syncKey, syncTasks, comparisonPrefix string, options ConfigurationImportOptions) ([]string, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var deletedIDs []string
	if options.ReplaceServers {
		rows, err := tx.Query(`DELETE FROM servers RETURNING id`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			deletedIDs = append(deletedIDs, id)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if options.ReplaceGroups {
		if _, err := tx.Exec(`DELETE FROM server_groups`); err != nil {
			return nil, err
		}
	}
	if options.ReplaceTasks || options.ReplaceServers {
		if _, err := tx.Exec(`DELETE FROM settings WHERE substr(k, 1, length(?)) = ?`, comparisonPrefix, comparisonPrefix); err != nil {
			return nil, err
		}
	}
	for _, group := range groups {
		if _, err = tx.Exec(`INSERT INTO server_groups(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, group); err != nil {
			return nil, err
		}
	}
	for i := range servers {
		if err = insertServer(tx, &servers[i]); err != nil {
			return nil, err
		}
	}
	for _, profile := range options.DatabaseProfiles {
		if _, err := tx.Exec("INSERT INTO database_profiles (id,server_id,profile,password) VALUES (?,NULLIF(?, ''),?,coalesce(?, ''))", profile.ID, profile.ServerID, profile.JSON, profile.EncryptedPassword); err != nil {
			return nil, err
		}
	}
	if options.WriteTasks {
		if _, err = tx.Exec(`INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, syncKey, syncTasks); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return deletedIDs, nil
}
