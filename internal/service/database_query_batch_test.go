package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

var editorPlanUI = flag.String("editor-plan-ui", "", "NODE_PATH for rendering actual database plans in the frontend test")

func TestDatabaseEditorStatementSplitting(t *testing.T) {
	for _, tc := range []struct {
		engine, mode, source string
		count                int
	}{
		{DatabasePostgres, "", `SELECT 'a;''b'; /* x; /* y; */ */ SELECT $tag$c;d$tag$; -- ;`, 2},
		{DatabasePostgres, "", `SELECT E'a\';b'; SELECT 2`, 2},
		{DatabaseMySQL, "", "SELECT 'a\\';b'; # ;\nSELECT `a;b`; -- ;", 2},
		{DatabaseMySQL, "NO_BACKSLASH_ESCAPES", `SELECT 'a\'; SELECT 2`, 2},
		{DatabaseSQLite, "", `SELECT [a;b]; /* ; */ SELECT 'c;d'`, 2},
	} {
		if got := splitDatabaseSQL(tc.source, tc.engine, tc.mode, false); len(got) != tc.count {
			t.Errorf("%s: %q -> %+v", tc.engine, tc.source, got)
		}
	}
	if databaseEditorByteOffset("a😀b", 2) != -1 || databaseEditorByteOffset("a😀b", 3) != 5 {
		t.Fatal("incorrect Unicode editor offset")
	}
}

func TestDatabaseEditorQueryIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local to start isolated PostgreSQL and MySQL servers")
	}
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			ctx := context.Background()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			user := "root"
			if engine == DatabasePostgres {
				user = "termferry"
			}
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
				Name: engine, Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: "termferry",
			}, Password: "fixture-local-only", RememberPassword: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			execDatabaseFixture(t, ctx, pool, "CREATE TABLE plan_fixture (id INTEGER PRIMARY KEY, value INTEGER)")
			execDatabaseFixture(t, ctx, pool, "INSERT INTO plan_fixture VALUES (1, 7), (2, 9)")
			query := func(ctx context.Context, sql string, from, to int, explain bool) (DatabaseQueryResult, error) {
				return svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, SQL: sql,
					Editor: true, From: from, To: to, Explain: explain, Limit: 1})
			}
			prefix := "SELECT '😀 outside';\n"
			selected := "/* ; ignored */ SELECT 'a;b';\nSELECT id FROM plan_fixture ORDER BY id; SELECT 42"
			if engine == DatabasePostgres {
				selected = strings.Replace(selected, "'a;b'", "$tag$a;b$tag$", 1)
			}
			source := prefix + selected + "; DROP TABLE plan_fixture"
			from, to := len(utf16.Encode([]rune(prefix))), len(utf16.Encode([]rune(prefix+selected)))
			result, err := query(ctx, source, from, to, false)
			if err != nil || len(result.Results) != 3 {
				t.Fatalf("selection: %+v / %v", result, err)
			}
			for i, want := range []string{"a;b", "1", "42"} {
				entry := result.Results[i]
				if entry.Error != "" || len(entry.Result.Rows) != 1 || *entry.Result.Rows[0][0] != want {
					t.Fatalf("result %d: %+v", i, entry)
				}
			}
			if !result.Results[1].Result.HasMore {
				t.Fatal("missing row limit indicator")
			}
			result, err = query(ctx, source, from+5, from+5, false)
			if err != nil || len(result.Results) != 1 || *result.Results[0].Result.Rows[0][0] != "a;b" {
				t.Fatalf("current statement: %+v / %v", result, err)
			}
			bad := "SELECT 1;\nSELECT missing_column FROM plan_fixture; SELECT 2"
			result, err = query(ctx, bad, 0, len(bad), false)
			if err != nil || len(result.Results) != 2 || result.Results[1].Error == "" || result.Results[1].ErrorLine != 2 {
				t.Fatalf("partial error: %+v / %v", result, err)
			}
			for _, statement := range []string{"SELECT * FROM plan_fixture WHERE id=1", "UPDATE plan_fixture SET value=0 WHERE id=1"} {
				result, err = query(ctx, statement, 0, 0, true)
				if err != nil || len(result.Results) != 1 {
					t.Fatalf("explain: %+v / %v", result, err)
				}
				if result.Results[0].Error != "" {
					t.Fatalf("explain: %+v", result.Results[0])
				}
				raw := *result.Results[0].Result.Rows[0][0]
				if *editorPlanUI != "" {
					payload, err := json.Marshal(map[string]any{"engine": engine, "statement": statement, "result": result.Results[0].Result})
					if err != nil {
						t.Fatal(err)
					}
					command := exec.Command("node", "../../frontend/tests/database-explain-plan.cjs")
					command.Env = append(os.Environ(), "NODE_PATH="+*editorPlanUI)
					command.Stdin = bytes.NewReader(payload)
					output, err := command.CombinedOutput()
					if err != nil {
						t.Fatalf("plan UI: %v\n%s", err, output)
					}
					t.Log(string(output))
				}
				if !json.Valid([]byte(raw)) {
					t.Fatalf("invalid raw plan: %s", raw)
				}
				if engine == DatabasePostgres && (!strings.Contains(raw, `"Index Name": "plan_fixture_pkey"`) || !strings.Contains(raw, `"Plan Rows"`) || !strings.Contains(raw, `"Node Type"`)) ||
					engine == DatabaseMySQL && (!strings.Contains(raw, `"key": "PRIMARY"`) || !strings.Contains(raw, `"rows_examined_per_scan"`) || !strings.Contains(raw, `"access_type"`)) {
					t.Fatalf("missing index/access/rows: %s", raw)
				}
			}
			for _, statement := range []string{
				"INSERT INTO plan_fixture VALUES (3, 0)",
				"/* plan only */ WITH target AS (SELECT 1 AS id) UPDATE plan_fixture SET value=0 WHERE id IN (SELECT id FROM target)",
				"WITH target AS (SELECT 2 AS id) DELETE FROM plan_fixture WHERE id IN (SELECT id FROM target)",
			} {
				result, err = query(ctx, statement, 0, 0, true)
				if err != nil || len(result.Results) != 1 || result.Results[0].Error != "" || len(result.Results[0].Result.Rows) != 1 || !json.Valid([]byte(*result.Results[0].Result.Rows[0][0])) {
					t.Fatalf("DML plan %q: %+v / %v", statement, result, err)
				}
			}
			for _, statement := range []string{"INSERT INTO plan_fixture VALUES (3, 0)", "WITH target AS (SELECT 1 AS id) UPDATE plan_fixture SET value=0 WHERE id IN (SELECT id FROM target)"} {
				result, err = query(ctx, statement, 0, 0, false)
				if err != nil || len(result.Results) != 1 || result.Results[0].Error == "" {
					t.Fatalf("ordinary query allowed DML %q: %+v / %v", statement, result, err)
				}
			}
			if engine == DatabaseMySQL {
				for _, statement := range []string{"SELECT 1 INTO OUTFILE 'preview.txt'", "SELECT 1 /*!80000 + 2 */"} {
					result, err = query(ctx, statement, 0, 0, true)
					if err != nil || len(result.Results) != 1 || result.Results[0].Error == "" {
						t.Fatalf("unsafe MySQL plan accepted %q: %+v / %v", statement, result, err)
					}
				}
			}
			var count, total int
			if err := pool.QueryRowContext(ctx, "SELECT COUNT(*), SUM(value) FROM plan_fixture").Scan(&count, &total); err != nil || count != 2 || total != 16 {
				t.Fatalf("EXPLAIN changed fixture data: count=%d total=%d / %v", count, total, err)
			}
			sleep := "SELECT SLEEP(5)"
			if engine == DatabasePostgres {
				sleep = "SELECT pg_sleep(5)"
			}
			pending, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
			_, err = query(pending, sleep, 0, 0, false)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancellation: %v", err)
			}
			result, err = query(ctx, "SELECT value FROM plan_fixture WHERE id=1", 0, 0, false)
			if err != nil || len(result.Results) != 1 || result.Results[0].Error != "" || *result.Results[0].Result.Rows[0][0] != "7" {
				t.Fatalf("after cancellation and explain: %+v / %v", result, err)
			}
		})
	}
}
