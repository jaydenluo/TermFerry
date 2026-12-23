package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseViewValidation(t *testing.T) {
	target := DatabaseViewInput{Database: "example", Schema: "public", Name: "items", Kind: ordinaryView}
	if err := validateViewTarget(DatabasePostgres, target, false); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "SELECT 1; DROP TABLE x", "; /*hi*/", "UPDATE x SET n=1", "selectx 1", "explain select 1"} {
		if _, err := databaseViewQuery(bad, DatabasePostgres, "", false); err == nil {
			t.Errorf("accepted invalid query %q", bad)
		}
	}
	for _, good := range []string{"/* leading */ WITH x AS (SELECT 1) SELECT * FROM x; -- tail", "SELECT ';'::text", "SELECT $body$;$body$", "SELECT 'it''s;e'"} {
		if _, err := databaseViewQuery(good, DatabasePostgres, "", false); err != nil {
			t.Errorf("rejected %q: %v", good, err)
		}
	}
	target.Kind = materializedView
	if validateViewTarget(DatabaseMySQL, target, false) == nil {
		t.Fatal("MySQL materialized view accepted")
	}
	for _, factor := range []string{"0", "101", "10); DROP TABLE x --", "9", "0x40"} {
		if _, err := postgresViewStatements(DatabaseViewChange{Target: target, Action: "create", Definition: "SELECT 1", Fillfactor: factor}, postgresViewState{}, false); err == nil {
			t.Errorf("accepted fillfactor %q", factor)
		}
	}
	target.Name = strings.Repeat("空", 22)
	if validateViewTarget(DatabasePostgres, target, false) == nil {
		t.Fatal("name would be truncated by PostgreSQL")
	}
}

func TestDatabaseViewPostgresIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("requires disposable PostgreSQL binaries and -cell-edit-local")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	port := startCellEditFixture(t, DatabasePostgres)
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	const ws = directDatabaseWorkspaceID
	connect := func(readOnly bool) string {
		t.Helper()
		p, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
			Name: "views", Engine: DatabasePostgres, Transport: "direct", Host: "127.0.0.1", Port: port, Username: "termferry", Database: "termferry", ReadOnly: readOnly,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	target := DatabaseViewInput{ConnectionID: connect(true), Database: "termferry", Schema: "public", Name: `my"view`, Kind: ordinaryView}
	if _, err = svc.ChangeDatabaseView(ctx, ws, DatabaseViewChange{Target: target, Action: "create", Definition: "SELECT 1"}, true); !errors.Is(err, errDatabaseProfileReadOnly) {
		t.Fatalf("unexpected read-only response %v", err)
	}
	target.ConnectionID = connect(false)
	db, _, _, err := svc.DatabaseSession(ws, target.ConnectionID, target.Database)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string) { t.Helper(); execDatabaseFixture(t, ctx, db, query) }
	exec("CREATE TABLE items (n int primary key)")
	exec("INSERT INTO items VALUES (1),(2)")
	read := func() DatabaseViewDetail {
		t.Helper()
		d, err := svc.GetDatabaseView(ctx, ws, target)
		if err != nil || d.Version == "" {
			t.Fatalf("get %s: %+v %v", target.Name, d, err)
		}
		return d
	}
	list := func() []DatabaseView {
		t.Helper()
		rows, err := svc.ListDatabaseViews(ctx, ws, target)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	preview := func(input DatabaseViewChange) DatabaseViewChange {
		t.Helper()
		input.Target = target
		if input.Action != "create" {
			input.Version = read().Version
		}
		plan, err := svc.ChangeDatabaseView(ctx, ws, input, false)
		if err != nil || plan.SQL == "" || plan.Token == "" {
			t.Fatalf("preview %s: %+v %v", input.Action, plan, err)
		}
		input.Token = plan.Token
		return input
	}
	apply := func(input DatabaseViewChange) {
		t.Helper()
		if _, err := svc.ChangeDatabaseView(ctx, ws, preview(input), true); err != nil {
			t.Fatalf("apply %s: %v", input.Action, err)
		}
	}
	reject := func(input DatabaseViewChange) {
		t.Helper()
		if _, err := svc.ChangeDatabaseView(ctx, ws, input, true); err == nil {
			t.Fatalf("accepted %+v", input)
		}
	}
	create := DatabaseViewChange{Action: "create", Definition: "SELECT n FROM items WHERE n>0; -- tail", Comment: `it's \ text'; DROP TABLE items; --`, CheckOption: "LOCAL", SecurityBarrier: true}
	altered := preview(create)
	altered.Definition = "SELECT 9 AS n"
	reject(altered)
	if len(list()) != 0 {
		t.Fatal("preview unexpectedly applied")
	}
	apply(create)
	views, d := list(), read()
	if len(views) != 1 || views[0].Comment != create.Comment || views[0].Owner != "termferry" || views[0].OID == "" || !d.SecurityBarrier || d.CheckOption != "LOCAL" || !strings.Contains(d.DDL, "COMMENT ON VIEW") {
		t.Fatalf("unexpected metadata: %+v %+v", views, d)
	}
	exec(`GRANT SELECT ON "my""view" TO PUBLIC`)
	exec(`CREATE RULE block_delete AS ON DELETE TO "my""view" DO INSTEAD NOTHING`)
	if len(read().Rules) != 1 {
		t.Fatal("missing rule")
	}
	old := preview(DatabaseViewChange{Action: "drop"})
	apply(DatabaseViewChange{Action: "edit", Definition: "WITH q AS (SELECT n FROM items) SELECT n FROM q WHERE n=1"})
	reject(old)
	d = read()
	if d.CheckOption != "" || d.SecurityBarrier || len(d.Rules) != 1 || list()[0].OID != views[0].OID || !strings.Contains(list()[0].ACL, "=r/") {
		t.Fatalf("edit metadata %+v, %+v", d, list())
	}
	exec(`CREATE VIEW dependent AS SELECT * FROM "my""view"`)
	reject(preview(DatabaseViewChange{Action: "drop"}))
	exec("DROP VIEW dependent")
	apply(DatabaseViewChange{Action: "drop"})
	if len(list()) != 0 {
		t.Fatal("drop failed")
	}
	target.Kind, target.Name = materializedView, "summary"
	apply(DatabaseViewChange{Action: "create", Definition: "SELECT n FROM items -- trailing comment", Fillfactor: "80"})
	views, d = list(), read()
	if len(views) != 1 || views[0].Populated || views[0].Fillfactor != "80" || d.Concurrent || !strings.Contains(d.DDL, "WITH NO DATA") {
		t.Fatalf("mat creation %+v %+v", views, d)
	}
	apply(DatabaseViewChange{Action: "refresh", WithData: true})
	if !list()[0].Populated || read().Concurrent {
		t.Fatal("incorrect refresh eligibility")
	}
	exec("CREATE UNIQUE INDEX partial_idx ON summary (n) WHERE n>0")
	if read().Concurrent {
		t.Fatal("accepted partial unique index")
	}
	exec("CREATE UNIQUE INDEX full_idx ON summary (n)")
	if !read().Concurrent {
		t.Fatal("unique index not detected")
	}
	exec("INSERT INTO items VALUES (3)")
	apply(DatabaseViewChange{Action: "refresh", WithData: true, Concurrent: true})
	var n int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM summary").Scan(&n); err != nil || n != 3 {
		t.Fatalf("concurrent refresh: %d, %v", n, err)
	}
	apply(DatabaseViewChange{Action: "edit", Comment: "note", Fillfactor: "90"})
	if list()[0].Fillfactor != "90" || list()[0].Comment != "note" || list()[0].OID != views[0].OID {
		t.Fatal("materialized view options")
	}
	apply(DatabaseViewChange{Action: "refresh"})
	if list()[0].Populated || read().Concurrent {
		t.Fatal("no-data refresh")
	}
	apply(DatabaseViewChange{Action: "drop"})
	if len(list()) != 0 {
		t.Fatal("mat drop failed")
	}
}
