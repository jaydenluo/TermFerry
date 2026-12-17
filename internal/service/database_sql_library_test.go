package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseSQLLibraryRestart(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if svc != nil {
			_ = svc.Close()
		}
	}()
	ctx := context.Background()
	profiles := make([]DatabaseProfile, 2)
	for i, name := range []string{"alpha", "beta"} {
		path := filepath.Join(dir, name+".sqlite")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE items (name TEXT); INSERT INTO items VALUES (?)", name); err != nil {
			t.Fatal(err)
		}
		db.Close()
		profiles[i], err = svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
			Name: name, Engine: DatabaseSQLite, LocalPath: path,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profiles[i].ID, "not-history-password"); err != nil {
			t.Fatal(err)
		}
	}
	alpha, beta := profiles[0].ID, profiles[1].ID
	credentialProfile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{
		Profile: DatabaseProfile{Name: "credential test", Engine: DatabasePostgres, Transport: "direct",
			Host: "127.0.0.1", Username: "reader", Database: "postgres"},
		Password: "not-history-password", RememberPassword: true,
	})
	if err != nil || !credentialProfile.HasPassword {
		t.Fatalf("credential profile: %v", err)
	}
	if _, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{
		Editor: true, ConnectionID: credentialProfile.ID, Database: "postgres", SQL: "SELECT 42",
	}); err == nil {
		t.Fatal("expected disconnected query error")
	}
	run := func(profile, query string, from, to int) DatabaseQueryResult {
		t.Helper()
		result, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{
			Editor: true, ConnectionID: profile, Database: "main", Schema: "main", SQL: query, From: from, To: to, Limit: 100,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := run(alpha, "SELECT 0; SELECT name FROM items;", 12, 12); *result.Results[0].Result.Rows[0][0] != "alpha" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result := run(alpha, "SELECT missing FROM items", 0, 0); result.Results[0].Error == "" {
		t.Fatal("expected actual SQLite query error")
	}
	run(beta, "SELECT name FROM items", 0, 0)
	// Actual interruption while processing SQLite query.
	cancelCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	_, err = svc.RunDatabaseQuery(cancelCtx, directDatabaseWorkspaceID, DatabaseQueryInput{
		Editor: true, ConnectionID: alpha, Database: "main",
		SQL: "WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n",
	})
	if err == nil {
		t.Fatal("expected deadline error")
	}
	for _, query := range []string{"SELECT 1", "SELECT 2"} {
		if err := svc.SaveDatabaseSQLFavorite(alpha, DatabaseSQLRecord{Name: "same", SQL: query, Database: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := func(profile string) []DatabaseSQLRecord {
		t.Helper()
		records, err := svc.ListDatabaseSQLRecords(profile)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(records)
		if strings.Contains(string(encoded), "not-history-password") || strings.Contains(string(encoded), "password") {
			t.Fatal("history contains credential")
		}
		return records
	}
	if records := read(credentialProfile.ID); len(records) != 1 || records[0].Status != "error" || records[0].SQL != "SELECT 42" {
		t.Fatalf("unexpected credential profile history: %+v", records)
	}
	records := read(alpha)
	var favorites []DatabaseSQLRecord
	statuses := map[string]DatabaseSQLRecord{}
	for _, record := range records {
		if record.Kind == "favorite" {
			favorites = append(favorites, record)
		} else {
			statuses[record.Status] = record
		}
	}
	if len(records) != 5 || len(statuses) != 3 || statuses["success"].SQL != "SELECT name FROM items" ||
		statuses["success"].Database != "main" || statuses["success"].Schema != "main" ||
		statuses["timeout"].DurationMS <= 0 || statuses["error"].SQL != "SELECT missing FROM items" {
		t.Fatalf("unexpected restored records: %+v", records)
	}
	if len(favorites) != 2 || favorites[0].ID == favorites[1].ID || favorites[0].Name != favorites[1].Name {
		t.Fatalf("favorites not independent: %+v", favorites)
	}
	favorites[0].Name = "renamed"
	if err := svc.SaveDatabaseSQLFavorite(alpha, favorites[0]); err != nil {
		t.Fatal(err)
	}
	if err := svc.ClearDatabaseSQLHistory(alpha); err != nil {
		t.Fatal(err)
	}
	if records := read(alpha); len(records) != 2 || records[0].Name != "renamed" || records[1].Name != "same" {
		t.Fatalf("clear history altered favorites: %+v", records)
	}
	if records := read(beta); len(records) != 1 || records[0].Status != "success" {
		t.Fatalf("other connection altered: %+v", records)
	}
	// A late completion must not restore cleared history.
	if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, alpha, ""); err != nil {
		t.Fatal(err)
	}
	runningCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := svc.RunDatabaseQuery(runningCtx, directDatabaseWorkspaceID, DatabaseQueryInput{
			Editor: true, ConnectionID: alpha, Database: "main",
			SQL: "WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n",
		})
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for len(read(alpha)) != 3 {
		if time.Now().After(deadline) {
			t.Fatal("query history did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if err := svc.ClearDatabaseSQLHistory(alpha); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("query failed to cancel")
	}
	if len(read(alpha)) != 2 {
		t.Fatal("late query completion restored cleared history")
	}
	if err := svc.DeleteDatabaseSQLRecord(beta, favorites[0].ID); err != nil {
		t.Fatal(err)
	}
	if len(read(alpha)) != 2 {
		t.Fatal("cross-connection delete")
	}
	if err := svc.DeleteDatabaseSQLRecord(alpha, favorites[0].ID); err != nil {
		t.Fatal(err)
	}
	if records := read(alpha); len(records) != 1 || records[0].ID != favorites[1].ID {
		t.Fatalf("individual delete failed: %+v", records)
	}
}
