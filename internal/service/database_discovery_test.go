package service

import "testing"

func TestDatabaseListenerDiscovery(t *testing.T) {
	tests := []struct {
		transport, line, engine, address string
		port                             int
	}{
		{"tcp", `LISTEN 0 128 [::]:5544 [::]:* users:(("postgres",pid=24,fd=9))`, DatabasePostgres, "::1", 5544},
		{"tcp", "LISTEN 0 80 0.0.0.0:3306 0.0.0.0:*", DatabaseMySQL, "127.0.0.1", 3306},
		{"tcp", `LISTEN 0 128 127.0.0.1:5432 0.0.0.0:* users:(("other",pid=24,fd=9))`, "", "", 0},
		{"unix", "u_str LISTEN 0 244 /var/run/postgresql/.s.PGSQL.5433 123 * 0", DatabasePostgres, "/var/run/postgresql/.s.PGSQL.5433", 5433},
		{"unix", `u_str LISTEN 0 80 /run/mysqld/mysqld.sock 123 * 0 users:(("mariadbd",pid=24,fd=9))`, DatabaseMariaDB, "/run/mysqld/mysqld.sock", 0},
	}
	for _, tt := range tests {
		profile, found := databaseListenerProfile(tt.transport, tt.line)
		if tt.engine == "" {
			if found {
				t.Errorf("unexpected database for %q", tt.line)
			}
			continue
		}
		address := profile.Host
		if tt.transport == "unix" {
			address = profile.SocketPath
		}
		if !found || profile.Engine != tt.engine || address != tt.address || profile.Port != tt.port {
			t.Errorf("unexpected listener for %q: %+v", tt.line, profile)
		}
	}
}

func TestDatabaseDiscoveryUsesRunningContainerPort(t *testing.T) {
	engine, found := databaseContainerEngine("registry.example.com:5000/library/postgres:16")
	if !found || engine.engine != DatabasePostgres {
		t.Fatalf("PostgreSQL image: %+v", engine)
	}
	if _, found := databaseContainerEngine("apache/doris:be-3.0.8"); found {
		t.Fatal("Doris backend is not a SQL endpoint")
	}
	inspect := databaseDockerDiscoveryInspect{
		Exposed: map[string]struct{}{"5432/tcp": {}},
		Hints:   map[string]string{"POSTGRES_USER": "reporter", "POSTGRES_DB": "reports"},
	}
	candidate := databaseDockerCandidate(DockerContainer{Name: "reporting"}, engine, inspect, map[int]bool{5544: true})
	if candidate.Profile.Port != 5544 || candidate.PortSuggested || candidate.Profile.Username != "reporter" ||
		candidate.Profile.Database != "reports" {
		t.Fatalf("unexpected candidate: %+v", candidate)
	}
	fallback := databaseDockerCandidate(DockerContainer{Name: "reporting"}, engine, inspect, nil)
	if fallback.Profile.Port != 5432 || !fallback.PortSuggested {
		t.Fatalf("fallback must be marked unverified: %+v", fallback)
	}
}
