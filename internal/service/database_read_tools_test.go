package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func a04Call(t *testing.T, session *ToolSession, name, resource, peer string, args any) ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	timeout := 12 * time.Second
	if name == "files.release" {
		// One release can spawn multiple SSH commands for build, backup,
		// publication, health checks and rollback. Bound the whole sequence.
		timeout = 55 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	call, err := session.Start(ctx, ToolRequest{Name: name, Resource: resource, Peer: peer, Arguments: raw})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-call.Done:
		return result
	case <-ctx.Done():
		t.Fatal("tool call stalled")
	}
	return ToolResult{}
}

func TestA04DatabaseReadToolsIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local and -cell-edit-mysql-bin")
	}
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			driver, adminDSN := "pgx", fmt.Sprintf("postgres://termferry@127.0.0.1:%d/termferry?sslmode=disable", port)
			schema := "public"
			setup := []string{
				"CREATE ROLE reader LOGIN PASSWORD 'isolated-reader'",
				"CREATE DATABASE comparison",
				"CREATE TABLE sample (id integer PRIMARY KEY)",
				"INSERT INTO sample VALUES (1),(2),(3),(4)",
				"GRANT SELECT ON sample TO reader",
				"CREATE FUNCTION a04_effect() RETURNS integer LANGUAGE SQL AS 'INSERT INTO sample VALUES (99) RETURNING id'",
				"CREATE VIEW effect_view AS SELECT a04_effect() AS id",
				"GRANT SELECT ON effect_view TO reader",
			}
			if engine == DatabaseMySQL {
				schema, driver, adminDSN = "termferry", "mysql", fmt.Sprintf("root:fixture-local-only@tcp(127.0.0.1:%d)/termferry", port)
				setup = []string{
					"CREATE USER reader@'127.0.0.1' IDENTIFIED BY 'isolated-reader'", "CREATE DATABASE comparison",
					"CREATE TABLE sample (id int PRIMARY KEY)", "INSERT INTO sample VALUES (1),(2),(3),(4)",
					"GRANT SELECT ON termferry.sample TO reader@'127.0.0.1'",
					"CREATE FUNCTION a04_effect() RETURNS INT DETERMINISTIC MODIFIES SQL DATA BEGIN INSERT INTO sample VALUES (99); RETURN 1; END",
					"CREATE VIEW effect_view AS SELECT a04_effect() AS id",
					"GRANT SELECT ON termferry.effect_view TO reader@'127.0.0.1'",
				}
			}
			execute := func(dsn string, statements ...string) *sql.DB {
				t.Helper()
				admin, err := sql.Open(driver, dsn)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { admin.Close() })
				for _, statement := range statements {
					if _, err := admin.ExecContext(t.Context(), statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
				return admin
			}
			admin := execute(adminDSN, setup...)
			grantComparison := "GRANT SELECT ON sample TO reader"
			if engine == DatabaseMySQL {
				grantComparison = "GRANT SELECT ON comparison.sample TO reader@'127.0.0.1'"
			}
			comparisonDSN := strings.ReplaceAll(adminDSN, "/termferry?", "/comparison?")
			if engine == DatabaseMySQL {
				comparisonDSN = strings.Replace(adminDSN, ")/termferry", ")/comparison", 1)
			}
			comparisonDB := execute(comparisonDSN,
				"CREATE TABLE sample (id integer PRIMARY KEY, extra varchar(20))", grantComparison)

			service, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { service.Close() })
			session, err := service.OpenAgentToolSession("isolated-db")
			if err != nil {
				t.Fatal(err)
			}
			profile, err := service.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
				Engine: engine, Name: "A04 fixture", Transport: "direct", Host: "127.0.0.1", Port: port, Username: "reader", Database: "termferry", ReadOnly: true,
			}})
			if err != nil {
				t.Fatal(err)
			}
			ws := directDatabaseWorkspaceID
			if _, err := service.OpenDatabaseConnection(t.Context(), ws, profile.ID, "isolated-reader"); err != nil {
				t.Fatal(err)
			}
			rule := ToolRule{ExpiresAt: time.Now().Add(time.Minute)}
			source, err := service.GrantDatabaseToolResource(session, ws, profile.ID, "termferry", schema, rule)
			if err != nil {
				t.Fatal(err)
			}
			peerSchema := schema
			if engine == DatabaseMySQL {
				peerSchema = "comparison"
			}
			target, err := service.GrantDatabaseToolResource(session, ws, profile.ID, "comparison", peerSchema, rule)
			if err != nil {
				t.Fatal(err)
			}

			pool, _, _, err := service.DatabaseSession(ws, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.ExecContext(t.Context(), "INSERT INTO sample VALUES (88)"); err == nil {
				t.Fatal("fixture role can write")
			}
			if engine == DatabaseMySQL {
				tx, err := pool.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err := pinMySQLToolTable(t.Context(), tx, "termferry.sample"); err != nil {
					t.Fatal(err)
				}
				probe, err := admin.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer probe.Close()
				if _, err := probe.ExecContext(t.Context(), "SET SESSION lock_wait_timeout = 1"); err != nil {
					t.Fatal(err)
				}
				_, err = probe.ExecContext(t.Context(), "RENAME TABLE sample TO old_sample, effect_view TO sample")
				if toolDatabaseQueryOutcome(err) != "timed_out" {
					t.Fatalf("concurrent rename was not blocked by the metadata lock: %v", err)
				}
				if _, err := tx.ExecContext(t.Context(), "HANDLER sample CLOSE"); err != nil {
					t.Fatal(err)
				}
				tx.Rollback()
			}
			query := map[string]any{"table": "sample", "columns": []string{"id"}, "limit": 2}
			result := a04Call(t, session, "database.query", source, "", query)
			if result.Status != ToolSucceeded {
				t.Fatal(result.Err)
			}
			var rows DatabaseQueryResult
			diagnosticResultJSON(t, result, &rows)
			if len(rows.Rows) != 2 || !rows.HasMore || !result.Truncated {
				t.Fatalf("row cap: %+v", rows)
			}
			for _, name := range []string{"database.query", "database.explain"} {
				result := a04Call(t, session, name, source, "", toolDatabaseSelect{
					toolDatabaseTable: toolDatabaseTable{Table: "effect_view"}, Columns: []string{"id"}, Limit: 2,
				})
				if result.Status != ToolFailed || result.Err == nil || !strings.Contains(result.Err.Error(), "ordinary local table") {
					t.Fatalf("%s accepted an effectful view: %+v", name, result)
				}
			}

			for _, name := range []string{"database.catalog", "database.structure", "database.explain"} {
				var args any = struct{}{}
				if name == "database.structure" {
					args = map[string]string{"table": "sample"}
				}
				if name == "database.explain" {
					args = query
				}
				if result := a04Call(t, session, name, source, "", args); result.Status != ToolSucceeded {
					t.Fatalf("%s: %v", name, result.Err)
				}
			}
			for _, args := range []string{
				`{"sql":"INSERT INTO sample VALUES (99)"}`,
				`{"table":"sample;SELECT 1","columns":["id"]}`,
				`{"table":"sample","columns":["a04_effect()"]}`,
			} {
				_, err := session.Start(t.Context(), ToolRequest{Name: "database.query", Resource: source, Arguments: json.RawMessage(args)})
				if !errors.Is(err, ErrToolArguments) {
					t.Fatalf("expected rejected query shape: %v", err)
				}
			}

			compareInput := toolDatabaseCompare{SourceTable: "sample", TargetTable: "sample", IncludeRowCounts: true}
			compare := a04Call(t, session, "database.compare", source, target, compareInput)
			if compare.Status != ToolSucceeded {
				t.Fatal(compare.Err)
			}
			var diff struct {
				Direction      string
				Source, Target struct {
					ToolResource
					Engine, Database, Schema string
				}
				Changes   []DatabaseStructureChange
				RowCounts struct {
					Source, Target               int
					SourceHasMore, TargetHasMore bool
					TargetMinusSource            *int
				}
			}
			diagnosticResultJSON(t, compare, &diff)
			if diff.Direction != "source_to_target" || diff.Source.Handle != source || diff.Target.Handle != target ||
				diff.Source.Engine != engine || diff.Target.Engine != engine || diff.Source.Database != "termferry" ||
				diff.Target.Database != "comparison" || diff.Source.Schema != schema || diff.Target.Schema != peerSchema ||
				len(diff.Changes) != 1 || diff.Changes[0].Name != "extra" || diff.Changes[0].Kind != "targetOnly" ||
				diff.RowCounts.Source != 4 || diff.RowCounts.Target != 0 || diff.RowCounts.TargetMinusSource == nil ||
				*diff.RowCounts.TargetMinusSource != -4 || compare.Truncated {
				t.Fatalf("unexpected comparison: %+v", diff)
			}
			values := make([]string, databaseMaxPageSize+1)
			for i := range values {
				values[i] = fmt.Sprintf("(%d)", i)
			}
			if _, err := comparisonDB.ExecContext(t.Context(), "INSERT INTO sample(id) VALUES "+strings.Join(values, ",")); err != nil {
				t.Fatal(err)
			}
			large := a04Call(t, session, "database.query", target, "", map[string]any{"table": "sample", "columns": []string{"id"}, "limit": databaseMaxPageSize})
			diagnosticResultJSON(t, large, &rows)
			if large.Status != ToolSucceeded || !large.Truncated || !rows.HasMore || len(rows.Rows) != databaseMaxPageSize {
				t.Fatalf("large query returned %d rows: %v", len(rows.Rows), large.Err)
			}
			compare = a04Call(t, session, "database.compare", source, target, compareInput)
			diff.RowCounts.TargetMinusSource = nil
			diagnosticResultJSON(t, compare, &diff)
			if compare.Status != ToolSucceeded || !compare.Truncated || !diff.RowCounts.TargetHasMore ||
				diff.RowCounts.Target != databaseMaxPageSize || diff.RowCounts.TargetMinusSource != nil {
				t.Fatalf("inexact comparison: %+v, %v", diff.RowCounts, compare.Err)
			}
			compareInput.SourceTable = "effect_view"
			if result := a04Call(t, session, "database.compare", source, target, compareInput); result.Status != ToolFailed {
				t.Fatal("row comparison accepted effectful view")
			}

			// Lock the table from the administrator connection to exercise actual
			// server and driver deadlines on a permitted query with no timer functions.
			conn, err := admin.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			lock, unlock := "LOCK TABLES sample WRITE", "UNLOCK TABLES"
			if engine == DatabasePostgres {
				lock, unlock = "BEGIN; LOCK TABLE sample IN ACCESS EXCLUSIVE MODE", "ROLLBACK"
			}
			if _, err := conn.ExecContext(t.Context(), lock); err != nil {
				t.Fatal(err)
			}
			defer conn.ExecContext(context.Background(), unlock)
			started := time.Now()
			blocked := diagnosticCall(t, session, "database.query", source, query)
			time.Sleep(1250 * time.Millisecond)
			active := a04Call(t, session, "database.slow_queries", source, "", toolDatabaseSlowQueries{IncludeActive: true})
			var snapshot struct {
				Server struct{ Active []struct{ DurationMS int64 } }
			}
			diagnosticResultJSON(t, active, &snapshot)
			if active.Status != ToolSucceeded || len(snapshot.Server.Active) != 1 || snapshot.Server.Active[0].DurationMS < 1000 {
				t.Fatalf("expected one active lock wait: %+v %v", snapshot, active.Err)
			}
			t.Logf("active server wait: %d ms", snapshot.Server.Active[0].DurationMS)
			other := a04Call(t, session, "database.slow_queries", target, "", toolDatabaseSlowQueries{IncludeActive: true})
			diagnosticResultJSON(t, other, &snapshot)
			if other.Status != ToolSucceeded || len(snapshot.Server.Active) != 0 {
				t.Fatalf("active queries crossed database boundary: %+v %v", snapshot, other.Err)
			}
			limited := <-blocked.Done
			if limited.Status != ToolFailed || toolDatabaseQueryOutcome(limited.Err) != "timed_out" || time.Since(started) > 5*time.Second || time.Since(started) < 1800*time.Millisecond {
				t.Fatalf("timeout: %v %v", time.Since(started), limited.Err)
			}
			t.Logf("row caps: 2 and %d with more rows, lock timeout: %s (%v)", len(rows.Rows), time.Since(started), limited.Err)
			if _, err := conn.ExecContext(t.Context(), unlock); err != nil {
				t.Fatal(err)
			}
			evidence := a04Call(t, session, "database.slow_queries", source, "", struct{}{})
			var timings struct{ Observations []toolDatabaseObservation }
			diagnosticResultJSON(t, evidence, &timings)
			if len(timings.Observations) != 3 || timings.Observations[0].DurationMS < 1800 ||
				timings.Observations[0].Outcome != "timed_out" || timings.Observations[0].Table != "sample" ||
				timings.Observations[0].RowLimit != 2 || strings.Join(timings.Observations[0].Columns, ",") != "id" {
				t.Fatalf("slow query evidence: %+v", timings)
			}
			var count int
			if err := admin.QueryRow("SELECT COUNT(*) FROM sample").Scan(&count); err != nil || count != 4 {
				t.Fatalf("side effect: %d, %v", count, err)
			}
			if err := service.CloseDatabaseConnection(ws, profile.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Start(t.Context(), ToolRequest{Name: "database.catalog", Resource: source, Arguments: json.RawMessage("{}")}); !errors.Is(err, ErrToolDenied) {
				t.Fatalf("closed DB grant remained live: %v", err)
			}
		})
	}
}

func TestA04DatabaseToolRejectsUnsupportedEngine(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	session, err := svc.OpenAgentToolSession("unsupported-engine")
	if err != nil {
		t.Fatal(err)
	}
	workspace := &svc.directDatabaseWorkspace
	if _, err := workspace.databaseContext(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	workspace.database.sessions["sqlite"] = &databaseSession{
		profile: DatabaseProfile{ID: "sqlite", Engine: DatabaseSQLite, ReadOnly: true},
		ctx:     ctx, cancel: cancel,
	}
	_, err = svc.GrantDatabaseToolResource(session, directDatabaseWorkspaceID, "sqlite", "main", "main", ToolRule{ExpiresAt: time.Now().Add(time.Minute)})
	if !errors.Is(err, errToolDatabaseUnsupported) {
		t.Fatalf("unsupported engine: %v", err)
	}
	resources, err := session.ListResources()
	if err != nil || len(resources) != 0 {
		t.Fatalf("unsupported grant became visible: %v %v", resources, err)
	}
}
