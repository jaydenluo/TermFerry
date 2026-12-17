//go:build cgo && ((darwin && (amd64 || arm64)) || (linux && (amd64 || arm64)) || (windows && amd64))

package service

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestDatabaseDuckDBReadOnlyFile(t *testing.T) {
	ctx := context.Background()
	filename := filepath.Join(t.TempDir(), "analysis.duckdb")
	writer, err := sql.Open("duckdb", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, "CREATE TABLE sample(id BIGINT, name VARCHAR); INSERT INTO sample VALUES(9999999, 'duckdb')"); err != nil {
		writer.Close()
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	server, err := svc.AddServer(ServerInput{Alias: "local-duckdb", Host: "local.fixture", User: "test"})
	if err != nil {
		t.Fatal(err)
	}
	svc.workspaces["fixture"] = &workspace{serverID: server.ID}
	input := DatabaseConnectionInput{Profile: DatabaseProfile{Name: "local analysis", Engine: DatabaseDuckDB, LocalPath: filename}}
	info, err := svc.TestDatabaseConnection(ctx, "fixture", input)
	if err != nil || info.Version == "" {
		t.Fatalf("DuckDB file open: %+v %v", info, err)
	}
	t.Logf("DuckDB version %s", info.Version)
	profile, err := svc.SaveDatabaseProfile("fixture", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, "fixture", profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	catalog, err := svc.ListDatabaseCatalog(ctx, "fixture", DatabaseCatalogInput{ConnectionID: profile.ID})
	if err != nil || len(catalog.Tables) != 1 {
		t.Fatalf("DuckDB catalog: %+v %v", catalog, err)
	}
	layout, err := svc.GetDatabaseTableStructure(ctx, "fixture", DatabaseTableInput{ConnectionID: profile.ID, Table: "sample"})
	if err != nil || len(layout.Columns) != 2 {
		t.Fatalf("DuckDB metadata: %+v %v", layout, err)
	}
	page, err := svc.PreviewDatabaseTable(ctx, "fixture", DatabasePreviewInput{ConnectionID: profile.ID, Table: "sample"})
	if err != nil || len(page.Rows) != 1 || *page.Rows[0][1] != "duckdb" {
		t.Fatalf("DuckDB sample: %+v %v", page, err)
	}
	db, _, _, err := svc.DatabaseSession("fixture", profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM sample"); err == nil {
		t.Fatal("DuckDB file accepted a write")
	}
}
