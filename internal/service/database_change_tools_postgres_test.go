//go:build restore_postgres

package service

import (
	"context"

	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseChangeToolsPostgres(t *testing.T) {
	s, source, sourceDB := isolatedRestorePostgres(t)
	ctx, ws := t.Context(), directDatabaseWorkspaceID
	open := func(name, database string, readOnly bool) DatabaseProfile {
		t.Helper()
		profile, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
			Name: name, Engine: DatabasePostgres, Transport: "direct", Host: source.Host, Port: source.Port,
			Username: source.Username, Database: database, Environment: "test", ReadOnly: readOnly,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.OpenDatabaseConnection(ctx, ws, profile.ID, ""); err != nil {
			t.Fatal(err)
		}
		return profile
	}
	target := open("Sync target", "other_db", false)
	trial := open("Trial target", "empty_b", false)
	if _, err := sourceDB.ExecContext(ctx, "CREATE DATABASE interrupted_trial"); err != nil {
		t.Fatal(err)
	}
	interrupted := open("Interrupted target", "interrupted_trial", false)
	readOnly := open("Read-only target", "other_db", true)
	targetDB, _, _, err := s.DatabaseSession(ws, target.ID, "other_db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sourceDB.ExecContext(ctx, "CREATE TABLE orders (id int PRIMARY KEY, label text); INSERT INTO orders VALUES (1,'new'),(2,'new')"); err != nil {
		t.Fatal(err)
	}
	if _, err := targetDB.ExecContext(ctx, "CREATE TABLE orders (id int PRIMARY KEY, label text); INSERT INTO orders VALUES (1,'old'),(2,'old')"); err != nil {
		t.Fatal(err)
	}

	for _, entry := range []string{"agent", "mcp"} {
		t.Run(entry+" approval and scope", func(t *testing.T) {
			session, err := s.OpenAgentToolSession("database-fixture")
			if entry == "mcp" {
				session, err = s.OpenMCPToolSession("database-fixture")
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.CloseToolSession(session)
			rule := ToolRule{Mode: ToolAutonomous, Permissions: ToolWrite, ExpiresAt: time.Now().Add(time.Minute)}
			grant := func(p DatabaseProfile) string {
				t.Helper()
				if entry == "mcp" {
					for _, selection := range s.MCPDatabases() {
						if selection.ConnectionID == p.ID && selection.Database == p.Database {
							handle, err := s.GrantMCPDatabase(session, ws, p.ID, selection.ID, p.Database, "public", !p.ReadOnly)
							if err != nil {
								t.Fatal(err)
							}
							return handle
						}
					}
					t.Fatal("missing live database selection")
				}
				handle, err := s.GrantDatabaseToolResource(session, ws, p.ID, p.Database, "public", rule)
				if err != nil {
					t.Fatal(err)
				}
				return handle
			}
			from, to, trialHandle, ro := grant(source), grant(target), grant(trial), grant(readOnly)
			invoke := func(name, resource, peer string, args any) ToolResult {
				t.Helper()
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				call, err := session.Start(ctx, ToolRequest{Name: name, Resource: resource, Peer: peer, Arguments: raw})
				if err != nil {
					return ToolResult{Err: err}
				}
				return <-call.Done
			}
			decode := func(result ToolResult, value any) {
				t.Helper()
				if result.Status != ToolSucceeded {
					t.Fatalf("tool: %v %+v", result.Err, result.Content)
				}
				raw, err := json.Marshal(result.Content)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, value); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(id int, want string) {
				t.Helper()
				var label string
				if err := targetDB.QueryRowContext(ctx, "SELECT label FROM orders WHERE id=$1", id).Scan(&label); err != nil || label != want {
					t.Fatalf("row %d: %q, want %q, err=%v", id, label, want, err)
				}
			}
			if _, err := targetDB.ExecContext(ctx, "UPDATE orders SET label='old'"); err != nil {
				t.Fatal(err)
			}
			scope := databaseToolDiff{SourceTable: "orders", TargetTable: "orders", Limit: 10}
			var diff DatabaseDataCompareResult
			decode(invoke("database.diff_rows", to, from, scope), &diff)
			if len(diff.Differences) != 2 {
				t.Fatalf("differences: %+v", diff.Differences)
			}
			args := databaseToolSync{databaseToolDiff: scope, Fingerprint: diff.Fingerprint, RowIDs: []string{diff.Differences[0].ID}}
			s.SetToolApprovalHandler(func(_ context.Context, _ ToolApproval) bool { return false })
			if result := invoke("database.sync_rows", to, from, args); !errors.Is(result.Err, ErrToolDenied) {
				t.Fatalf("denied: %v", result.Err)
			}
			if result := invoke("database.sync_rows", ro, from, args); !errors.Is(result.Err, ErrToolDenied) {
				t.Fatalf("read-only: %v", result.Err)
			}
			expect(1, "old")
			expect(2, "old")
			if result := invoke("database.sync_rows", from, to, args); result.Err == nil {
				t.Fatal("reversed scope accepted")
			}
			s.SetToolApprovalHandler(func(_ context.Context, _ ToolApproval) bool {
				if _, err := targetDB.ExecContext(ctx, "UPDATE orders SET label='concurrent' WHERE id=1"); err != nil {
					t.Error(err)
				}
				return true
			})
			if result := invoke("database.sync_rows", to, from, args); result.Err == nil {
				t.Fatal("changed version accepted")
			}
			expect(1, "concurrent")
			expect(2, "old")
			decode(invoke("database.diff_rows", to, from, scope), &diff)
			args.Fingerprint, args.RowIDs = diff.Fingerprint, []string{diff.Differences[0].ID}
			s.SetToolApprovalHandler(func(_ context.Context, approval ToolApproval) bool {
				if approval.Tool == "database.sync_rows" && (!strings.Contains(approval.Command, "postgres.public.orders → other_db.public.orders") ||
					!strings.Contains(approval.Difference, "concurrent")) {
					t.Errorf("approval: %+v", approval)
				}
				return true
			})
			result := invoke("database.sync_rows", to, from, args)
			if result.Status != ToolSucceeded {
				t.Fatalf("sync: %v, %+v", result.Err, result.Content)
			}
			expect(1, "new")
			expect(2, "old")
			if result := invoke("database.sync_rows", to, from, args); result.Err == nil {
				t.Fatal("stale approval replay accepted")
			}

			if entry != "mcp" {
				return
			}
			var archive databaseToolArchive
			decode(invoke("database.backup", from, "", struct{}{}), &archive)
			var manifest DatabaseBackupManifest
			decode(invoke("database.verify_backup", from, "", archive), &manifest)
			if manifest.Database != "postgres" || manifest.Schema != "public" {
				t.Fatalf("manifest: %+v", manifest)
			}
			if result := invoke("database.trial_restore", to, from, archive); result.Err == nil {
				t.Fatal("nonempty target accepted")
			}
			interruptedHandle := grant(interrupted)
			blockedPool, _, _, err := s.DatabaseSession(ws, interrupted.ID, interrupted.Database)
			if err != nil {
				t.Fatal(err)
			}
			blocker, err := blockedPool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback()
			if _, err := blocker.ExecContext(ctx, "LOCK TABLE pg_catalog.pg_class IN SHARE MODE"); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(archive)
			if err != nil {
				t.Fatal(err)
			}
			call, err := session.Start(ctx, ToolRequest{Name: "database.trial_restore", Resource: interruptedHandle, Peer: from, Arguments: raw})
			if err != nil {
				t.Fatal(err)
			}
			wait, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			for {
				var blocked bool
				if err := sourceDB.QueryRowContext(wait, `SELECT EXISTS(SELECT FROM pg_catalog.pg_stat_activity
      WHERE datname='interrupted_trial' AND wait_event_type='Lock')`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case interruptedResult := <-call.Done:
					t.Fatalf("restore finished before cancellation: %+v", interruptedResult)
				case <-wait.Done():
					t.Fatal("restore never reached the blocked write")
				case <-time.After(15 * time.Millisecond):
				}
			}
			if !session.Cancel(call.ID) {
				t.Fatal("restore call no longer active")
			}
			interruptedResult := <-call.Done
			if interruptedResult.Status != ToolFailed || interruptedResult.Content == nil || interruptedResult.Err == nil || !strings.Contains(interruptedResult.Err.Error(), "写入范围待核对") {
				t.Fatalf("missing interrupted restore receipt: %+v", interruptedResult)
			}
			if err := blocker.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := checkEmptyDatabase(ctx, blockedPool, DatabasePostgres); err != nil {
				t.Fatal(err)
			}
			t.Log("canceled native restore retained its target and recovery receipt; interrupted trial remained empty")

			var restored struct{ Result DatabaseRestoreResult }
			decode(invoke("database.trial_restore", trialHandle, from, archive), &restored)
			if !restored.Result.Verified || restored.Result.Database != "empty_b" {
				t.Fatalf("restore: %+v", restored)
			}
			pool, _, _, err := s.DatabaseSession(ws, trial.ID, "empty_b")
			if err != nil {
				t.Fatal(err)
			}
			var count int
			err = pool.QueryRowContext(ctx, "SELECT count(*) FROM orders WHERE label='new'").Scan(&count)
			if err != nil || count != 2 {
				t.Fatalf("trial rows %d: %v", count, err)
			}
		})
	}
}
