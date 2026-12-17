package service

import (
	"context"
	"os"
	"strconv"
	"testing"
)

func TestDatabaseDirectConnection(t *testing.T) {
	for _, engine := range []string{DatabaseMySQL, DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			port, err := strconv.Atoi(os.Getenv("TERMFERRY_TEST_DIRECT_" + engine))
			if err != nil {
				t.Skip("set the loopback test database port")
			}
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close() })
			ctx := context.Background()
			input := DatabaseConnectionInput{
				Profile: DatabaseProfile{
					Name: "Direct test", Engine: engine, Transport: "direct", Host: "127.0.0.1",
					Port: port, Username: "termferry", Database: "termferry",
				},
				Password: "termferry-fixture-only", RememberPassword: true,
			}
			if _, err := svc.TestDatabaseConnection(ctx, directDatabaseWorkspaceID, input); err != nil {
				t.Fatal(err)
			}
			profile, err := svc.CreateDatabaseProfile("", input)
			if err != nil || !profile.HasPassword || profile.ServerID != "" {
				t.Fatalf("save direct connection: %+v, %v", profile, err)
			}
			info, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, "")
			if err != nil || info.Version == "" {
				t.Fatalf("connect using saved password: %+v, %v", info, err)
			}
			catalog, err := svc.ListDatabaseCatalog(ctx, directDatabaseWorkspaceID, DatabaseCatalogInput{ConnectionID: profile.ID})
			if err != nil || catalog.Database != "termferry" {
				t.Fatalf("browse direct connection: %+v, %v", catalog, err)
			}
			result, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, SQL: "SELECT 42"})
			if err != nil || len(result.Rows) != 1 {
				t.Fatalf("query direct connection: %+v, %v", result, err)
			}
		})
	}
}
