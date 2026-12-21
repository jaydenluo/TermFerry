package store

import (
	"database/sql"
	"encoding/json"
)

const opsMemorySchema = `
CREATE TABLE IF NOT EXISTS ops_memories (
    id TEXT PRIMARY KEY,
    project TEXT NOT NULL,
    server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK(kind IN ('environment', 'relationship', 'incident', 'procedure', 'note')),
    title TEXT NOT NULL,
    content TEXT NOT NULL,
    source TEXT NOT NULL,
    observed_on TEXT NOT NULL,
    review_on TEXT NOT NULL,
    revision INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS ops_memory_scope ON ops_memories(server_id, project, observed_on DESC, id);
CREATE TABLE IF NOT EXISTS ops_release_backup_rules (
    server_id TEXT PRIMARY KEY NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    project TEXT NOT NULL,
    confirmed_at TEXT NOT NULL
);
`

type OpsMemoryScope struct {
	Project  string `json:"project"`
	ServerID string `json:"serverId"`
}

type OpsMemory struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	Source      string `json:"source"`
	ObservedOn  string `json:"observedOn"`
	ReviewOn    string `json:"reviewOn"`
	Revision    int    `json:"revision"`
	NeedsReview bool   `json:"needsReview"`
}

func (d *DB) SearchOpsMemories(scope OpsMemoryScope, query string, ids []string) ([]OpsMemory, error) {
	selected, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := d.sql.Query(`
SELECT id, kind, title, content, source, observed_on, review_on, revision
FROM ops_memories
WHERE project = ? AND server_id = ?
  AND (? = 'null' OR id IN (SELECT value FROM json_each(?)))
  AND (? = '' OR instr(lower(title || char(10) || content || char(10) || source), lower(?)) > 0)
ORDER BY observed_on DESC, id LIMIT 100`, scope.Project, scope.ServerID, string(selected), string(selected), query, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []OpsMemory{}
	for rows.Next() {
		var entry OpsMemory
		if err := rows.Scan(&entry.ID, &entry.Kind, &entry.Title, &entry.Content, &entry.Source,
			&entry.ObservedOn, &entry.ReviewOn, &entry.Revision); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

func (d *DB) SaveOpsMemory(scope OpsMemoryScope, entry OpsMemory) error {
	if entry.Revision == 1 {
		_, err := d.sql.Exec(`
INSERT INTO ops_memories(id, project, server_id, kind, title, content, source, observed_on, review_on, revision)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, entry.ID, scope.Project, scope.ServerID, entry.Kind,
			entry.Title, entry.Content, entry.Source, entry.ObservedOn, entry.ReviewOn, entry.Revision)
		return err
	}
	return opsMemoryMutation(d.sql.Exec(`
UPDATE ops_memories SET kind = ?, title = ?, content = ?, source = ?, observed_on = ?, review_on = ?, revision = ?
WHERE project = ? AND server_id = ? AND id = ? AND revision = ?`,
		entry.Kind, entry.Title, entry.Content, entry.Source, entry.ObservedOn, entry.ReviewOn, entry.Revision,
		scope.Project, scope.ServerID, entry.ID, entry.Revision-1))
}

func (d *DB) DeleteOpsMemory(scope OpsMemoryScope, id string, revision int) error {
	return opsMemoryMutation(d.sql.Exec(`
DELETE FROM ops_memories WHERE project = ? AND server_id = ? AND id = ? AND revision = ?`,
		scope.Project, scope.ServerID, id, revision))
}

func opsMemoryMutation(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil {
		return err
	} else if rows != 1 {
		return sql.ErrNoRows
	}
	return nil
}

type OpsReleaseBackupRule struct {
	Project     string `json:"project"`
	ServerID    string `json:"serverId"`
	ConfirmedAt string `json:"confirmedAt"`
}

func (d *DB) OpsReleaseBackupRule(serverID string) (*OpsReleaseBackupRule, error) {
	var rule OpsReleaseBackupRule
	err := d.sql.QueryRow(`
SELECT project, server_id, confirmed_at FROM ops_release_backup_rules WHERE server_id = ?`, serverID).
		Scan(&rule.Project, &rule.ServerID, &rule.ConfirmedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &rule, err
}

func (d *DB) ConfirmOpsReleaseBackupRule(rule OpsReleaseBackupRule) error {
	_, err := d.sql.Exec(`
INSERT INTO ops_release_backup_rules(project, server_id, confirmed_at) VALUES (?, ?, ?)`,
		rule.Project, rule.ServerID, rule.ConfirmedAt)
	return err
}

func (d *DB) RevokeOpsReleaseBackupRule(rule OpsReleaseBackupRule) error {
	return opsMemoryMutation(d.sql.Exec(`
DELETE FROM ops_release_backup_rules WHERE server_id = ? AND confirmed_at = ?`, rule.ServerID, rule.ConfirmedAt))
}
