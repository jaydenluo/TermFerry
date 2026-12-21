package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestAgentTaskMigrationAndRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec("CREATE TABLE settings (k TEXT PRIMARY KEY, v TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec("INSERT INTO settings VALUES ('fixture', 'preserve')"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if value := NewSettingRepo(db).Get("fixture", ""); value != "preserve" {
		t.Fatalf("legacy setting %q", value)
	}
	record := AgentTaskRecord{ID: "a", Data: []byte("initial")}
	if err := db.SaveAgentTask(record); err != nil {
		t.Fatal(err)
	}
	first, err := db.AgentTask(record.ID)
	if err != nil || first.Version != 1 {
		t.Fatalf("checkpoint %+v: %v", first, err)
	}
	first.Data = []byte("next")
	if err := db.SaveAgentTask(first); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentTask(first); !errors.Is(err, ErrAgentTaskChanged) {
		t.Fatalf("stale checkpoint accepted: %v", err)
	}
	result, err := db.AgentTasks()
	if err != nil || len(result) != 1 || string(result[0].Data) != "next" || result[0].Version != 2 {
		t.Fatalf("history %+v: %v", result, err)
	}
}
