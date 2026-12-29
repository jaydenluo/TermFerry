package store

import (
	"context"
	"database/sql/driver"

	"termferry/internal/model"
	"termferry/internal/vault"
)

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
	CredentialPath   string
	ServerPasswords  map[string][]byte
	EnableProxyAuth  map[string]string
}

// DatabaseProfileRecord carries connection metadata and any locally retained encrypted password.
type DatabaseProfileRecord struct {
	ID, ServerID      string
	JSON              []byte
	EncryptedPassword []byte
	PasswordOnly      bool
}

func (d *DB) ImportConfigurationSections(groups []string, servers []model.Server, syncKey, syncTasks, comparisonPrefix string, options ConfigurationImportOptions) ([]string, error) {
	ctx := context.Background()
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// The local vault has its own SQLite file. Pin this connection until both writes finish.
	if len(options.ServerPasswords) > 0 {
		if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS imported_vault", options.CredentialPath); err != nil {
			return nil, err
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "DETACH DATABASE imported_vault"); err != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil)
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
	for id, secret := range options.ServerPasswords {
		if _, err := tx.Exec(`INSERT INTO imported_vault.credentials(namespace,account,secret) VALUES(?,?,?) ON CONFLICT(namespace,account) DO UPDATE SET secret=excluded.secret WHERE ? OR credentials.secret IS NULL`, vault.Server, id, secret, options.ReplaceServers); err != nil {
			return nil, err
		}
	}
	for id, endpoint := range options.EnableProxyAuth {
		if _, err := tx.Exec(`UPDATE servers SET connection=json_set(connection,'$.proxyAuth',json('true'))
			WHERE id=? AND json_extract(connection,'$.proxyUrl')=?`, id, endpoint); err != nil {
			return nil, err
		}
	}
	for _, profile := range options.DatabaseProfiles {
		if profile.PasswordOnly {
			if _, err := tx.Exec("UPDATE database_profiles SET password=? WHERE id=? AND password=''", profile.EncryptedPassword, profile.ID); err != nil {
				return nil, err
			}
			continue
		}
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
