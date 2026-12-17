//go:build sync_large

package service

import (
	"errors"
	"path/filepath"
	"testing"

	"termferry/internal/model"
)

// Reuse the isolated engines and loopback-only SSH server from the sync
// fixtures. The database drivers and native tools both use direct-tcpip.
// go test -tags sync_large ./internal/service -run '^TestEncryptedBackupSSH$' -v
func TestEncryptedBackupSSH(t *testing.T) {
	for _, engine := range []string{DatabaseMySQL, DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx := t.Context()
			port, database, username := startLargeSyncFixture(t, engine)
			sshPort, hostKey := startLargeSyncSSHFixture(t, port, 0)
			s, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			server, err := s.AddServer(ServerInput{Alias: "archive", Host: "127.0.0.1", Port: sshPort,
				User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "password"}})
			if err != nil {
				t.Fatal(err)
			}
			server.HostKeyFingerprint = hostKey
			if err := s.servers.UpdateStatus(server); err != nil {
				t.Fatal(err)
			}
			session, err := s.OpenWorkspaceSession(server.ID, largeSyncSSHPassword)
			if err != nil {
				t.Fatal(err)
			}
			ws := session.WorkspaceID
			defer s.CloseWorkspace(ws)
			profile, err := s.CreateDatabaseProfile(server.ID, DatabaseConnectionInput{Profile: DatabaseProfile{
				Name: "archive", Engine: engine, Transport: "tcp", Host: "127.0.0.1", Port: port,
				Username: username, Database: database,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenDatabaseConnection(ctx, ws, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			src, _, _, err := s.DatabaseSession(ws, profile.ID, database)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{"CREATE DATABASE archive_dst", "CREATE TABLE marker(label TEXT)",
				"INSERT INTO marker VALUES ('archive-ssh')"} {
				if _, err := src.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(t.TempDir(), "via-ssh.tfbackup")
			const secret = "fixture-archive-only"
			backup, err := s.CreateDatabaseBackup(ctx, ws, profile.ID, DatabaseBackupInput{
				Path: path, CompressionLevel: 1, Passphrase: secret,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			m, err := s.VerifyDatabaseBackupWithPassphrase(ctx, path, secret)
			if err != nil || m.Salt == "" || m.CompressionLevel != 1 || m.Files[0] != backup.Manifest.Files[0] {
				t.Fatalf("archive verification failed: %v", err)
			}
			input := DatabaseRestoreInput{Path: path, Database: "archive_dst", Passphrase: secret}
			preview, err := s.PreviewDatabaseRestore(ctx, ws, profile.ID, input)
			if err != nil || !preview.Ready {
				t.Fatalf("restore preview failed: %v", err)
			}
			input.PreviewToken = preview.PreviewToken
			dst, _, _, err := s.DatabaseSession(ws, profile.ID, input.Database)
			if err != nil {
				t.Fatal(err)
			}
			wrong := input
			wrong.Passphrase = "wrong"
			if _, err := s.RestoreDatabaseBackup(ctx, ws, profile.ID, wrong); !errors.Is(err, errBackupAuthentication) {
				t.Fatalf("unexpected wrong-key result: %v", err)
			}
			if err := checkEmptyDatabase(ctx, dst, engine); err != nil {
				t.Fatal(err)
			}
			result, err := s.RestoreDatabaseBackup(ctx, ws, profile.ID, input)
			if err != nil || !result.Verified {
				t.Fatalf("restore failed: %v", err)
			}
			var label string
			if err := dst.QueryRowContext(ctx, "SELECT label FROM marker").Scan(&label); err != nil || label != "archive-ssh" {
				t.Fatalf("restored label=%q: %v", label, err)
			}
			execDatabaseFixture(t, ctx, src, "CREATE DATABASE selective_dst")
			input.Database = "selective_dst"
			input.Selection = &DatabaseRestoreSelection{SHA256: m.Files[0].SHA256, Tables: m.Objects}
			preview, err = s.PreviewDatabaseRestore(ctx, ws, profile.ID, input)
			if err != nil || !preview.Ready {
				t.Fatal(err)
			}
			input.PreviewToken = preview.PreviewToken
			result, err = s.RestoreDatabaseBackup(ctx, ws, profile.ID, input)
			if err != nil || !result.Verified {
				t.Fatalf("selective SSH restore: %v", err)
			}
			selected, _, _, err := s.DatabaseSession(ws, profile.ID, input.Database)
			if err != nil {
				t.Fatal(err)
			}
			if err := selected.QueryRowContext(ctx, "SELECT label FROM marker").Scan(&label); err != nil || label != "archive-ssh" {
				t.Fatalf("selective SSH label=%q: %v", label, err)
			}
			t.Logf("SSH %s %s: wrong key left target empty, restored label=%q", engine, m.ServerVersion, label)
		})
	}
}
