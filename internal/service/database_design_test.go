package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDatabaseDesignIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("enable -cell-edit-local to start isolated databases")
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
			schema, username, password := "public", "termferry", ""
			if engine == DatabaseMySQL {
				schema, username, password = "termferry", "root", "fixture-local-only"
			}
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "DDL fixture", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: username, Database: "termferry"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, password); err != nil {
				t.Fatal(err)
			}
			db, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			exec := func(sql string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, sql); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			exec("CREATE TABLE design_demo (id INTEGER PRIMARY KEY, segment INTEGER NOT NULL, name VARCHAR(30))")
			exec("INSERT INTO design_demo VALUES (1, 10, 'long value'), (2, 10, 'short')")
			target := DatabaseTableInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "design_demo"}
			preview := func(changes ...DatabaseDesignChange) (DatabaseDesignInput, DatabaseDesignResult) {
				t.Helper()
				input := DatabaseDesignInput{DatabaseTableInput: target, Changes: changes}
				result, err := svc.PreviewDatabaseDesign(ctx, directDatabaseWorkspaceID, input)
				if err != nil {
					t.Fatal(err)
				}
				input.Token = result.Token
				return input, result
			}
			apply := func(input DatabaseDesignInput) DatabaseDesignResult {
				t.Helper()
				result, err := svc.ApplyDatabaseDesign(ctx, directDatabaseWorkspaceID, input)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			_, risk := preview(DatabaseDesignChange{Kind: "editColumn", Name: "name", Type: "varchar(3)", Nullable: true}, DatabaseDesignChange{Kind: "addIndex", Name: "duplicate_test", Columns: []string{"segment"}, Unique: true})
			if len(risk.Blockers) != 2 {
				t.Fatalf("expected truncation and duplicate blockers: %+v", risk)
			}
			value := "new"
			input, plan := preview(DatabaseDesignChange{Kind: "addColumn", Name: "tag", Type: "varchar(20)", Nullable: false, Default: &value},
				DatabaseDesignChange{Kind: "editColumn", Name: "name", Type: "varchar(50)", Nullable: true},
				DatabaseDesignChange{Kind: "addIndex", Name: "design_compound", Columns: []string{"segment", "name"}},
				DatabaseDesignChange{Kind: "primary", Columns: []string{"segment", "id"}})
			if len(plan.Steps) != 4 || len(plan.Blockers) != 0 || plan.Steps[1].Before == "" || plan.Steps[1].After == "" {
				t.Fatalf("preview: %+v", plan)
			}
			actual := apply(input)
			for _, step := range actual.Steps {
				if step.Status != "committed" {
					t.Fatalf("step failed: %+v", actual)
				}
			}
			if actual.Actual == nil || !slices.ContainsFunc(actual.Actual.Columns, func(c DatabaseColumn) bool { return c.Name == "tag" && !c.Nullable && c.Default != nil }) ||
				!slices.ContainsFunc(actual.Actual.Columns, func(c DatabaseColumn) bool { return c.Name == "name" && strings.Contains(c.Type, "50") }) ||
				!slices.ContainsFunc(actual.Actual.Indexes, func(i DatabaseIndex) bool { return i.Primary && slices.Equal(i.Columns, []string{"segment", "id"}) }) ||
				!slices.ContainsFunc(actual.Actual.Indexes, func(i DatabaseIndex) bool {
					return i.Name == "design_compound" && slices.Equal(i.Columns, []string{"segment", "name"})
				}) {
				t.Fatalf("actual: %+v", actual.Actual)
			}
			exec("CREATE TABLE design_child (child_id INTEGER PRIMARY KEY, segment INTEGER NOT NULL, id INTEGER NOT NULL, CONSTRAINT fk_design FOREIGN KEY(segment,id) REFERENCES design_demo(segment,id))")
			stale, _ := preview(DatabaseDesignChange{Kind: "addColumn", Name: "stale", Type: "integer", Nullable: true})
			exec("ALTER TABLE design_demo ADD COLUMN external_change INTEGER")
			if _, err := svc.ApplyDatabaseDesign(ctx, directDatabaseWorkspaceID, stale); err == nil {
				t.Fatal("accepted stale preview")
			}
			failure, plan := preview(DatabaseDesignChange{Kind: "addColumn", Name: "committed_before_failure", Type: "integer", Nullable: true},
				DatabaseDesignChange{Kind: "primary", Columns: []string{"id"}},
				DatabaseDesignChange{Kind: "addColumn", Name: "remaining_step", Type: "integer", Nullable: true})
			if len(plan.Dependencies) == 0 {
				t.Fatal("incoming foreign key not identified")
			}
			actual = apply(failure)
			if actual.Actual == nil || actual.Steps[0].Status != "committed" || actual.Steps[1].Status != "failed" || actual.Steps[2].Status != "pending" ||
				!slices.ContainsFunc(actual.Actual.Columns, func(c DatabaseColumn) bool { return c.Name == "committed_before_failure" }) ||
				slices.ContainsFunc(actual.Actual.Columns, func(c DatabaseColumn) bool { return c.Name == "remaining_step" }) {
				t.Fatalf("partial recovery: %+v", actual)
			}
			t.Logf("verified add/edit/compound index/primary, risk checks, stale preview, failure after committed step: %s", actual.Steps[1].Error)
		})
	}
}
