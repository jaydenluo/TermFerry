//go:build sql_editor_postgres

package database

import (
	"net"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"termferry/internal/service"
)

func TestDatabaseEditorPostgresCatalog(t *testing.T) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	run := func(name string, args ...string) string {
		t.Helper()
		output, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	data := filepath.Join(dir, "pg")
	run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "pg.log"), "-o",
		"-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
	defer run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop")
	psql := func(user, database, query string) string {
		t.Helper()
		return run("psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", user, "-d", database, "-c", query)
	}
	psql("fixture", "postgres", "CREATE ROLE reader LOGIN")
	psql("fixture", "postgres", "CREATE DATABASE other")
	psql("fixture", "postgres", "CREATE DATABASE restricted")
	psql("fixture", "postgres", `CREATE SCHEMA sales;
		CREATE TABLE public.items(public_field text);
		CREATE TABLE sales.items(sales_field text);
		CREATE TABLE sales.hidden(secret_field text);
		GRANT USAGE ON SCHEMA sales TO reader;
		GRANT SELECT ON public.items, sales.items TO reader`)
	psql("fixture", "other", "CREATE TABLE other_items(other_field text); GRANT SELECT ON other_items TO reader")
	psql("fixture", "restricted", "REVOKE SELECT ON pg_catalog.pg_namespace FROM PUBLIC")

	app, _ := newTabFixture(t)
	profile, err := app.svc.CreateDatabaseProfile("", service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{Name: "Editor PostgreSQL", Engine: service.DatabasePostgres,
			Transport: "direct", Host: "127.0.0.1", Port: port, Username: "reader", Database: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.OpenDatabaseConnection(tabFixtureWorkspace, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	catalog := func(database, schema string, all bool) service.DatabaseCatalog {
		t.Helper()
		result, err := app.ListDatabaseCatalog(tabFixtureWorkspace, service.DatabaseCatalogInput{
			ConnectionID: profile.ID, Database: database, Schema: schema, AllSchemas: all,
		}, "catalog-"+database+"-"+schema)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	full := catalog("postgres", "sales", true)
	if full.Schema != "sales" || len(full.Tables) != 2 || full.Tables[0].Schema != "public" ||
		full.Tables[1].Schema != "sales" || full.Tables[0].Name != "items" || full.Tables[1].Name != "items" {
		t.Fatalf("schema-qualified duplicate relations or grants are wrong: %+v", full)
	}
	if selected := catalog("postgres", "sales", false); len(selected.Tables) != 1 || selected.Tables[0].Schema != "sales" {
		t.Fatalf("unexpected schema-scoped result: %+v", selected)
	}
	for _, schema := range []string{"public", "sales"} {
		structure, err := app.GetDatabaseTableStructure(tabFixtureWorkspace, service.DatabaseTableInput{
			ConnectionID: profile.ID, Database: "postgres", Schema: schema, Table: "items",
		}, "columns-"+schema)
		if err != nil || len(structure.Columns) != 1 || structure.Columns[0].Name != schema+"_field" {
			t.Fatalf("unexpected columns for %s: %+v, %v", schema, structure.Columns, err)
		}
	}
	if other := catalog("other", "", true); other.Database != "other" || len(other.Tables) != 1 || other.Tables[0].Name != "other_items" {
		t.Fatalf("unexpected other-database catalog: %+v", other)
	}
	if _, err := app.ListDatabaseCatalog(tabFixtureWorkspace, service.DatabaseCatalogInput{
		ConnectionID: profile.ID, Database: "restricted", AllSchemas: true,
	}, "restricted"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected permission error, got %v", err)
	}
	query := func(database, statement string) [][]*string {
		t.Helper()
		result, err := app.RunDatabaseQuery(tabFixtureWorkspace, service.DatabaseQueryInput{
			ConnectionID: profile.ID, Database: database, SQL: statement, Limit: 5,
		}, "query-"+database)
		if err != nil {
			t.Fatal(err)
		}
		return result.Rows
	}
	if rows := query("restricted", "SELECT 42"); len(rows) != 1 || len(rows[0]) != 1 || rows[0][0] == nil || *rows[0][0] != "42" {
		t.Fatalf("unexpected restricted query result: %#v", rows)
	}
	original := `SELECT /* keep */ 'first
second' AS "quoted alias", $tag$another
FROM line$tag$ AS literal FROM (VALUES (1)) q(id) WHERE id=1 -- keep here`
	formatted := strings.ReplaceAll(strings.ReplaceAll(original, " FROM (VALUES", "\nFROM (VALUES"), " WHERE id=", "\nWHERE id=")
	if !reflect.DeepEqual(query("postgres", original), query("postgres", formatted)) {
		t.Fatal("formatting changed the PostgreSQL result")
	}
}
