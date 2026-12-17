package e2e

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"termferry/internal/service"
)

func TestDatabaseSQLiteOnlineBackupIncludesWAL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "live.db")
	fileDB, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fileDB.Close() })
	for _, statement := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE)",
		"INSERT INTO items VALUES (1, 'from WAL')",
	} {
		if _, err := fileDB.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(source + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("fixture needs uncheckpointed WAL: %v", err)
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	input := service.DatabaseConnectionInput{Profile: service.DatabaseProfile{Name: "SQLite WAL", Engine: service.DatabaseSQLite, LocalPath: source}}
	if _, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, input); err != nil {
		t.Fatal(err)
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	catalog, err := svc.ListDatabaseCatalog(ctx, ws.WorkspaceID, service.DatabaseCatalogInput{ConnectionID: profile.ID})
	if err != nil || len(catalog.Tables) != 1 || catalog.Tables[0].Name != "items" {
		t.Fatalf("SQLite catalog: %+v %v", catalog, err)
	}
	layout, err := svc.GetDatabaseTableStructure(ctx, ws.WorkspaceID, service.DatabaseTableInput{ConnectionID: profile.ID, Table: "items"})
	if err != nil || len(layout.Columns) != 2 || len(layout.Indexes) < 2 {
		t.Fatalf("SQLite layout: %+v %v", layout, err)
	}
	page, err := svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, service.DatabasePreviewInput{ConnectionID: profile.ID, Table: "items"})
	if err != nil || len(page.Rows) != 1 || *page.Rows[0][1] != "from WAL" {
		t.Fatalf("SQLite preview: %+v %v", page, err)
	}
	query, err := svc.RunDatabaseQuery(ctx, ws.WorkspaceID, service.DatabaseQueryInput{
		ConnectionID: profile.ID, SQL: "SELECT name FROM items",
	})
	if err != nil || len(query.Rows) != 1 || *query.Rows[0][0] != "from WAL" {
		t.Fatalf("SQLite read-only SQL: %+v %v", query, err)
	}
	space, err := svc.ReadDatabaseSpace(ctx, ws.WorkspaceID, profile.ID, service.DatabaseSpaceInput{})
	if err != nil || len(space.Objects) != 2 || space.Objects[1].Kind != "wal" || *space.Objects[1].TotalBytes <= 0 {
		t.Fatalf("SQLite space: %+v %v", space, err)
	}
	path := filepath.Join(dir, "online.tfbackup")
	result, err := svc.CreateDatabaseBackup(ctx, ws.WorkspaceID, profile.ID, service.DatabaseBackupInput{Path: path}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyDatabaseBackup(ctx, path); err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", filepath.Join(path, result.Manifest.Files[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var value string
	if err := restored.QueryRowContext(ctx, "SELECT name FROM items WHERE id=1").Scan(&value); err != nil || value != "from WAL" {
		t.Fatalf("SQLite online backup lost WAL value %q: %v", value, err)
	}
}

func TestDatabaseMariaDBCatalog(t *testing.T) {
	container := os.Getenv("TERMFERRY_DATABASE_E2E_MARIADB_DOCKER_ID")
	if container == "" {
		t.Skip("enable the MariaDB fixture")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx := context.Background()
	input := service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{Name: "MariaDB", Engine: service.DatabaseMariaDB, Transport: "docker", ContainerID: container,
			Username: "termferry", Database: "termferry"},
		Password: "termferry-fixture-only",
	}
	info, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, input)
	if err != nil || !strings.Contains(info.Version, "MariaDB") {
		t.Fatalf("MariaDB handshake: %+v %v", info, err)
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, input.Password); err != nil {
		t.Fatal(err)
	}
	pool, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE mariadb_examples(id INT PRIMARY KEY, quantity INT NOT NULL CHECK (quantity > 0), INDEX by_quantity(quantity))",
		"ALTER TABLE mariadb_examples ALTER INDEX by_quantity IGNORED",
		"INSERT INTO mariadb_examples VALUES (4,8)",
	} {
		if _, err := pool.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	layout, err := svc.GetDatabaseTableStructure(ctx, ws.WorkspaceID, service.DatabaseTableInput{ConnectionID: profile.ID, Table: "mariadb_examples"})
	if err != nil || len(layout.Columns) != 2 || len(layout.Constraints) != 2 || len(layout.Indexes) != 2 {
		t.Fatalf("MariaDB layout: %+v %v", layout, err)
	}
	page, err := svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, service.DatabasePreviewInput{ConnectionID: profile.ID, Table: "mariadb_examples"})
	if err != nil || len(page.Rows) != 1 || *page.Rows[0][1] != "8" {
		t.Fatalf("MariaDB preview: %+v %v", page, err)
	}
}

func TestDatabaseSQLServerCatalog(t *testing.T) {
	container := os.Getenv("TERMFERRY_DATABASE_E2E_SQLSERVER_DOCKER_ID")
	if container == "" {
		t.Skip("enable the SQL Server fixture")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx := context.Background()
	input := service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{Name: "SQL Server", Engine: service.DatabaseSQLServer, Transport: "docker", ContainerID: container,
			Username: "sa", Database: "tempdb", TLSMode: "require"},
		Password: "TermFerry_Fixture_2026!",
	}
	info, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, input)
	if err != nil || info.Database != "tempdb" || !strings.HasPrefix(info.Version, "16.") {
		t.Fatalf("SQL Server handshake: %+v %v", info, err)
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, input.Password); err != nil {
		t.Fatal(err)
	}
	pool, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE dbo.examples (id INT PRIMARY KEY, name NVARCHAR(30) NOT NULL, amount DECIMAL(18,2))",
		"CREATE INDEX amount_index ON dbo.examples(amount)",
		"INSERT INTO dbo.examples VALUES (3,N'主要连接',9.50)",
	} {
		if _, err := pool.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := svc.ListDatabaseCatalog(ctx, ws.WorkspaceID, service.DatabaseCatalogInput{ConnectionID: profile.ID})
	if err != nil || len(catalog.Tables) != 1 || catalog.Tables[0].Name != "examples" {
		t.Fatalf("SQL Server catalog: %+v %v", catalog, err)
	}
	layout, err := svc.GetDatabaseTableStructure(ctx, ws.WorkspaceID, service.DatabaseTableInput{ConnectionID: profile.ID, Table: "examples"})
	if err != nil || len(layout.Columns) != 3 || layout.Columns[1].Type != "nvarchar(30)" || len(layout.Indexes) != 2 {
		t.Fatalf("SQL Server layout: %+v %v", layout, err)
	}
	page, err := svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, service.DatabasePreviewInput{ConnectionID: profile.ID, Table: "examples", FilterColumn: "name", FilterValue: "主要连接"})
	if err != nil || len(page.Rows) != 1 || *page.Rows[0][1] != "主要连接" {
		t.Fatalf("SQL Server preview: %+v %v", page, err)
	}
}
