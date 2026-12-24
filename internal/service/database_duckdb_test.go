//go:build duckdb_component_test && cgo && ((darwin && (amd64 || arm64)) || (linux && (amd64 || arm64)) || (windows && amd64))

package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	_ "github.com/duckdb/duckdb-go/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	dataDir := t.TempDir()
	component := filepath.Join(dataDir, "components", "termferry-duckdb-v0.0.0-"+runtime.GOOS+"-"+runtime.GOARCH)
	if runtime.GOOS == "windows" {
		component += ".exe"
	}
	cmd := exec.Command("go", "build", "-tags", "component_duckdb", "-o", component, "./cmd/database-component")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build DuckDB component: %v %s", err, out)
	}
	raw, err := os.ReadFile(component)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(component+".sha256", []byte(fmt.Sprintf("%x", sha256.Sum256(raw))), 0600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	svc.SetDatabaseComponentVersion("0.0.0")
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
