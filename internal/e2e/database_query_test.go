package e2e

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseWorkspaceReadQueries(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	workspace := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	other, err := svc.OpenWorkspaceSession(workspace.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(other.WorkspaceID) })
	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			password := os.Getenv("TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_PASSWORD")
			profile, err := svc.SaveDatabaseProfile(workspace.WorkspaceID, service.DatabaseConnectionInput{
				Profile: service.DatabaseProfile{
					Name: "Query workspace", Engine: engine, Transport: "tcp", Host: "127.0.0.1", Username: "termferry", Database: "termferry",
				},
				Password: password,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, workspace.WorkspaceID, profile.ID, password); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.CloseDatabaseConnection(workspace.WorkspaceID, profile.ID) })
			pool, _, _, err := svc.DatabaseSession(workspace.WorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			schema := "termferry"
			readOnlyMutation := `WITH fixture AS (SELECT 1 AS id) DELETE FROM termferry.tf_e2e_query WHERE id IN (SELECT id FROM fixture)`
			sleep := "SELECT SLEEP(5)"
			if engine == service.DatabasePostgres {
				schema = "public"
				readOnlyMutation = `WITH fixture AS (DELETE FROM public.tf_e2e_query RETURNING id) SELECT id FROM fixture`
				sleep = "SELECT pg_sleep(5)"
			}
			table := schema + ".tf_e2e_query"
			for _, statement := range []string{
				"CREATE TABLE " + table + " (id INTEGER PRIMARY KEY, name VARCHAR(20))",
				"INSERT INTO " + table + " (id, name) VALUES (3, 'z'), (2, 'a'), (1, 'a')",
			} {
				if _, err := pool.ExecContext(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			input := service.DatabaseCatalogInput{ConnectionID: profile.ID, Database: "termferry", Schema: schema}
			catalog, err := svc.ListDatabaseCatalog(ctx, workspace.WorkspaceID, input)
			if err != nil || !slices.Contains(catalog.Tables, service.DatabaseCatalogTable{Schema: schema, Name: "tf_e2e_query", Kind: "BASE TABLE"}) {
				t.Fatalf("catalog through SSH: %+v, %v", catalog, err)
			}
			if _, err := svc.ListDatabaseCatalog(ctx, other.WorkspaceID, input); err == nil {
				t.Fatal("a database profile is visible from a different SSH workspace")
			}
			result, err := svc.PreviewDatabaseTable(ctx, workspace.WorkspaceID, service.DatabasePreviewInput{
				ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_e2e_query", Limit: 1,
				SortColumn: "name", FilterColumn: "name", FilterValue: "a",
			})
			if err != nil || len(result.Rows) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != "1" || !result.HasMore || result.UnstableOrder {
				t.Fatalf("preview through SSH: %+v, %v", result, err)
			}
			multi, err := svc.PreviewDatabaseTable(ctx, workspace.WorkspaceID, service.DatabasePreviewInput{
				ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_e2e_query", Limit: 1,
				Filters: []service.DatabasePreviewFilter{{Column: "name", Value: "a"}, {Column: "id", Value: "2"}},
				Sorts:   []service.DatabasePreviewSort{{Column: "name"}, {Column: "id", Descending: true}},
			})
			if err != nil || len(multi.Rows) != 1 || multi.Rows[0][0] == nil || *multi.Rows[0][0] != "2" || multi.HasMore || multi.UnstableOrder {
				t.Fatalf("multiple filters and sort columns through SSH: %+v, %v", multi, err)
			}

			query := service.DatabaseQueryInput{ConnectionID: profile.ID, Database: "termferry", SQL: readOnlyMutation}
			if _, err := svc.RunDatabaseQuery(ctx, workspace.WorkspaceID, query); err == nil {
				t.Fatal("database allowed writing in the SQL panel")
			}
			query.SQL = sleep
			queryCtx, cancelQuery := context.WithTimeout(ctx, 120*time.Millisecond)
			_, err = svc.RunDatabaseQuery(queryCtx, workspace.WorkspaceID, query)
			cancelQuery()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancel SQL through SSH: %v", err)
			}
			query.SQL = "SELECT COUNT(*) FROM " + table
			result, err = svc.RunDatabaseQuery(ctx, workspace.WorkspaceID, query)
			if err != nil || len(result.Rows) != 1 || result.Rows[0][0] == nil || *result.Rows[0][0] != "3" {
				t.Fatalf("read after refused write and cancellation through SSH: %+v, %v", result, err)
			}
		})
	}
}
