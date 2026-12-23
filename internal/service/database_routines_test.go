package service

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDatabaseRoutineRejectInvalidTarget(t *testing.T) {
	for _, input := range []DatabaseRoutineInput{
		{Schema: "db", Database: "db", Kind: "FUNCTION x", RawName: "f"},
		{Schema: "db", Database: "db", Kind: "FUNCTION", RawName: "f\x00"},
		{Schema: "db", Database: "db", Kind: "PROCEDURE"},
		{Schema: "db", Database: "db", Kind: "FUNCTION", RawName: "f", OID: "99999999999"},
	} {
		if _, err := readDatabaseRoutine(context.Background(), nil, DatabasePostgres, input); err == nil {
			t.Fatalf("invalid identifier accepted: %+v", input)
		}
	}
	input := DatabaseRoutineInput{Schema: "other", Database: "db", Kind: "PROCEDURE", RawName: "p"}
	if _, err := readDatabaseRoutine(context.Background(), nil, DatabaseMySQL, input); err == nil {
		t.Fatal("accepted a cross-database target")
	}
}

func TestDatabaseRoutineCatalogIntegration(t *testing.T) {
	for _, fixture := range []struct{ engine, driver, env string }{
		{DatabasePostgres, "pgx", "TERMFERRY_DATABASE_TEST_POSTGRES"},
		{DatabaseMySQL, "mysql", "TERMFERRY_DATABASE_TEST_MYSQL"},
		{DatabaseMariaDB, "mysql", "TERMFERRY_DATABASE_TEST_MARIADB"},
	} {
		t.Run(fixture.engine, func(t *testing.T) {
			dsn := os.Getenv(fixture.env)
			if dsn == "" {
				t.Skipf("set %s to a disposable test database", fixture.env)
			}
			pool, err := sql.Open(fixture.driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			id := fmt.Sprintf("tf_routine_%d", time.Now().UnixNano())
			if fixture.engine == DatabasePostgres {
				testPostgresRoutineCatalog(t, ctx, pool, id)
			} else {
				testMySQLRoutineCatalog(t, ctx, pool, id, fixture.engine)
			}
		})
	}
}

func testPostgresRoutineCatalog(t *testing.T, ctx context.Context, pool *sql.DB, schema string) {
	execDatabaseFixture(t, ctx, pool, "CREATE SCHEMA "+schema)
	defer pool.Exec("DROP SCHEMA " + schema + " CASCADE")
	target := schema + `."lookup""value"`
	execDatabaseFixture(t, ctx, pool, "CREATE TYPE "+schema+`."Row Kind" AS ENUM ('ok')`)
	execDatabaseFixture(t, ctx, pool, "CREATE FUNCTION "+target+"(integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT AS 'SELECT $1'")
	execDatabaseFixture(t, ctx, pool, "COMMENT ON FUNCTION "+target+"(integer) IS 'one'")
	execDatabaseFixture(t, ctx, pool, "CREATE FUNCTION "+target+"(x "+schema+`."Row Kind", VARIADIC vals text[]) RETURNS TABLE (v text)
		LANGUAGE sql SECURITY DEFINER AS 'SELECT unnest(vals)'`)
	execDatabaseFixture(t, ctx, pool, "CREATE PROCEDURE "+schema+".refresh(INOUT a int) LANGUAGE sql AS 'SELECT a'")
	execDatabaseFixture(t, ctx, pool, "GRANT USAGE ON SCHEMA "+schema+" TO PUBLIC")
	execDatabaseFixture(t, ctx, pool, "REVOKE EXECUTE ON FUNCTION "+target+"(integer) FROM PUBLIC")
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	routines, err := listDatabaseRoutines(ctx, tx, DatabasePostgres, schema)
	if err != nil || len(routines) != 3 {
		t.Fatalf("routine listing: %+v, %v", routines, err)
	}
	var scalar DatabaseRoutineInput
	seen := map[string]bool{}
	for _, r := range routines {
		if r.Owner == "" || r.Language != "sql" || r.OID == "" || seen[r.OID] {
			t.Fatalf("invalid routine: %+v", r)
		}
		seen[r.OID] = true
		input := DatabaseRoutineInput{Schema: schema, Kind: r.Kind, RawName: r.RawName, OID: r.OID}
		d, err := readDatabaseRoutine(ctx, tx, DatabasePostgres, input)
		if err != nil || !strings.Contains(d.DDL, schema+".") || d.IdentityArguments == "" {
			t.Fatalf("definition: %+v, %v", d, err)
		}
		switch {
		case r.Kind == "PROCEDURE":
			if len(d.Parameters) != 1 || d.Parameters[0].Mode != "INOUT" || r.ResultType != "" {
				t.Fatalf("invalid procedure: %+v, %+v", r, d)
			}
		case r.Arguments == "integer":
			scalar = input
			if !d.Strict || d.Body != "SELECT $1" || d.Comment != "one" || r.ResultType != "integer" || r.Volatility != "IMMUTABLE" || r.Security != "INVOKER" ||
				!slices.Equal(d.Parameters, []DatabaseRoutineParameter{{Mode: "IN", Type: "integer"}}) {
				t.Fatalf("scalar: %+v, %+v", r, d)
			}
		default:
			typ := schema + `."Row Kind"`
			if r.Security != "DEFINER" || !d.ReturnsSet || !strings.Contains(d.IdentityArguments, typ) ||
				!slices.Equal(d.Parameters, []DatabaseRoutineParameter{
					{Name: "x", Type: typ, Mode: "IN"}, {Name: "vals", Type: "text[]", Mode: "VARIADIC"}, {Name: "v", Type: "text", Mode: "TABLE"},
				}) {
				t.Fatalf("table function: %+v, %+v", r, d)
			}
		}
		input.RawName += "changed"
		if _, err := readDatabaseRoutine(ctx, tx, DatabasePostgres, input); err == nil {
			t.Fatal("accepted stale name for OID")
		}
	}
	var superuser bool
	if err := tx.QueryRowContext(ctx, "SELECT current_setting('is_superuser')::bool").Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if superuser {
		if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE pg_monitor"); err != nil {
			t.Fatal(err)
		}
		visible, err := listDatabaseRoutines(ctx, tx, DatabasePostgres, schema)
		if err != nil || len(visible) != 2 || slices.ContainsFunc(visible, func(r DatabaseRoutine) bool { return r.OID == scalar.OID }) {
			t.Fatalf("unexpected routines for restricted role: %+v, %v", visible, err)
		}
		if _, err := readDatabaseRoutine(ctx, tx, DatabasePostgres, scalar); err == nil {
			t.Fatal("returned definition despite missing EXECUTE")
		}
	}
}

func TestDatabaseRoutinePgcryptoIntegration(t *testing.T) {
	dsn := os.Getenv("TERMFERRY_DATABASE_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires a disposable PostgreSQL database with pgcrypto installed")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var schema string
	err = tx.QueryRowContext(ctx, "SELECT nspname FROM pg_catalog.pg_extension JOIN pg_catalog.pg_namespace ON extnamespace=pg_namespace.oid WHERE extname='pgcrypto'").Scan(&schema)
	if err == sql.ErrNoRows {
		t.Skip("pgcrypto is not installed")
	}
	if err != nil {
		t.Fatal(err)
	}
	routines, err := listDatabaseRoutines(ctx, tx, DatabasePostgres, schema)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	for _, r := range routines {
		if r.RawName != "armor" {
			continue
		}
		found++
		d, err := readDatabaseRoutine(ctx, tx, DatabasePostgres, DatabaseRoutineInput{Schema: schema, RawName: r.RawName, Kind: r.Kind, OID: r.OID})
		if err != nil || d.Extension != "pgcrypto" || d.ObjectFile == "" || d.Body == "" || len(d.Parameters) != 1+strings.Count(r.Arguments, ",") {
			t.Fatalf("extension function: %+v, %+v, %v", r, d, err)
		}
	}
	if found < 2 {
		t.Fatalf("expected two armor overloads, found %d", found)
	}
}

func testMySQLRoutineCatalog(t *testing.T, ctx context.Context, pool *sql.DB, id, engine string) {
	var schema string
	if err := pool.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	name := id + "`x"
	qualified := quoteDatabaseIdentifier(engine, schema) + "." + quoteDatabaseIdentifier(engine, name)
	execDatabaseFixture(t, ctx, pool, "CREATE FUNCTION "+qualified+"(a INT) RETURNS INT DETERMINISTIC COMMENT 'one' SQL SECURITY INVOKER RETURN a")
	defer pool.Exec("DROP FUNCTION " + qualified)
	execDatabaseFixture(t, ctx, pool, "CREATE PROCEDURE "+qualified+"(IN a INT, OUT b INT) SET b = a")
	defer pool.Exec("DROP PROCEDURE " + qualified)
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	routines, err := listDatabaseRoutines(ctx, tx, engine, schema)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	for _, r := range routines {
		if r.RawName != name {
			continue
		}
		found++
		input := DatabaseRoutineInput{Database: schema, Schema: schema, RawName: r.RawName, Kind: r.Kind}
		d, err := readDatabaseRoutine(ctx, tx, engine, input)
		if err != nil || d.Body == "" || !strings.Contains(d.DDL, quoteDatabaseIdentifier(engine, name)) || r.Owner == "" || r.Language != "SQL" {
			t.Fatalf("detail: %+v, %+v, %v", r, d, err)
		}
		if r.Kind == "FUNCTION" {
			if len(d.Parameters) != 1 || d.Parameters[0].Mode != "IN" || d.Parameters[0].Name != "a" ||
				d.Comment != "one" || r.Security != "INVOKER" || !strings.Contains(r.ResultType, "int") {
				t.Fatalf("function: %+v, %+v", r, d)
			}
		} else if len(d.Parameters) != 2 || d.Parameters[1].Mode != "OUT" || d.Parameters[1].Name != "b" || !strings.Contains(r.Arguments, "OUT") {
			t.Fatalf("procedure: %+v, %+v", r, d)
		}
	}
	if found != 2 {
		t.Fatalf("missing routines: %+v", routines)
	}
}
