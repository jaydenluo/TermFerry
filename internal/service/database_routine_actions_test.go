package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseRoutineCall(t *testing.T) {
	d := DatabaseRoutineDetail{Parameters: []DatabaseRoutineParameter{
		{Name: "a", Type: "text", Mode: "IN"},
		{Name: "b", Type: "integer", Mode: "OUT"},
		{Name: "c", Type: "text[]", Mode: "VARIADIC"},
	}}
	value := "O'Brien"
	call, args, err := databaseRoutineCall(DatabasePostgres, "FUNCTION", "s.f", d, []*string{&value, nil})
	if err != nil || call != "SELECT * FROM s.f($1::pg_catalog.text::text, VARIADIC $2::pg_catalog.text::text[]) LIMIT 101" || len(args) != 2 || args[0] != value || args[1] != nil {
		t.Fatalf("call %q %v %v", call, args, err)
	}
	for _, values := range [][]*string{{nil}, {nil, nil, nil}} {
		if _, _, err := databaseRoutineCall(DatabasePostgres, "FUNCTION", "s.f", d, values); err == nil {
			t.Fatal("expected to reject invalid parameter count")
		}
	}
	if _, _, err := databaseRoutineCall(DatabaseMariaDB, "FUNCTION", "s.f", d, []*string{nil, nil}); err == nil {
		t.Fatal("unexpected MariaDB OUT parameter")
	}
}

func TestDatabaseRoutineActionsIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local with disposable PostgreSQL and MySQL binaries")
	}
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			const ws = directDatabaseWorkspaceID
			const database = "termferry"
			user, password, schema := "termferry", "", "public"
			if engine == DatabaseMySQL {
				user, password, schema = "root", "fixture-local-only", database
			}
			connect := func(readOnly bool) string {
				t.Helper()
				profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "fixture", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: database, ReadOnly: readOnly}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := svc.OpenDatabaseConnection(ctx, ws, profile.ID, password); err != nil {
					t.Fatal(err)
				}
				return profile.ID
			}
			target := DatabaseRoutineInput{ConnectionID: connect(true), Database: database, Schema: schema, Kind: "FUNCTION", RawName: "lookup"}
			run := func(action string, ddl, original string, values ...*string) (DatabaseQueryResult, error) {
				return svc.ExecuteDatabaseRoutine(ctx, ws, DatabaseRoutineAction{Target: target, Action: action, DDL: ddl, OriginalDDL: original, Values: values})
			}
			for _, action := range []string{"run", "drop", "edit", "create"} {
				if _, err := run(action, "", ""); !errors.Is(err, errDatabaseProfileReadOnly) {
					t.Fatalf("%s: %v", action, err)
				}
			}
			target.ConnectionID = connect(false)
			pool, _, _, err := svc.DatabaseSession(ws, target.ConnectionID, database)
			if err != nil {
				t.Fatal(err)
			}
			detail := func() DatabaseRoutineDetail {
				t.Helper()
				d, err := svc.GetDatabaseRoutine(ctx, ws, target)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			check := func(ddl, want string, values ...*string) {
				t.Helper()
				got, err := run("run", "", ddl, values...)
				if err != nil || len(got.Rows) == 0 || got.Rows[0][0] == nil || *got.Rows[0][0] != want {
					t.Fatalf("run: want %q, got %+v %v", want, got, err)
				}
			}
			text := "O'Brien; --"
			if engine == DatabaseMySQL {
				execDatabaseFixture(t, ctx, pool, "CREATE FUNCTION lookup(x varchar(100)) RETURNS varchar(100) DETERMINISTIC RETURN COALESCE(x,'NULL')")
				d := detail()
				check(d.DDL, text, &text)
				check(d.DDL, "NULL", nil)
				if _, err := run("drop", "", d.DDL); err == nil {
					t.Fatal("mysql DROP accepted")
				}
				return
			}
			create := func(ddl string) {
				t.Helper()
				target.OID = ""
				if _, err := run("create", ddl, ""); err != nil {
					t.Fatalf("create: %v", err)
				}
			}
			selectOID := func(signature string) {
				t.Helper()
				if err := pool.QueryRowContext(ctx, "SELECT $1::text::regprocedure::oid::text", signature).Scan(&target.OID); err != nil {
					t.Fatal(err)
				}
			}
			const integerDDL = `CREATE FUNCTION "public"."lookup"(x integer DEFAULT 0) RETURNS integer LANGUAGE sql AS $$ SELECT x + 1; $$;`
			if _, err := run("create", integerDDL+" DROP TABLE test;", ""); err == nil {
				t.Fatal("multiple statements accepted")
			}
			if _, err := run("create", strings.Replace(integerDDL, "lookup", "other", 1), ""); err == nil {
				t.Fatal("wrong target accepted")
			}
			create(integerDDL)
			create(`CREATE FUNCTION "public"."lookup"(x text) RETURNS text LANGUAGE sql AS $$ SELECT coalesce(x,'NULL'); $$;`)
			selectOID("public.lookup(text)")
			d := detail()
			check(d.DDL, text, &text)
			check(d.DDL, "NULL", nil)
			check(d.DDL, "", new(string))
			selectOID("public.lookup(integer)")
			i := detail()
			value := "41"
			check(i.DDL, "42", &value)
			for _, ddl := range []string{d.DDL, i.DDL + "; SELECT 1;"} {
				if _, err := run("edit", ddl, i.DDL); err == nil {
					t.Fatal("changed overload or multi-statement accepted")
				}
			}
			if _, err := run("edit", strings.Replace(i.DDL, "x + 1", "x + 2", 1), i.DDL); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"drop", "edit", "run"} {
				if _, err := run(action, i.DDL, i.DDL, &value); err == nil {
					t.Fatal("stale definition accepted")
				}
			}
			i = detail()
			check(i.DDL, "43", &value)
			if _, err := run("drop", "", i.DDL); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.GetDatabaseRoutine(ctx, ws, target); err == nil {
				t.Fatal("object still exists")
			}
			selectOID("public.lookup(text)")
			check(d.DDL, text, &text)

			target.RawName = "series"
			create(`CREATE FUNCTION "public"."series"(VARIADIC xs integer[]) RETURNS TABLE (n integer) LANGUAGE SQL AS $$ SELECT unnest(xs) $$;`)
			selectOID("public.series(integer[])")
			array := "{41,42}"
			check(detail().DDL, "41", &array)
			execDatabaseFixture(t, ctx, pool, "CREATE TABLE sample AS SELECT generate_series(1,150) AS x")
			target.RawName = "items"
			create(`CREATE FUNCTION "public"."items"() RETURNS SETOF integer LANGUAGE sql AS $$ SELECT x FROM sample; $$;`)
			selectOID("public.items()")
			items := detail()
			if _, err := run("edit", strings.Replace(items.DDL, "SELECT x", "SELECT x + 1", 1), items.DDL); err != nil {
				t.Fatal(err)
			}
			page, err := run("run", "", detail().DDL)
			if err != nil || !page.HasMore || len(page.Rows) != databaseDefaultPageSize {
				t.Fatalf("first page: got %d rows, hasMore %t: %v", len(page.Rows), page.HasMore, err)
			}
			target.Kind, target.RawName = "PROCEDURE", "fill"
			create(`CREATE PROCEDURE "public"."fill"(IN x integer, OUT y integer) LANGUAGE SQL AS $$ SELECT x + 1; $$;`)
			selectOID("public.fill(integer)")
			proc := detail()
			check(proc.DDL, "42", &value)
			if _, err := run("edit", strings.Replace(proc.DDL, "x + 1", "x + 2", 1), proc.DDL); err != nil {
				t.Fatal(err)
			}
			check(detail().DDL, "43", &value)
			if _, err := run("drop", "", detail().DDL); err != nil {
				t.Fatal(err)
			}
			create(`CREATE PROCEDURE "public"."fill"() LANGUAGE plpgsql AS $$ BEGIN INSERT INTO sample VALUES(999); END; $$;`)
			selectOID("public.fill()")
			if _, err := run("run", "", detail().DDL); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM sample WHERE x=999").Scan(&count); err != nil || count != 1 {
				t.Fatalf("committed procedure: %d, %v", count, err)
			}

			// The common extension overloads are callable but managed by pgcrypto.
			var available bool
			if err := pool.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name='pgcrypto')").Scan(&available); err != nil {
				t.Fatal(err)
			}
			if available {
				execDatabaseFixture(t, ctx, pool, "CREATE EXTENSION pgcrypto")
				target.Kind, target.RawName = "FUNCTION", "armor"
				selectOID("public.armor(bytea)")
				armor := detail()
				data := `\x6162`
				out, err := run("run", "", armor.DDL, &data)
				// The standard database result sanitizer masks armored output.
				if err != nil || len(out.Rows) != 1 || out.Rows[0][0] == nil || strings.TrimSpace(*out.Rows[0][0]) != "[redacted]" {
					t.Fatalf("extension call: %+v, %v", out, err)
				}
				for _, action := range []string{"edit", "drop"} {
					if _, err := run(action, armor.DDL, armor.DDL); err == nil || !strings.Contains(err.Error(), "扩展") {
						t.Fatalf("unexpected extension action result: %s %v", action, err)
					}
				}
			}
		})
	}
}
