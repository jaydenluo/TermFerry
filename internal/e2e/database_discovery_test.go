package e2e

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseDiscoveryOverSSH(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	result, err := svc.DiscoverDatabases(ctx, ws.WorkspaceID)
	if err != nil || len(result.Warnings) > 0 {
		t.Fatalf("discovery: %v, warnings: %v", err, result.Warnings)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		prefix := "TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_"
		password := os.Getenv(prefix + "PASSWORD")
		if password != "" && strings.Contains(string(encoded), password) {
			t.Fatal("discovery exposed a password")
		}
		var docker, tcp bool
		for _, candidate := range result.Candidates {
			profile := candidate.Profile
			if profile.Engine != engine {
				continue
			}
			if profile.Transport == "tcp" && profile.Host == "127.0.0.1" {
				tcp = true
			}
			if profile.Transport != "docker" || profile.ContainerID != os.Getenv(prefix+"DOCKER_ID") {
				continue
			}
			docker = true
			if candidate.Address == "" || candidate.PortSuggested || profile.Username != "termferry" || profile.Database != "termferry" {
				t.Errorf("%s candidate has incomplete endpoint details: %+v", engine, candidate)
			}
			info, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, service.DatabaseConnectionInput{Profile: profile, Password: password})
			if err != nil || info.Version == "" {
				t.Errorf("test the discovered %s: %+v, %v", engine, info, err)
			}
		}
		if !docker || !tcp {
			t.Errorf("%s discovery missed fixtures: Docker=%v, loopback=%v", engine, docker, tcp)
		}
	}
}
