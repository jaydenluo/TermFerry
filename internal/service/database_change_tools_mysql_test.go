package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Uses only the disposable, loopback-only MySQL server started by startCellEditFixture.
func TestDatabaseChangeToolsMySQL(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local and -cell-edit-mysql-bin")
	}
	port := startCellEditFixture(t, DatabaseMySQL)
	ctx, ws := t.Context(), directDatabaseWorkspaceID
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	open := func(name, database string, readOnly bool) (DatabaseProfile, *sql.DB) {
		t.Helper()
		p, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
			Name: name, Engine: DatabaseMySQL, Transport: "direct", Host: "127.0.0.1", Port: port, Username: "root", Database: database, Environment: "test", ReadOnly: readOnly,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.OpenDatabaseConnection(ctx, ws, p.ID, "fixture-local-only"); err != nil {
			t.Fatal(err)
		}
		pool, _, _, err := s.DatabaseSession(ws, p.ID, database)
		if err != nil {
			t.Fatal(err)
		}
		return p, pool
	}
	source, src := open("Source", "termferry", false)
	execDatabaseFixture(t, ctx, src, "CREATE DATABASE dst")
	target, dst := open("Target", "dst", false)
	readOnly, _ := open("Read-only target", "dst", true)
	for _, db := range []*sql.DB{src, dst} {
		for _, q := range []string{
			"CREATE TABLE orders (tenant int, id int, label varchar(32), PRIMARY KEY(tenant,id)) ENGINE=InnoDB",
			"CREATE TABLE unkeyed (id int NOT NULL UNIQUE) ENGINE=InnoDB",
			"CREATE TABLE legacy (id int PRIMARY KEY) ENGINE=MyISAM",
			"INSERT INTO legacy VALUES (1)",
		} {
			execDatabaseFixture(t, ctx, db, q)
		}
	}
	execDatabaseFixture(t, ctx, src, "INSERT INTO orders VALUES (1,1,'new'),(1,2,'inserted'),(2,1,'unapproved')")
	const before = "1/1/old,1/3/delete,2/1/keep"
	const after = "1/1/new,1/2/inserted,2/1/keep"
	expect := func(t *testing.T, db *sql.DB, want string) {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, "SELECT GROUP_CONCAT(CONCAT_WS('/',tenant,id,label) ORDER BY tenant,id) FROM orders").Scan(&got); err != nil || got != want {
			t.Fatalf("got %q want %q: %v", got, want, err)
		}
	}
	for _, entry := range []string{"agent", "mcp"} {
		t.Run(entry, func(t *testing.T) {
			execDatabaseFixture(t, ctx, dst, "DELETE FROM orders")
			execDatabaseFixture(t, ctx, dst, "INSERT INTO orders VALUES (1,1,'old'),(1,3,'delete'),(2,1,'keep')")
			start := s.OpenAgentToolSession
			if entry == "mcp" {
				start = s.OpenMCPToolSession
			}
			session, err := start("mysql-fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer s.CloseToolSession(session)
			grant := func(p DatabaseProfile) string {
				t.Helper()
				var handle string
				var err error
				if entry == "mcp" {
					for _, selection := range s.MCPDatabases() {
						if selection.ConnectionID == p.ID && selection.Database == p.Database {
							handle, err = s.GrantMCPDatabase(session, ws, p.ID, selection.ID, p.Database, p.Database, !p.ReadOnly)
							break
						}
					}
				} else {
					handle, err = s.GrantDatabaseToolResource(session, ws, p.ID, p.Database, p.Database, mcpRule(!p.ReadOnly, false))
				}
				if err != nil || handle == "" {
					t.Fatalf("grant: %v", err)
				}
				return handle
			}
			from, to, ro := grant(source), grant(target), grant(readOnly)
			scope := databaseToolDiff{SourceTable: "orders", TargetTable: "orders", Limit: 10}
			decode := func(r ToolResult, v any) {
				t.Helper()
				if r.Status != ToolSucceeded {
					t.Fatalf("tool: %v %+v", r.Err, r.Content)
				}
				raw, err := json.Marshal(r.Content)
				if err != nil {
					t.Fatal(err)
				}
				if err = json.Unmarshal(raw, v); err != nil {
					t.Fatal(err)
				}
			}
			diff := func() databaseToolSync {
				t.Helper()
				var d DatabaseDataCompareResult
				decode(a04Call(t, session, "database.diff_rows", to, from, scope), &d)
				if d.Engine != DatabaseMySQL || d.Source.Database != "termferry" || d.Target.Database != "dst" || len(d.Differences) != 4 ||
					!slices.Equal(d.KeyColumns, []DatabaseCompareMapping{{Source: "tenant", Target: "tenant"}, {Source: "id", Target: "id"}}) || !databaseToolDigest(d.Fingerprint) {
					t.Fatalf("diff: %+v", d)
				}
				args := databaseToolSync{databaseToolDiff: scope, Fingerprint: d.Fingerprint}
				for _, row := range d.Differences {
					if *row.Key[0] == "1" {
						args.RowIDs = append(args.RowIDs, row.ID)
					}
				}
				if len(args.RowIDs) != 3 {
					t.Fatal("wrong approved keys")
				}
				return args
			}
			syncRows := func(p databaseToolSync) ToolResult { return a04Call(t, session, "database.sync_rows", to, from, p) }
			args := diff()
			// The workbench omits MySQL schema. Its comparison must resolve to
			// the same fingerprint and row IDs as the explicitly scoped tools.
			page, err := s.CompareDatabaseData(ctx, DatabaseDataCompareInput{
				Source: DatabaseCompareEndpoint{WorkspaceID: ws, ConnectionID: source.ID, Database: source.Database, Table: "orders"},
				Target: DatabaseCompareEndpoint{WorkspaceID: ws, ConnectionID: target.ID, Database: target.Database, Table: "orders"},
				Limit:  scope.Limit,
			})
			if err != nil || page.Fingerprint != args.Fingerprint || len(page.Differences) != 4 {
				t.Fatalf("workbench comparison mismatch: %+v %v", page, err)
			}
			for i, id := range args.RowIDs {
				if page.Differences[i].ID != id {
					t.Fatal("workbench row ID mismatch")
				}
			}
			approvals := 0
			s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
				approvals++
				if a.Version != args.Fingerprint || !strings.Contains(a.Command, "termferry.orders → dst.orders") ||
					!strings.Contains(a.Difference, "inserted") || strings.Contains(a.Difference, "unapproved") {
					t.Errorf("approval: %+v", a)
				}
				return false
			})
			if r := syncRows(args); !errors.Is(r.Err, ErrToolDenied) || approvals != 1 {
				t.Fatalf("denied: %v approvals=%d", r.Err, approvals)
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := session.Start(ctx, ToolRequest{Name: "database.sync_rows", Resource: ro, Peer: from, Arguments: raw}); !errors.Is(err, ErrToolDenied) {
				t.Fatalf("read-only: %v", err)
			}
			if r := a04Call(t, session, "database.sync_rows", from, to, args); r.Err == nil {
				t.Fatal("reversed fingerprint accepted")
			}
			wrongPage := args
			wrongPage.Offset = 3
			if r := syncRows(wrongPage); r.Err == nil || approvals != 1 {
				t.Fatal("out-of-scope rows reached approval")
			}
			for _, table := range []string{"legacy", "unkeyed"} {
				invalid := args
				invalid.TargetTable = table
				if r := syncRows(invalid); r.Err == nil || !strings.Contains(r.Err.Error(), "InnoDB") || approvals != 1 {
					t.Fatalf("unsafe target: %s: %v", table, r.Err)
				}
				invalid.SourceTable = table
				if r := a04Call(t, session, "database.diff_rows", to, from, invalid.databaseToolDiff); r.Err == nil || !strings.Contains(r.Err.Error(), "InnoDB") {
					t.Fatalf("unsafe source: %s", table)
				}
			}
			for _, ddl := range [][2]string{
				{"CREATE TRIGGER side_effect AFTER UPDATE ON orders FOR EACH ROW INSERT INTO legacy VALUES (2)", "DROP TRIGGER side_effect"},
				{"CREATE TABLE child (tenant int, id int, FOREIGN KEY (tenant,id) REFERENCES orders(tenant,id) ON DELETE CASCADE) ENGINE=InnoDB", "DROP TABLE child"},
			} {
				execDatabaseFixture(t, ctx, dst, ddl[0])
				if r := syncRows(args); r.Err == nil || !strings.Contains(r.Err.Error(), "传入外键") || approvals != 1 {
					t.Fatalf("unsafe side effects: %v", r.Err)
				}
				execDatabaseFixture(t, ctx, dst, ddl[1])
			}
			var legacy string
			if err := dst.QueryRowContext(ctx, "SELECT GROUP_CONCAT(id) FROM legacy").Scan(&legacy); err != nil || legacy != "1" {
				t.Fatalf("nontransactional data: %s %v", legacy, err)
			}
			expect(t, dst, before)
			s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
			for _, cancel := range []bool{true, false} {
				result := interruptMySQLToolSync(t, session, from, to, raw, src, dst, cancel)
				if result.Status != ToolFailed || result.Err == nil || result.Content == nil {
					t.Fatalf("missing failure receipt: %+v", result)
				}
				data, err := json.Marshal(result.Content)
				if err != nil {
					t.Fatal(err)
				}
				var failed struct{ Job DatabaseSyncJob }
				if err := json.Unmarshal(data, &failed); err != nil || failed.Job.ID == "" {
					t.Fatalf("missing job: %s %v", data, err)
				}
				if cancel {
					checkMySQLToolReceipt(t, session, from, to, args, failed.Job.ID, "failed")
				} else {
					if failed.Job.Status != "conflict" {
						t.Fatalf("missed concurrent source edit: %+v", failed.Job)
					}
					checkMySQLToolReceipt(t, session, from, to, args, failed.Job.ID, "unknown")
					execDatabaseFixture(t, ctx, src, "UPDATE orders SET label='new' WHERE tenant=1 AND id=1")
				}
				expect(t, dst, before)
			}
			s.SetToolApprovalHandler(func(_ context.Context, _ ToolApproval) bool {
				if _, err := dst.ExecContext(ctx, "UPDATE orders SET label='concurrent' WHERE tenant=1 AND id=1"); err != nil {
					t.Error(err)
				}
				return true
			})
			if r := syncRows(args); r.Err == nil {
				t.Fatal("target conflict accepted")
			}
			expect(t, dst, "1/1/concurrent,1/3/delete,2/1/keep")
			fresh := diff()
			if fresh.Fingerprint == args.Fingerprint {
				t.Fatal("stale fingerprint")
			}
			args = fresh
			s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
			var receipt struct{ Job DatabaseSyncJob }
			decode(syncRows(args), &receipt)
			job := receipt.Job
			if job.Status != "complete" || job.ComparisonFingerprint != args.Fingerprint || job.Review == nil || job.Review.Matched != 3 ||
				job.Planned != (DatabaseSyncCounts{Inserts: 1, Updates: 1, Deletes: 1}) || !slices.Equal(job.IncludedDifferenceIDs, args.RowIDs) {
				t.Fatalf("job: %+v", job)
			}
			expect(t, dst, after)
			checkMySQLToolReceipt(t, session, from, to, args, job.ID, "succeeded")
			checkMySQLToolReceipt(t, session, to, from, args, job.ID, "unknown")
			wrong := args
			wrong.RowIDs = []string{args.RowIDs[0], args.RowIDs[1], strings.Repeat("f", 64)}
			checkMySQLToolReceipt(t, session, from, to, wrong, job.ID, "unknown")
			expect(t, src, "1/1/new,1/2/inserted,2/1/unapproved")
			if r := syncRows(args); r.Err == nil {
				t.Fatal("accepted stale replay")
			}
			var remaining DatabaseDataCompareResult
			decode(a04Call(t, session, "database.diff_rows", to, from, scope), &remaining)
			if len(remaining.Differences) != 1 || *remaining.Differences[0].Key[0] != "2" {
				t.Fatalf("unexpected residual difference: %+v", remaining.Differences)
			}
			last := databaseToolSync{databaseToolDiff: scope, Fingerprint: remaining.Fingerprint, RowIDs: []string{remaining.Differences[0].ID}}
			s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool {
				if _, err := dst.ExecContext(ctx, "ALTER TABLE orders ENGINE=MyISAM"); err != nil {
					t.Error(err)
				}
				return true
			})
			if r := syncRows(last); !errors.Is(r.Err, ErrToolDenied) {
				t.Fatalf("engine switch: %v", r.Err)
			}
			expect(t, dst, after)
			execDatabaseFixture(t, ctx, dst, "ALTER TABLE orders ENGINE=InnoDB")
			t.Logf("verified composite PK (tenant,id), termferry → dst, 3 approved, 1 skipped, fingerprint %s, dst %s", args.Fingerprint, after)
		})
	}
}

// Wait for the actual target FOR UPDATE, after the approval recheck and preflight.
func interruptMySQLToolSync(t *testing.T, session *ToolSession, from, to string, raw json.RawMessage, src, dst *sql.DB, cancel bool) ToolResult {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	blocker, err := dst.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, "SELECT * FROM orders WHERE tenant=1 AND id=1 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	call, err := session.Start(ctx, ToolRequest{Name: "database.sync_rows", Resource: to, Peer: from, Arguments: raw})
	if err != nil {
		t.Fatal(err)
	}
	for {
		var waiting int
		if err := src.QueryRowContext(ctx, "SELECT COUNT(*) FROM performance_schema.data_lock_waits").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case result := <-call.Done:
			t.Fatalf("sync ended before waiting: %+v", result)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if cancel {
		if !session.Cancel(call.ID) {
			t.Fatal("sync ended before cancellation")
		}
	} else {
		execDatabaseFixture(t, ctx, src, "UPDATE orders SET label='edited' WHERE tenant=1 AND id=1")
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case result := <-call.Done:
		return result
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return ToolResult{}
}

func checkMySQLToolReceipt(t *testing.T, session *ToolSession, from, to string, args databaseToolSync, id, want string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	step := AgentTaskStep{Name: "database.sync_rows", Resource: 0, Peer: 1, Version: args.Fingerprint, Backup: id, Action: agentAction{Name: "database.sync_rows", Arguments: raw}}
	status, _, err := session.reconcileAgentStep(t.Context(), step, []string{to, from}, false)
	if status != want || (want == "unknown") != errors.Is(err, ErrToolRecoveryRequired) {
		t.Fatalf("receipt %s: %s %v, want %s", id, status, err, want)
	}
}
