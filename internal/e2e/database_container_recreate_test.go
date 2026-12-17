package e2e

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseWorkspaceContainerRecreation(t *testing.T) {
	composeFile := os.Getenv("TERMFERRY_DATABASE_E2E_COMPOSE_FILE")
	project := os.Getenv("TERMFERRY_DATABASE_E2E_COMPOSE_PROJECT")
	if composeFile == "" || !strings.HasPrefix(project, "termferry-db-fixture-") {
		t.Skip("run tests/fixtures/database/run.sh with its isolated Compose project")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	compose := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(ctx, "docker", append([]string{"compose", "-f", composeFile, "-p", project}, args...)...)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("Docker Compose %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	originalID := compose("ps", "-q", "postgres-docker")
	password := os.Getenv("TERMFERRY_DATABASE_E2E_POSTGRES_PASSWORD")
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
		Name: "Track Compose service", Engine: service.DatabasePostgres, Transport: "docker",
		ContainerID: originalID, ComposeProject: project, ComposeService: "postgres-docker",
		Username: "termferry", Database: "termferry",
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkConnection := func() {
		t.Helper()
		if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, password); err != nil {
			t.Fatal(err)
		}
		if err := svc.CloseDatabaseConnection(ws.WorkspaceID, profile.ID); err != nil {
			t.Fatal(err)
		}
	}
	checkConnection()
	compose("up", "-d", "--force-recreate", "--wait", "--wait-timeout", "60", "postgres-docker")
	if current := compose("ps", "-q", "postgres-docker"); originalID == "" || current == "" || current == originalID {
		t.Fatalf("container was not replaced: original %q, current %q", originalID, current)
	}
	checkConnection()
}
