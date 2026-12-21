package store

import (
	"database/sql"
	"errors"
)

var ErrAgentTaskChanged = errors.New("Agent task checkpoint changed")

type AgentTaskRecord struct {
	ID      string
	Version int
	Data    []byte
}

func (d *DB) AgentTask(id string) (AgentTaskRecord, error) {
	record := AgentTaskRecord{ID: id}
	err := d.sql.QueryRow("SELECT version, snapshot FROM agent_tasks WHERE id = ?", id).Scan(&record.Version, &record.Data)
	return record, err
}

func (d *DB) AgentTasks() ([]AgentTaskRecord, error) {
	rows, err := d.sql.Query("SELECT id, version, snapshot FROM agent_tasks ORDER BY updated_at DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []AgentTaskRecord{}
	for rows.Next() {
		var record AgentTaskRecord
		if err := rows.Scan(&record.ID, &record.Version, &record.Data); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (d *DB) SaveAgentTask(record AgentTaskRecord) error {
	var result sql.Result
	var err error
	if record.Version == 0 {
		result, err = d.sql.Exec("INSERT OR IGNORE INTO agent_tasks (id, version, snapshot) VALUES (?, 1, ?)", record.ID, record.Data)
	} else {
		result, err = d.sql.Exec("UPDATE agent_tasks SET snapshot = ?, version = version + 1, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND version = ?", record.Data, record.ID, record.Version)
	}
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrAgentTaskChanged
	}
	return err
}
