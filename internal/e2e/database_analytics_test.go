package e2e

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"termferry/internal/service"
)

func TestDatabaseAnalyticsRemoteCatalog(t *testing.T) {
	fixtures := []struct {
		engine, variable, username, password, database, schema, ddl, insert, sample string
	}{
		{service.DatabaseClickHouse, "CLICKHOUSE", "termferry", "termferry-fixture-only", "termferry", "termferry",
			"CREATE TABLE termferry.example(id Int64, text String) ENGINE=MergeTree ORDER BY id",
			"INSERT INTO termferry.example VALUES(1,'clickhouse')", "clickhouse"},
		{service.DatabaseStarRocks, "STARROCKS", "root", "", "termferry", "termferry",
			"CREATE TABLE termferry.example(id BIGINT NOT NULL, sample_text VARCHAR(60)) DUPLICATE KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')",
			"INSERT INTO termferry.example VALUES(1,'starrocks')", "starrocks"},
		{service.DatabaseOracle, "ORACLE", "termferry", "TermFerry_Oracle_Test_2026", "FREEPDB1", "TERMFERRY",
			"CREATE TABLE example(id NUMBER PRIMARY KEY, text VARCHAR2(60))",
			"INSERT INTO example VALUES(1,'oracle')", "oracle"},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.engine, func(t *testing.T) {
			id := os.Getenv("TERMFERRY_DATABASE_E2E_" + fixture.variable + "_DOCKER_ID")
			if id == "" {
				t.Skip("enable the corresponding analytics fixture")
			}
			ctx := context.Background()
			dataDir := t.TempDir()
			svc, err := service.New(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close() })
			ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
			input := service.DatabaseConnectionInput{
				Profile: service.DatabaseProfile{Name: fixture.engine, Engine: fixture.engine, Transport: "docker",
					ContainerID: id, Username: fixture.username, Database: fixture.database},
				Password: fixture.password,
			}
			if fixture.engine == service.DatabaseClickHouse {
				installClickHouseFixtureComponent(t, dataDir, svc)
				for _, cmd := range []string{fixture.ddl, fixture.insert} {
					// ClickHouse adapter is read-only. Create fixture data through the test runner.
					command := fmt.Sprintf("docker exec %s clickhouse-client --user termferry --password termferry-fixture-only --query %q", id, cmd)
					if output, err := svc.RunRemoteCommand(ws.WorkspaceID, command); err != nil {
						t.Fatalf("ClickHouse fixture setup: %v: %s", err, output)
					}
				}
			}
			if fixture.engine == service.DatabaseStarRocks {
				input.Profile.Database = ""
			}
			if fixture.engine == service.DatabaseOracle {
				// The official image does not create an application user from
				// the community image's APP_USER environment variables.
				setup := `whenever sqlerror exit 1
BEGIN
  EXECUTE IMMEDIATE 'CREATE USER termferry IDENTIFIED BY TermFerry_Oracle_Test_2026';
EXCEPTION WHEN OTHERS THEN
  IF SQLCODE != -1920 THEN RAISE; END IF;
END;
/
GRANT CREATE SESSION, CREATE TABLE, UNLIMITED TABLESPACE TO termferry;
exit
`
				command := fmt.Sprintf("docker exec -i %s sqlplus -L -s system/TermFerry_Fixture_2026@//127.0.0.1:1521/FREEPDB1 <<'SQL'\n%sSQL", id, setup)
				if output, err := svc.RunRemoteCommand(ws.WorkspaceID, command); err != nil {
					t.Fatalf("Oracle fixture account: %v: %s", err, output)
				}
			}
			info, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, input)
			if err != nil || strings.TrimSpace(info.Version) == "" {
				t.Fatalf("fixture handshake: %+v %v", info, err)
			}
			t.Logf("engine version %s", info.Version)
			profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, fixture.password); err != nil {
				t.Fatal(err)
			}
			if fixture.engine != service.DatabaseClickHouse {
				pool, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				if fixture.engine == service.DatabaseStarRocks {
					if _, err := pool.ExecContext(ctx, "CREATE DATABASE termferry"); err != nil {
						t.Fatal(err)
					}
				}
				for _, statement := range []string{fixture.ddl, fixture.insert} {
					if _, err := pool.ExecContext(ctx, statement); err != nil {
						t.Fatal(err)
					}
				}
			}
			catalog, err := svc.ListDatabaseCatalog(ctx, ws.WorkspaceID, service.DatabaseCatalogInput{
				ConnectionID: profile.ID, Database: fixture.database, Schema: fixture.schema,
			})
			if err != nil || len(catalog.Tables) != 1 {
				t.Fatalf("catalog: %+v %v", catalog, err)
			}
			layout, err := svc.GetDatabaseTableStructure(ctx, ws.WorkspaceID, service.DatabaseTableInput{
				ConnectionID: profile.ID, Database: fixture.database, Schema: fixture.schema, Table: catalog.Tables[0].Name,
			})
			if err != nil || len(layout.Columns) != 2 {
				t.Fatalf("layout: %+v %v", layout, err)
			}
			page, err := svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, service.DatabasePreviewInput{
				ConnectionID: profile.ID, Database: fixture.database, Schema: fixture.schema, Table: catalog.Tables[0].Name,
			})
			if err != nil || len(page.Rows) != 1 || page.Rows[0][1] == nil || *page.Rows[0][1] != fixture.sample {
				t.Fatalf("sample: %+v %v", page, err)
			}
			if fixture.engine == service.DatabaseStarRocks {
				input := service.DatabasePreviewInput{ConnectionID: profile.ID, Database: fixture.database,
					Schema: fixture.schema, Table: catalog.Tables[0].Name, FilterColumn: "sample_text", FilterValue: "starrocks", Limit: 1}
				page, err = svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, input)
				if err != nil || len(page.Rows) != 1 {
					t.Fatalf("filtered page: %+v %v", page, err)
				}
				input.Offset = 1
				page, err = svc.PreviewDatabaseTable(ctx, ws.WorkspaceID, input)
				if err != nil || len(page.Rows) != 0 {
					t.Fatalf("page after offset: %+v %v", page, err)
				}
			}
		})
	}
}

// installClickHouseFixtureComponent exercises the same executable used by releases.
func installClickHouseFixtureComponent(t *testing.T, dataDir string, svc *service.Service) {
	t.Helper()
	const version = "0.0.0"
	name := "termferry-clickhouse-v" + version + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dataDir, "components", name)
	cmd := exec.Command("go", "build", "-tags", "component_clickhouse", "-o", path, "./cmd/database-component")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ClickHouse component: %v %s", err, out)
	}
	binary, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".sha256", []byte(fmt.Sprintf("%x", sha256.Sum256(binary))), 0600); err != nil {
		t.Fatal(err)
	}
	svc.SetDatabaseComponentVersion(version)
}
