package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseWorkspaceComparison(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	source := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	target, err := svc.OpenWorkspaceSession(source.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(target.WorkspaceID) })

	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			profileInput := service.DatabaseConnectionInput{
				Profile:  service.DatabaseProfile{Name: "Comparison " + engine, Engine: engine, Transport: "tcp", Host: "127.0.0.1", Username: "termferry", Database: "termferry"},
				Password: os.Getenv("TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_PASSWORD"),
			}
			profile, err := svc.SaveDatabaseProfile(source.WorkspaceID, profileInput)
			if err != nil {
				t.Fatal(err)
			}
			for _, workspace := range []*service.WorkspaceInfo{source, target} {
				if _, err := svc.OpenDatabaseConnection(ctx, workspace.WorkspaceID, profile.ID, profileInput.Password); err != nil {
					t.Fatal(err)
				}
			}
			pool, _, _, err := svc.DatabaseSession(source.WorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			columnType := "VARCHAR(10)"
			schema := "termferry"
			if engine == service.DatabaseMySQL {
				columnType += " COLLATE utf8mb4_0900_ai_ci"
			} else {
				schema = "public"
			}
			from := service.DatabaseCompareEndpoint{WorkspaceID: source.WorkspaceID, ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_cmp_from"}
			to := service.DatabaseCompareEndpoint{WorkspaceID: target.WorkspaceID, ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_cmp_to"}
			left, right := schema+"."+from.Table, schema+"."+to.Table
			for _, q := range []string{
				"CREATE TABLE " + left + " (segment INT, id " + columnType + ", payload VARCHAR(20), amount DECIMAL(8,2) DEFAULT 0, CONSTRAINT tf_cmp_check CHECK (amount >= 0))",
				"CREATE TABLE " + right + " (segment INT, id " + columnType + ", payload VARCHAR(30), added VARCHAR(10))",
				"CREATE INDEX tf_cmp_index ON " + left + " (payload)",
				"INSERT INTO " + left + " (segment, id, payload) VALUES (1,'a','same'),(1,'b','left'),(1,'d','old'),(1,'k','v1'),(1,'k','v2'),(2,NULL,'blank'),(1,'m',NULL),(2,'b','same')",
				"INSERT INTO " + right + " (segment, id, payload) VALUES (1,'a','same'),(1,'c','right'),(1,'d','new'),(1,'k','v1'),(2,NULL,'blank'),(1,'m',''),(2,'b','same')",
			} {
				if _, err := pool.ExecContext(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			if engine == service.DatabaseMySQL {
				for _, q := range []string{
					"INSERT INTO " + left + " (segment, id, payload) VALUES (3,'alpha','case')",
					"INSERT INTO " + right + " (segment, id, payload) VALUES (3,'Alpha','case')",
				} {
					if _, err := pool.ExecContext(ctx, q); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := pool.ExecContext(ctx, "ALTER TABLE "+left+" ADD COLUMN can_deploy INTEGER NULL"); err != nil {
				t.Fatal(err)
			}
			structure, err := svc.CompareDatabaseStructure(ctx, service.DatabaseStructureCompareInput{Source: from, Target: to})
			if err != nil || len(structure.Tables) != 1 || structure.Tables[0].Kind != "changed" {
				t.Fatalf("structure: %+v / %v", structure, err)
			}
			changes := structure.Tables[0].Changes
			for _, want := range []struct{ kind, object, name string }{
				{"changed", "column", "payload"}, {"sourceOnly", "column", "amount"}, {"targetOnly", "column", "added"},
				{"sourceOnly", "index", "tf_cmp_index"}, {"sourceOnly", "constraint", "CHECK tf_cmp_check"},
			} {
				if !slices.ContainsFunc(changes, func(got service.DatabaseStructureChange) bool {
					return got.Kind == want.kind && got.Object == want.object && got.Name == want.name
				}) {
					t.Fatalf("missing structural difference %+v in %+v", want, changes)
				}
			}
			if !slices.ContainsFunc(changes, func(change service.DatabaseStructureChange) bool {
				return change.Name == "can_deploy" && strings.Contains(change.SQL, "ALTER TABLE") &&
					strings.Contains(change.SQL, to.Table)
			}) {
				t.Fatalf("missing deployment SQL for compatible column: %+v", changes)
			}
			if slices.ContainsFunc(changes, func(change service.DatabaseStructureChange) bool {
				return change.Name == "amount" && change.SQL != ""
			}) {
				t.Fatalf("column with a default should not be in the deployment SQL: %+v", changes)
			}

			if engine == service.DatabasePostgres {
				for _, statement := range []string{
					"CREATE VIEW public.tf_cmp_view_left AS SELECT 1 AS value",
					"CREATE VIEW public.tf_cmp_view_right AS SELECT 2 AS value",
				} {
					if _, err := pool.ExecContext(ctx, statement); err != nil {
						t.Fatal(err)
					}
				}
				viewFrom, viewTo := from, to
				viewFrom.Table, viewTo.Table = "tf_cmp_view_left", "tf_cmp_view_right"
				views, err := svc.CompareDatabaseStructure(ctx, service.DatabaseStructureCompareInput{Source: viewFrom, Target: viewTo})
				if err != nil || len(views.Tables) != 1 || views.Tables[0].Kind != "changed" ||
					len(views.Tables[0].Changes) != 1 || !strings.Contains(views.Tables[0].Changes[0].Source, "SELECT 1") ||
					!strings.Contains(views.Tables[0].Changes[0].Target, "SELECT 2") {
					t.Fatalf("view definitions must compare their SQL: %+v / %v", views.Tables, err)
				}
			}

			input := service.DatabaseDataCompareInput{Source: from, Target: to, Limit: 2, KeyColumns: []service.DatabaseCompareMapping{
				{Source: "segment", Target: "segment"}, {Source: "id", Target: "id"},
			}}
			result, err := svc.CompareDatabaseData(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			want := service.DatabaseDataDiffSummary{SourceOnly: 1, TargetOnly: 1, Changed: 2, Equal: 2, DuplicateKey: 1, NullKey: 1}
			if engine == service.DatabaseMySQL {
				want.CollationConflict = 1
			}
			if result.Summary != want || len(result.Differences) != 2 || !result.HasMore || result.Consistency != "independentRepeatableRead" || result.ComparisonMode != "full" {
				t.Fatalf("data diff page 1: %+v (expected %+v)", result, want)
			}
			input.Offset = 2
			input.Limit = 20
			result, err = svc.CompareDatabaseData(ctx, input)
			if err != nil || len(result.Differences) != int(4+want.CollationConflict) || result.HasMore || result.Summary != want {
				t.Fatalf("data diff page 2: %+v / %v", result, err)
			}
			if !slices.ContainsFunc(result.Differences, func(diff service.DatabaseRowDifference) bool {
				return diff.Kind == "duplicateKey" && diff.SourceCount == 2
			}) {
				t.Fatalf("duplicate key group missing: %+v", result.Differences)
			}
			if !slices.ContainsFunc(result.Differences, func(diff service.DatabaseRowDifference) bool { return diff.Kind == "nullKey" && diff.Key[1] == nil }) {
				t.Fatalf("NULL key group missing: %+v", result.Differences)
			}
			input.Offset = 0
			input.Filter = &service.DatabaseCompareFilter{Source: "segment", Target: "segment", Value: "2"}
			result, err = svc.CompareDatabaseData(ctx, input)
			if err != nil || result.Summary != (service.DatabaseDataDiffSummary{Equal: 1, NullKey: 1}) {
				t.Fatalf("filtered comparison: %+v / %v", result, err)
			}
			if engine == service.DatabaseMySQL {
				if _, err := pool.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s MODIFY id VARCHAR(10) COLLATE utf8mb4_bin", right)); err != nil {
					t.Fatal(err)
				}
				result, err = svc.CompareDatabaseData(ctx, input)
				if err != nil || result.ComparisonMode != "blockedByCollation" || len(result.Warnings) == 0 {
					t.Fatalf("incompatible collation: %+v / %v", result, err)
				}
			}
			canceled, stop := context.WithCancel(ctx)
			stop()
			if _, err := svc.CompareDatabaseData(canceled, input); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled comparison: %v", err)
			}
			testLargeDatabaseComparison(t, ctx, svc, from, to, engine)
		})
	}
}

func testLargeDatabaseComparison(t *testing.T, ctx context.Context, svc *service.Service, from, to service.DatabaseCompareEndpoint, engine string) {
	t.Helper()
	pool, _, _, err := svc.DatabaseSession(from.WorkspaceID, from.ConnectionID, from.Database)
	if err != nil {
		t.Fatal(err)
	}
	from.Table, to.Table = "tf_cmp_many_source", "tf_cmp_many_target"
	source, target := from.Schema+"."+from.Table, to.Schema+"."+to.Table
	const rows = 20000
	for _, table := range []string{source, target} {
		if _, err := pool.ExecContext(ctx, "CREATE TABLE "+table+" (id INTEGER PRIMARY KEY, payload VARCHAR(300) NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		query := fmt.Sprintf("INSERT INTO %s SELECT n, repeat('x', 256) FROM generate_series(1, %d) AS n", table, rows)
		if engine == service.DatabaseMySQL {
			query = fmt.Sprintf(`INSERT INTO %s (id,payload) WITH RECURSIVE digits(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM digits WHERE n<9)
				SELECT 1+a.n+10*b.n+100*c.n+1000*d.n+10000*e.n, REPEAT('x',256)
				FROM digits a CROSS JOIN digits b CROSS JOIN digits c CROSS JOIN digits d CROSS JOIN digits e WHERE e.n<%d`, table, rows/10000)
		}
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET payload='different' WHERE id IN (2, %d)", target, rows)); err != nil {
		t.Fatal(err)
	}
	result, err := svc.CompareDatabaseData(ctx, service.DatabaseDataCompareInput{Source: from, Target: to, Limit: 1})
	if err != nil || result.SourceRows != rows || result.TargetRows != rows || result.Summary.Changed != 2 ||
		result.Summary.Equal != rows-2 || len(result.Differences) != 1 || !result.HasMore {
		t.Fatalf("large paginated comparison: %+v / %v", result, err)
	}
}
