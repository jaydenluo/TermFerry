package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/model"
)

// DatabaseSQLRecord stores only query text and metadata. Connection credentials
// and returned rows are deliberately excluded.
type DatabaseSQLRecord struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Database   string `json:"database"`
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	SQL        string `json:"sql"`
	CreatedMS  int64  `json:"createdMs"`
	DurationMS int64  `json:"durationMs"`
	Status     string `json:"status"`
	Explain    bool   `json:"explain"`
}

func (s *Service) beginDatabaseSQLHistory(input DatabaseQueryInput) func(DatabaseQueryResult, error) {
	started := time.Now()
	id := uuid.NewString()
	query := input.SQL
	from, to := databaseEditorByteOffset(query, input.From), databaseEditorByteOffset(query, input.To)
	selected := from >= 0 && to > from
	if selected {
		query = query[from:to]
	}
	query = SanitizeText(query)
	_, err := s.db.SQL().Exec(`INSERT INTO database_sql_library
		(id, profile_id, kind, database_name, schema_name, sql_text, created_ms, status, explain)
		VALUES (?, ?, 'history', ?, ?, ?, ?, 'interrupted', ?)`,
		id, input.ConnectionID, input.Database, input.Schema, query, started.UnixMilli(), input.Explain)
	if err != nil {
		s.emitLog(model.LevelWarn, "", "", "", "SQL 历史保存失败")
		return func(DatabaseQueryResult, error) {}
	}
	return func(result DatabaseQueryResult, err error) {
		status := "success"
		switch {
		case errors.Is(err, context.Canceled):
			status = "cancelled"
		case errors.Is(err, context.DeadlineExceeded):
			status = "timeout"
		case err != nil || result.TransactionError != "":
			status = "error"
		}
		for _, statement := range result.Results {
			if statement.Error != "" {
				status = "error"
			}
		}
		if !selected && len(result.Results) == 1 {
			query = SanitizeText(result.Results[0].SQL)
		}
		// Updating the original ID prevents a late result from resurrecting cleared history.
		if _, err := s.db.SQL().Exec(`UPDATE database_sql_library SET sql_text=?, status=?, duration_ms=?
			WHERE profile_id=? AND id=? AND kind='history'`, query, status, time.Since(started).Milliseconds(),
			input.ConnectionID, id); err != nil {
			s.emitLog(model.LevelWarn, "", "", "", "SQL 历史更新失败")
		}
	}
}

func (s *Service) ListDatabaseSQLRecords(profileID string) ([]DatabaseSQLRecord, error) {
	rows, err := s.db.SQL().Query(`SELECT id, kind, database_name, schema_name, name, sql_text, created_ms,
		duration_ms, status, explain FROM database_sql_library WHERE profile_id=? ORDER BY created_ms DESC, id DESC`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []DatabaseSQLRecord{}
	for rows.Next() {
		var record DatabaseSQLRecord
		if err := rows.Scan(&record.ID, &record.Kind, &record.Database, &record.Schema, &record.Name, &record.SQL,
			&record.CreatedMS, &record.DurationMS, &record.Status, &record.Explain); err != nil {
			return nil, err
		}
		record.SQL = SanitizeText(record.SQL)
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *Service) SaveDatabaseSQLFavorite(profileID string, record DatabaseSQLRecord) error {
	record.Name = strings.TrimSpace(record.Name)
	if record.Name == "" || len(record.Name) > 500 {
		return errors.New("请输入有效的收藏名称")
	}
	if record.ID != "" {
		result, err := s.db.SQL().Exec(`UPDATE database_sql_library SET name=? WHERE profile_id=? AND id=? AND kind='favorite'`,
			record.Name, profileID, record.ID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return errors.New("找不到 SQL 收藏")
		}
		return nil
	}
	if strings.TrimSpace(record.SQL) == "" || len(record.SQL) > databaseMaxSQLBytes {
		return errors.New("请输入有效的 SQL")
	}
	record.SQL = SanitizeText(record.SQL)
	_, err := s.db.SQL().Exec(`INSERT INTO database_sql_library
		(id, profile_id, kind, database_name, schema_name, name, sql_text, created_ms)
		VALUES (?, ?, 'favorite', ?, ?, ?, ?, ?)`, uuid.NewString(), profileID, record.Database, record.Schema,
		record.Name, record.SQL, time.Now().UnixMilli())
	return err
}

func (s *Service) DeleteDatabaseSQLRecord(profileID, id string) error {
	_, err := s.db.SQL().Exec("DELETE FROM database_sql_library WHERE profile_id=? AND id=?", profileID, id)
	return err
}

func (s *Service) ClearDatabaseSQLHistory(profileID string) error {
	_, err := s.db.SQL().Exec("DELETE FROM database_sql_library WHERE profile_id=? AND kind='history'", profileID)
	return err
}
