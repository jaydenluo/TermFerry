package e2e

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/model"
	"termferry/internal/service"
)

func openDatabaseFixture(t *testing.T, svc *service.Service, key string) *service.WorkspaceInfo {
	t.Helper()
	host := os.Getenv("TERMFERRY_DATABASE_E2E_SSH_HOST")
	if host == "" {
		t.Skip("run tests/fixtures/database/run.sh to enable the isolated database fixtures")
	}
	port, err := strconv.Atoi(os.Getenv("TERMFERRY_DATABASE_E2E_SSH_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := svc.AddServer(service.ServerInput{
		Alias: t.Name(), Host: host, Port: port, User: os.Getenv("TERMFERRY_DATABASE_E2E_SSH_USER"),
		Connection: &model.ConnectionSettings{AuthMode: "key", PrivateKeyPath: key},
	})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := svc.OpenWorkspaceSession(server.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(workspace.WorkspaceID) })
	return workspace
}

func TestDatabaseRememberPasswordOnReconnect(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_SSH_HOST") == "" {
		t.Skip("run tests/fixtures/database/run.sh to enable the isolated database fixtures")
	}
	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx := context.Background()
	port, err := strconv.Atoi(os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_TCP_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{Name: "previously unsaved", Engine: service.DatabaseMySQL, Transport: "tcp",
			Host: "127.0.0.1", Port: port, Username: "termferry", Database: "termferry"},
	})
	if err != nil || profile.HasPassword {
		t.Fatalf("create a profile without credentials: %v", err)
	}
	if _, err := svc.OpenDatabaseConnectionAndRemember(ctx, ws.WorkspaceID, profile.ID, "wrong-test-password"); err == nil {
		t.Fatal("database accepted the wrong password")
	}
	if value, err := svc.GetSavedDatabasePassword(ws.WorkspaceID, profile.ID); err != nil || value != "" {
		t.Fatalf("wrong password should not create a local credential: %v", err)
	}
	password := os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_PASSWORD")
	info, err := svc.OpenDatabaseConnectionAndRemember(ctx, ws.WorkspaceID, profile.ID, password)
	if err != nil || !info.HasPassword {
		t.Fatalf("connect and remember: %v", err)
	}
	if value, err := svc.GetSavedDatabasePassword(ws.WorkspaceID, profile.ID); err != nil || value != password {
		t.Fatal("the authenticated password was not saved locally")
	}
	if _, err := svc.OpenDatabaseConnectionAndRemember(ctx, ws.WorkspaceID, profile.ID, "wrong-test-password"); err == nil {
		t.Fatal("database accepted an invalid replacement password")
	}
	if value, err := svc.GetSavedDatabasePassword(ws.WorkspaceID, profile.ID); err != nil || value != password {
		t.Fatal("the invalid password replaced the saved credential")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	next, err := restarted.OpenWorkspaceSession(ws.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err = restarted.OpenDatabaseConnection(ctx, next.WorkspaceID, profile.ID, "")
	if err != nil || !info.HasPassword || info.Version == "" {
		t.Fatalf("reopen after service restart using only the saved credential: %v", err)
	}
}

func TestDatabaseWorkspaceTransports(t *testing.T) {
	testDatabaseTransports(t, false)
}

func TestDatabaseIndependentTunnel(t *testing.T) {
	testDatabaseTransports(t, true)
}

func testDatabaseTransports(t *testing.T, independent bool) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	if independent {
		if err := svc.CloseWorkspace(ws.WorkspaceID); err != nil {
			t.Fatal(err)
		}
		ws, err = svc.OpenDatabaseTunnel(ws.ServerID, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ListRemoteDir(ws.WorkspaceID, "/"); err == nil {
			t.Fatal("database tunnel exposed SFTP")
		}
		if svc.GetContainerWorkspaceID(ws.ServerID) != "" {
			t.Fatal("tunnel became a shell workspace")
		}
		if _, err := svc.DiscoverDatabases(context.Background(), ws.WorkspaceID); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			prefix := "TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_"
			port, err := strconv.Atoi(os.Getenv(prefix + "TCP_PORT"))
			if err != nil {
				t.Fatal(err)
			}
			input := service.DatabaseConnectionInput{
				Profile: service.DatabaseProfile{
					Name: engine, Engine: engine, Transport: "tcp", Host: "127.0.0.1",
					Port: port, Username: "termferry", Database: "termferry",
				},
				Password: os.Getenv(prefix + "PASSWORD"),
			}
			for _, mode := range []string{"tcp", "docker", "unix"} {
				t.Run(mode, func(t *testing.T) {
					input := input
					input.Profile.Transport = mode
					switch mode {
					case "docker":
						input.Profile.ContainerID = os.Getenv(prefix + "DOCKER_ID")
						networks, err := svc.DatabaseDockerNetworks(ctx, ws.WorkspaceID, input.Profile.ContainerID)
						if err != nil || len(networks) != 1 {
							t.Fatalf("Docker candidate networks: %+v, %v", networks, err)
						}
						input.Profile.DockerNetwork = networks[0].Name
					case "unix":
						input.Profile.SocketPath = os.Getenv(prefix + "SOCKET")
					}
					handshake, err := svc.TestDatabaseConnection(ctx, ws.WorkspaceID, input)
					if err != nil || handshake.Database != "termferry" || handshake.Engine != engine || handshake.Version == "" {
						t.Fatalf("real database handshake: %+v, %v", handshake, err)
					}
					profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
					if err != nil || profile.HasPassword {
						t.Fatalf("save profile: %+v, %v", profile, err)
					}
					opened, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, input.Password)
					if err != nil || opened.Database != "termferry" || opened.ProfileID != profile.ID {
						t.Fatalf("open database: %+v, %v", opened, err)
					}
					db, lifetime, activeEngine, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
					if err != nil || activeEngine != engine {
						t.Fatalf("live database pool: %v, %s", err, activeEngine)
					}
					var value int
					if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil || value != 1 {
						t.Fatalf("real query: %d, %v", value, err)
					}
					// The socket-only fixtures have no listener on their network namespace.
					if mode == "unix" && engine == service.DatabaseMySQL {
						if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.skip_networking").Scan(&value); err != nil || value != 1 {
							t.Fatalf("socket-only MySQL enabled TCP: %d, %v", value, err)
						}
					}
					if mode == "unix" && engine == service.DatabasePostgres {
						var listeners string
						if err := db.QueryRowContext(ctx, "SHOW listen_addresses").Scan(&listeners); err != nil || listeners != "" {
							t.Fatalf("socket-only PostgreSQL enabled TCP: %q, %v", listeners, err)
						}
					}
					queryCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
					statement := "SELECT pg_sleep(5)"
					if engine == service.DatabaseMySQL {
						statement = "SELECT SLEEP(5)"
					}
					_, err = db.ExecContext(queryCtx, statement)
					cancel()
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("cancel running statement: %v", err)
					}
					if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil || value != 1 {
						t.Fatalf("pool after cancellation: %d, %v", value, err)
					}
					if err := svc.CloseDatabaseConnection(ws.WorkspaceID, profile.ID); err != nil || lifetime.Err() == nil {
						t.Fatalf("close database: %v, %v", err, lifetime.Err())
					}
					if _, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, ""); err == nil {
						t.Fatal("closed database connection still has a session")
					}
				})
			}
		})
	}
}

func TestDatabaseWorkspaceConnectionDiagnostics(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	allowed := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	t.Run("forbidden-forwarding", func(t *testing.T) {
		denied := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_DENIED_KEY"))
		input := service.DatabaseConnectionInput{
			Profile: service.DatabaseProfile{
				Engine: service.DatabaseMySQL, Transport: "tcp", Username: "termferry", Database: "termferry",
			},
			Password: os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_PASSWORD"),
		}
		_, err := svc.TestDatabaseConnection(context.Background(), denied.WorkspaceID, input)
		if err == nil || !strings.Contains(err.Error(), "SSH 拒绝") {
			t.Fatalf("SSH denial diagnostic: %v", err)
		}
	})
	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			input := service.DatabaseConnectionInput{
				Profile: service.DatabaseProfile{
					Engine: engine, Transport: "tcp", Username: "termferry", Database: "termferry",
				},
				Password: "bad-fixture-password",
			}
			if engine == service.DatabasePostgres {
				input.Profile.Transport = "docker"
				input.Profile.ContainerID = os.Getenv("TERMFERRY_DATABASE_E2E_POSTGRES_DOCKER_ID")
			}
			_, err := svc.TestDatabaseConnection(context.Background(), allowed.WorkspaceID, input)
			if err == nil || !strings.Contains(err.Error(), "认证失败") || strings.Contains(err.Error(), input.Password) {
				t.Fatalf("database authentication diagnostic: %v", err)
			}
			input.Password = os.Getenv("TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_PASSWORD")
			input.Profile.TLSMode, input.Profile.TLSServerName = "verify-full", "wrong-fixture-name.invalid"
			_, err = svc.TestDatabaseConnection(context.Background(), allowed.WorkspaceID, input)
			if err == nil || !strings.Contains(err.Error(), "TLS") || strings.Contains(err.Error(), input.Password) {
				t.Fatalf("TLS diagnostic: %v", err)
			}
		})
	}
}

func TestDatabaseWorkspaceDisconnect(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx := context.Background()
	input := service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{
			Name: "PostgreSQL", Engine: service.DatabasePostgres, Transport: "tcp", Username: "termferry", Database: "termferry",
		},
		Password: os.Getenv("TERMFERRY_DATABASE_E2E_POSTGRES_PASSWORD"),
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, input.Password); err != nil {
		t.Fatal(err)
	}
	pool, lifetime, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	query := make(chan error, 1)
	go func() {
		_, err := pool.ExecContext(ctx, "SELECT pg_sleep(30)")
		query <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for pool.Stats().InUse == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pool.Stats().InUse == 0 {
		t.Fatal("long query did not start")
	}
	// Terminate the isolated SSH session from the SSH server. The app's
	// workspace stays registered while its lifetime watcher sees the loss.
	_, _ = svc.RunRemoteCommand(ws.WorkspaceID, "kill -TERM $PPID")
	select {
	case <-lifetime.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SSH connection loss did not close database session")
	}
	select {
	case err := <-query:
		if err == nil {
			t.Fatal("query unexpectedly completed after SSH connection loss")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSH connection loss did not unblock active query")
	}
}
