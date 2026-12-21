package store

// LocalProjects is loaded before the first workspace or model session opens.
// An unreadable policy must never be treated as an empty policy.
func (d *DB) LocalProjects() (map[string]map[string]bool, error) {
	rows, err := d.sql.Query("SELECT server_id, project FROM ai_local_projects")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := make(map[string]map[string]bool)
	for rows.Next() {
		var server, project string
		if err := rows.Scan(&server, &project); err != nil {
			return nil, err
		}
		if projects[server] == nil {
			projects[server] = make(map[string]bool)
		}
		projects[server][project] = true
	}
	return projects, rows.Err()
}

func (d *DB) SetProjectLocalOnly(scope OpsMemoryScope, enabled bool) error {
	query := "DELETE FROM ai_local_projects WHERE server_id=? AND project=?"
	if enabled {
		query = "INSERT INTO ai_local_projects(server_id,project) VALUES(?,?) ON CONFLICT DO NOTHING"
	}
	_, err := d.sql.Exec(query, scope.ServerID, scope.Project)
	return err
}
