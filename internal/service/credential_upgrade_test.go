package service

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"termferry/internal/vault"
)

func TestLocalPlaintextCredentialsUpgrade(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{
		Profile: DatabaseProfile{Name: "upgrade", Engine: DatabasePostgres, Transport: "direct", Host: "localhost", Username: "tester"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "credentials.key")
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	const secret = "old-plaintext-upgrade-fixture"
	seed := func(file, statement string, args ...any) {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed("skmanager.db", "UPDATE database_profiles SET password=? WHERE id=?", secret, profile.ID)
	seed("credentials.db", "INSERT INTO credentials(namespace, account, secret) VALUES (?, ?, ?)", vault.Server, "upgrade-id", secret)

	svc, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.GetSavedDatabaseProfilePassword("", profile.ID); err != nil || got != secret {
		t.Fatalf("database password did not migrate: %v", err)
	}
	if got, err := svc.RevealPassword("upgrade-id"); err != nil || got != secret {
		t.Fatalf("server password did not migrate: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"skmanager.db", "credentials.db"} {
		content, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || bytes.Contains(content, []byte(secret)) {
			t.Fatalf("plaintext remains in %s: %v", file, err)
		}
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if reopened, err := New(dir); err == nil {
		_ = reopened.Close()
		t.Fatal("generated a replacement key for encrypted credentials")
	}
}
