package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestDatabaseProfileMigratesFromKeychainMetadata(t *testing.T) {
	dir := t.TempDir()
	initial, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	server, err := initial.AddServer(ServerInput{Alias: "legacy", Host: "example.test", User: "operator"})
	if closeErr := initial.Close(); err != nil || closeErr != nil {
		t.Fatalf("create server for legacy database: %v, %v", err, closeErr)
	}
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "skmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`DROP TABLE database_profiles;
		CREATE TABLE database_profiles (
			id TEXT PRIMARY KEY,
			server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
			profile TEXT NOT NULL
		)`); err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	_, err = legacy.Exec(`INSERT INTO database_profiles VALUES ('legacy', ?, json_object('id', 'legacy', 'serverId', ?, 'hasPassword', json('true')))`, server.ID, server.ID)
	closeErr := legacy.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare legacy database: %v, %v", err, closeErr)
	}
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	profiles, err := svc.ListSavedDatabaseProfiles()
	if err != nil || len(profiles) != 1 || profiles[0].ID != "legacy" || profiles[0].HasPassword {
		t.Fatalf("legacy connection should survive with no locally saved password: %+v, %v", profiles, err)
	}
}

func TestDatabaseDirectoryListsSavedProfilesWithoutSSH(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	for _, name := range []string{"alpha", "beta"} {
		server, err := svc.AddServer(ServerInput{Alias: name, Host: name + ".example.test", User: "operator"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.CreateDatabaseProfile(server.ID, DatabaseConnectionInput{
			Profile: DatabaseProfile{Name: name, Engine: DatabasePostgres, Username: "reader"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	profiles, err := svc.ListSavedDatabaseProfiles()
	if err != nil || len(profiles) != 2 || profiles[0].Name != "alpha" || profiles[1].Name != "beta" ||
		profiles[0].ServerID == "" || profiles[1].ServerID == "" || profiles[0].ServerID == profiles[1].ServerID {
		t.Fatalf("directory should include saved profiles from both offline servers: %+v, %v", profiles, err)
	}
}

func TestSavedDatabaseProfilesCanBeManagedWithoutSSH(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	server, err := svc.AddServer(ServerInput{Alias: "offline", Host: "offline.example.test", User: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.CreateDatabaseProfile(server.ID, DatabaseConnectionInput{
		Profile:  DatabaseProfile{Name: "Original", Engine: DatabasePostgres, Username: "reader"},
		Password: "fixture-password", RememberPassword: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Older clients persisted this optional flag inside the profile JSON.
	if _, err := svc.db.SQL().Exec("UPDATE database_profiles SET profile=json_set(profile, '$.confirmWrites', json('true')) WHERE id=?", profile.ID); err != nil {
		t.Fatal(err)
	}
	profile, err = svc.databaseProfile(server.ID, profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	profile.Name = "Edited offline"
	profile, err = svc.UpdateSavedDatabaseProfile(server.ID, DatabaseConnectionInput{Profile: profile, RememberPassword: true})
	if err != nil || profile.Name != "Edited offline" || !profile.HasPassword {
		t.Fatalf("edit offline: %+v, %v", profile, err)
	}
	var stored string
	if err := svc.db.SQL().QueryRow("SELECT profile FROM database_profiles WHERE id=?", profile.ID).Scan(&stored); err != nil || strings.Contains(stored, "confirmWrites") {
		t.Fatalf("obsolete confirmation setting persisted after editing: %v", err)
	}
	if password, err := svc.GetSavedDatabaseProfilePassword(server.ID, profile.ID); err != nil || password != "fixture-password" {
		t.Fatal("edit should preserve the locally saved password", err)
	}
	if err := svc.DeleteSavedDatabaseProfile("", profile.ID); err == nil {
		t.Fatal("delete with a different server scope succeeded")
	}
	direct := profile
	direct.ServerID, direct.Transport = "", "direct"
	if _, err := svc.UpdateSavedDatabaseProfile(server.ID, DatabaseConnectionInput{Profile: direct, RememberPassword: true}); err == nil {
		t.Fatal("moving to a different connection target should require a new password to remember")
	}
	if password, err := svc.GetSavedDatabaseProfilePassword(server.ID, profile.ID); err != nil || password != "fixture-password" {
		t.Fatal("a failed move should preserve the original profile and password", err)
	}
	moved, err := svc.UpdateSavedDatabaseProfile(server.ID, DatabaseConnectionInput{
		Profile: direct, Password: "fixture-direct", RememberPassword: true,
	})
	if err != nil || moved.ID != profile.ID || moved.ServerID != "" || moved.Transport != "direct" {
		t.Fatalf("move to ordinary direct connection: %+v, %v", moved, err)
	}
	if _, err := svc.databaseProfile(server.ID, profile.ID); err == nil {
		t.Fatal("moved profile is still stored under the old server")
	}
	if moved, err = svc.UpdateSavedDatabaseProfile("", DatabaseConnectionInput{Profile: profile}); err != nil || moved.ServerID != server.ID || moved.Transport != "tcp" {
		t.Fatalf("move back to SSH forwarding: %+v, %v", moved, err)
	}
	if err := svc.DeleteSavedDatabaseProfile(server.ID, profile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.databaseProfile(server.ID, profile.ID); err == nil {
		t.Fatal("found deleted profile")
	}

	localPath := filepath.Join(t.TempDir(), "fixture.db")
	db, err := sql.Open("sqlite", localPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE fixture (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	local, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "Local", Engine: DatabaseSQLite, LocalPath: localPath,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(context.Background(), directDatabaseWorkspaceID, local.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.DisconnectSavedDatabaseProfile("", local.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListDatabaseCatalog(context.Background(), directDatabaseWorkspaceID, DatabaseCatalogInput{ConnectionID: local.ID}); err == nil {
		t.Fatal("database session remained open after disconnecting the saved profile")
	}
	if _, err := svc.databaseProfile("", local.ID); err != nil {
		t.Fatal("disconnect should preserve the saved profile", err)
	}
}

func TestDatabaseProfilesLocalPasswordAndExport(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	keychain := make(proxyTestVault)
	svc.vault = keychain
	server, err := svc.AddServer(ServerInput{Alias: "db-host", Host: "database.example.test", User: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	svc.workspaces["fixture"] = &workspace{serverID: server.ID}

	const secret = "database-password-only-in-local-column"
	input := DatabaseConnectionInput{
		Profile:  DatabaseProfile{Name: "main", Engine: DatabaseMySQL, Username: "dbuser"},
		Password: secret, RememberPassword: true,
	}
	saved, err := svc.SaveDatabaseProfile("fixture", input)
	if err != nil || !saved.HasPassword || len(keychain) != 0 {
		t.Fatalf("saved profile failed: %+v, %v", saved, err)
	}
	var payload, password string
	if err := svc.db.SQL().QueryRow("SELECT profile, hex(password) FROM database_profiles WHERE id=?", saved.ID).Scan(&payload, &password); err != nil || strings.Contains(payload, secret) || password == "" || strings.Contains(password, strings.ToUpper(fmt.Sprintf("%x", secret))) {
		t.Fatalf("unexpected persisted profile or error: %v", err)
	}
	if value, err := svc.GetSavedDatabasePassword("fixture", saved.ID); err != nil || value != secret {
		t.Fatal("could not reveal the locally recorded password")
	}
	svc.workspaces["other"] = &workspace{serverID: "other-server"}
	if value, err := svc.GetSavedDatabasePassword("other", saved.ID); err == nil || value != "" {
		t.Fatal("a workspace for another server could read the password")
	}
	backup, err := svc.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(backup)
	if err != nil || strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), "hasPassword") {
		t.Fatalf("unexpected secret-bearing backup or error: %v", err)
	}
	if len(backup.DatabaseProfiles) != 1 || backup.DatabaseProfiles[0].Name != saved.Name {
		t.Fatalf("database connection metadata missing from backup: %+v", backup.DatabaseProfiles)
	}

	input.Profile = saved
	input.Profile.Host = "elsewhere.example.test"
	input.Password = ""
	if _, err := svc.SaveDatabaseProfile("fixture", input); err == nil {
		t.Fatal("old password accepted for changed target")
	}
	input.Profile = saved
	input.Profile.Name = "renamed"
	if _, err := svc.SaveDatabaseProfile("fixture", input); err != nil {
		t.Fatalf("renaming should retain password: %v", err)
	}

	// Import a legacy export that predates database connections. Retained
	// server identities keep their local connection profiles and credentials.
	legacy := *backup
	legacy.DatabaseProfiles = nil
	if _, err := svc.ReplaceConfigurationBackup(legacy); err != nil {
		t.Fatalf("replacing from legacy backup lost saved credentials: %v", err)
	}
	if value, err := svc.GetSavedDatabasePassword("fixture", saved.ID); err != nil || value != secret {
		t.Fatal("replacing from legacy backup lost the local password")
	}
	profiles, err := svc.ListDatabaseProfiles("fixture")
	if err != nil || len(profiles) != 1 || profiles[0].Name != input.Profile.Name || !profiles[0].HasPassword {
		t.Fatalf("replacing from legacy backup lost profile: %+v, %v", profiles, err)
	}

	if _, err := svc.ReplaceConfigurationBackup(*backup); err != nil {
		t.Fatal(err)
	}
	profiles, err = svc.ListDatabaseProfiles("fixture")
	if err != nil || len(profiles) != 1 || profiles[0].Name != saved.Name || profiles[0].HasPassword || profiles[0].ID == saved.ID || len(keychain) != 0 {
		t.Fatalf("restored profile must have remapped password-free identity: %+v, %v", profiles, err)
	}
	if value, err := svc.GetSavedDatabasePassword("fixture", profiles[0].ID); err != nil || value != "" {
		t.Fatal("configuration import unexpectedly restored a password")
	}
	if value, err := svc.GetSavedDatabasePassword("fixture", saved.ID); err == nil || value != "" {
		t.Fatal("replacing the connection did not remove its previous password")
	}
}

func TestDatabaseDockerContainerSelection(t *testing.T) {
	oldID := strings.Repeat("a", 64)
	newID := strings.Repeat("b", 64)
	containers := []DockerContainer{
		{ID: oldID, Project: "demo", Service: "db", State: "exited"},
		{ID: newID, Project: "demo", Service: "db", State: "running"},
	}
	profile := DatabaseProfile{ContainerID: oldID, ComposeProject: "demo", ComposeService: "db"}
	if id, err := chooseDatabaseContainer(containers, profile); id != newID || err != nil {
		t.Fatalf("replacement is not identified: %s, %v", id, err)
	}
	containers = append(containers, DockerContainer{ID: strings.Repeat("c", 64), Project: "demo", Service: "db", State: "running"})
	if _, err := chooseDatabaseContainer(containers, profile); err == nil {
		t.Fatal("ambiguous replacement was selected")
	}
	profile.ContainerID = newID
	if id, err := chooseDatabaseContainer(containers, profile); id != newID || err != nil {
		t.Fatalf("selected instance was not retained: %s, %v", id, err)
	}
}
