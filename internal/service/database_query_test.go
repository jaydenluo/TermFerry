package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDatabasePreviewParameters(t *testing.T) {
	structure := DatabaseTableStructure{
		Columns: []DatabaseColumn{{Name: `id"`}, {Name: "name"}},
		Indexes: []DatabaseIndex{{Primary: true, orderable: true, Columns: []string{`id"`}}},
	}
	query, args, unstable, err := databasePreviewSQL("postgres", `s"`, structure, DatabasePreviewInput{
		Table: `t"`, Offset: 4, Limit: 1, SortColumn: "name", Descending: true, FilterColumn: "name", FilterValue: "O'Brien",
	})
	want := `SELECT "id""", "name" FROM "s"""."t""" WHERE CAST("name" AS TEXT) = $1 ORDER BY "name" DESC, "id""" ASC LIMIT $2 OFFSET $3`
	if err != nil || query != want || !slices.Equal(args, []any{"O'Brien", 2, 4}) || unstable {
		t.Fatalf("unexpected page query %q, %v, %v, %v", query, args, unstable, err)
	}
	structure.Indexes[0].Unique = true
	structure.Indexes[0].Primary = false
	structure.Columns[0].Nullable = true
	_, _, unstable, err = databasePreviewSQL("mysql", "db", structure, DatabasePreviewInput{Table: "tbl"})
	if err != nil || !unstable {
		t.Fatalf("nullable unique key must not be treated as a stable ordering: %v, %v", unstable, err)
	}
}

func TestDatabasePreviewMultipleCriteria(t *testing.T) {
	structure := DatabaseTableStructure{
		Columns: []DatabaseColumn{{Name: "id"}, {Name: "name"}, {Name: "note"}},
		Indexes: []DatabaseIndex{{Primary: true, orderable: true, Columns: []string{"id"}}},
	}
	input := DatabasePreviewInput{
		Table: "t", Offset: 5, Limit: 2, FilterColumn: "legacy", SortColumn: "legacy",
		Filters: []DatabasePreviewFilter{{Column: "name", Value: "quoted'"}, {Column: "note", Null: true}, {Column: "id", Value: "3"}},
		Sorts:   []DatabasePreviewSort{{Column: "note", Descending: true}, {Column: "name"}},
	}
	got, args, unstable, err := databasePreviewSQL(DatabasePostgres, "public", structure, input)
	want := `SELECT "id", "name", "note" FROM "public"."t" WHERE CAST("name" AS TEXT) = $1 AND "note" IS NULL AND CAST("id" AS TEXT) = $2 ORDER BY "note" DESC, "name" ASC, "id" ASC LIMIT $3 OFFSET $4`
	if err != nil || got != want || !slices.Equal(args, []any{"quoted'", "3", 3, 5}) || unstable {
		t.Fatalf("multiple criteria: %q / %v / %v / %v", got, args, unstable, err)
	}
	input.Sorts[1].Column = "note"
	if _, _, _, err := databasePreviewSQL(DatabasePostgres, "public", structure, input); err == nil {
		t.Fatal("duplicate sort column was accepted")
	}
}

func TestDatabaseReadSQLValidation(t *testing.T) {
	for _, test := range []struct {
		statement, engine, mode string
		wantError               bool
	}{
		{"/* unclosed", "postgres", "", true},
		{"/* comment /* nested */ */ SELECT 1", "postgres", "", false},
		{"DROP TABLE sample", "postgres", "", true},
		{"# a comment\nSELECT 'INTO', `OUTFILE`", "mysql", "", false},
		{"SELECT 'text' INTO @test_variable", "mysql", "", true},
		{"SELECT 'quote\\' remains in the string INTO'", "mysql", "", false},
		{"SELECT 'backslash\\', 'INTO'", "mysql", "NO_BACKSLASH_ESCAPES", false},
		{"SELECT \"backslash\\\", 'INTO'", "mysql", "ANSI_QUOTES", false},
		{"SELECT 1 /*!80000 + 2 */", "mysql", "", true},
	} {
		if err := validateDatabaseReadSQL(test.statement, test.engine, test.mode); (err != nil) != test.wantError {
			t.Errorf("%q: %v", test.statement, err)
		}
	}
}

func TestDatabaseQueryCatalogIntegration(t *testing.T) {
	for _, test := range []struct {
		engine, driver, env string
	}{
		{"postgres", "pgx", "TERMFERRY_DATABASE_TEST_POSTGRES"},
		{"mysql", "mysql", "TERMFERRY_DATABASE_TEST_MYSQL"},
	} {
		t.Run(test.engine, func(t *testing.T) {
			dsn := os.Getenv(test.env)
			if dsn == "" {
				t.Skipf("set %s to a disposable test database", test.env)
			}
			testDatabaseQueryCatalog(t, test.engine, test.driver, dsn)
		})
	}
}

func testDatabaseQueryCatalog(t *testing.T, engine, driver, dsn string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	id := fmt.Sprintf("tf_%d", time.Now().UnixNano())
	var database, schema string
	databaseExpression := "current_database()"
	if engine == "mysql" {
		databaseExpression = "DATABASE()"
	}
	if err := pool.QueryRowContext(ctx, "SELECT "+databaseExpression).Scan(&database); err != nil {
		t.Fatal(err)
	}
	schema = database
	qualified := func(name string) string { return quote(schema) + "." + quote(name) }
	parent, table, view := id+"_parent", id+"_data", id+"_view"
	if engine == "postgres" {
		schema = id
		execDatabaseFixture(t, ctx, pool, "CREATE SCHEMA "+quote(schema))
		defer pool.Exec("DROP SCHEMA " + quote(schema) + " CASCADE")
		execDatabaseFixture(t, ctx, pool, "CREATE FUNCTION "+qualified("lookup")+"(integer) RETURNS integer LANGUAGE SQL AS 'SELECT $1'")
		execDatabaseFixture(t, ctx, pool, "CREATE PROCEDURE "+qualified("refresh_data")+"() LANGUAGE SQL AS 'SELECT 1'")
	}
	execDatabaseFixture(t, ctx, pool, "CREATE TABLE "+qualified(parent)+" (id INTEGER PRIMARY KEY)")
	if engine == "mysql" {
		defer pool.Exec("DROP TABLE " + qualified(parent))
	}
	execDatabaseFixture(t, ctx, pool, "CREATE TABLE "+qualified(table)+" (id INTEGER, source INTEGER, name VARCHAR(100) DEFAULT 'x', "+
		"PRIMARY KEY (source, id), CONSTRAINT "+quote(id+"_ref")+" FOREIGN KEY (source) REFERENCES "+qualified(parent)+" (id))")
	if engine == "mysql" {
		defer pool.Exec("DROP TABLE " + qualified(table))
	}
	execDatabaseFixture(t, ctx, pool, "CREATE INDEX "+quote(id+"_name")+" ON "+qualified(table)+" (name)")
	execDatabaseFixture(t, ctx, pool, "CREATE VIEW "+qualified(view)+" AS SELECT id FROM "+qualified(table))
	if engine == "mysql" {
		defer pool.Exec("DROP VIEW " + qualified(view))
	}
	execDatabaseFixture(t, ctx, pool, "INSERT INTO "+qualified(parent)+" VALUES (1), (2)")
	execDatabaseFixture(t, ctx, pool, "INSERT INTO "+qualified(table)+" VALUES (3, 1, 'a'), (2, 1, 'a'), (1, 2, NULL)")

	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	catalog, err := listDatabaseCatalog(ctx, tx, engine, DatabaseCatalogInput{Database: database, Schema: schema, IncludeRoutines: true})
	hasRoutine := func(name, kind string) bool {
		return slices.ContainsFunc(catalog.Routines, func(r DatabaseRoutine) bool {
			return r.Schema == schema && r.Kind == kind && r.Name == name && r.OID != "" && r.Language == "sql"
		})
	}
	if engine == "postgres" && (!hasRoutine("lookup(integer)", "FUNCTION") || !hasRoutine("refresh_data()", "PROCEDURE")) {
		t.Fatalf("routines %+v: %v", catalog.Routines, err)
	}
	if err != nil || catalog.Database != database || catalog.Schema != schema || !slices.Contains(catalog.Databases, database) ||
		!slices.Contains(catalog.Tables, DatabaseCatalogTable{Schema: schema, Name: view, Kind: "VIEW"}) {
		t.Fatalf("catalog %+v: %v", catalog, err)
	}
	structure, err := readDatabaseTableStructure(ctx, tx, engine, DatabaseTableInput{Schema: schema, Table: table})
	if err != nil || len(structure.Columns) != 3 || structure.Columns[2].Default == nil || !strings.Contains(*structure.Columns[2].Default, "x") ||
		len(structure.Indexes) < 2 || len(structure.Constraints) != 2 || !slices.Equal(databasePageKey(structure), []string{"source", "id"}) {
		t.Fatalf("structure %+v: %v", structure, err)
	}
	preview, err := previewDatabaseTable(ctx, tx, engine, DatabasePreviewInput{Schema: schema, Table: table, Limit: 1, SortColumn: "name", FilterColumn: "name", FilterValue: "a"})
	if err != nil || len(preview.Rows) != 1 || !preview.HasMore || preview.UnstableOrder || *preview.Rows[0][0] != "2" {
		t.Fatalf("first page %+v: %v", preview, err)
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("close metadata transaction: %v", err)
	}
	query := func(ctx context.Context, statement string, limit int) (DatabaseQueryResult, error) {
		tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return DatabaseQueryResult{}, err
		}
		defer tx.Rollback()
		return runDatabaseQuery(ctx, tx, engine, DatabaseQueryInput{SQL: statement, Limit: limit})
	}
	result, err := query(ctx, "SELECT name FROM "+qualified(table)+" WHERE id = 1;", 0)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != nil {
		t.Fatalf("null query %+v: %v", result, err)
	}
	result, err = query(ctx, "SELECT repeat('x', 100000)", 0)
	if err != nil || !result.Truncated || len(*result.Rows[0][0]) != databaseMaxCellBytes {
		t.Fatalf("large cell result was not bounded: truncated=%v, err=%v", result.Truncated, err)
	}
	if _, err = query(ctx, "SELECT 1; SELECT 2", 0); err == nil {
		t.Fatal("native parser accepted two statements")
	}
	deleteStatement := "WITH selected AS (DELETE FROM " + qualified(table) + " RETURNING id) SELECT id FROM selected"
	sleepStatement := "SELECT pg_sleep(10)"
	if engine == "mysql" {
		deleteStatement = "WITH selected AS (SELECT 1 AS id) DELETE FROM " + qualified(table) + " WHERE id IN (SELECT id FROM selected)"
		sleepStatement = "SELECT SLEEP(10)"
	}
	_, err = query(ctx, deleteStatement, 0)
	var pgError *pgconn.PgError
	var mySQLError *mysql.MySQLError
	if engine == "postgres" && (!errors.As(err, &pgError) || pgError.Code != "25006") ||
		engine == "mysql" && (!errors.As(err, &mySQLError) || mySQLError.Number != 1792) {
		t.Fatalf("expected database read-only error, got %v", err)
	}
	var count int
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+qualified(table)).Scan(&count); err != nil || count != 3 {
		t.Fatalf("fixture row count changed: %d / %v", count, err)
	}
	sleepCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	started := time.Now()
	_, err = query(sleepCtx, sleepStatement, 0)
	if err == nil || sleepCtx.Err() == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("query did not cancel promptly: %v / %v", time.Since(started), err)
	}
}

func execDatabaseFixture(t *testing.T, ctx context.Context, pool *sql.DB, statement string) {
	t.Helper()
	if _, err := pool.ExecContext(ctx, statement); err != nil {
		t.Fatalf("setup %s: %v", statement, err)
	}
}
