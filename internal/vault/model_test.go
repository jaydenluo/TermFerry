package vault

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestLocalCredentialMigration(t *testing.T) {
	keyring.MockInit()
	dir := filepath.Join(t.TempDir(), "with spaces # and ?")
	if runtime.GOOS == "windows" {
		dir = filepath.Join(t.TempDir(), "with spaces #")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	type fixture struct{ namespace, account, value string }
	fixtures := []fixture{
		{Server, "same-id", "ssh-fixture"},
		{Server, "proxy:same-id", "proxy-fixture"},
		{Model, "same-id", "model-fixture"},
		{Codex, "same-id", "codex-fixture"},
	}
	const legacyTeamAccount = "original-app-path"
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	for _, item := range append(fixtures, fixture{Team, legacyTeamAccount, base64.RawURLEncoding.EncodeToString(seed)}) {
		if err := keyring.Set(item.namespace, item.account, item.value); err != nil {
			t.Fatal(err)
		}
	}
	local, err := OpenLocal(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range fixtures {
		value, err := local.Namespace(item.namespace).Retrieve(item.account)
		if err != nil || value != item.value {
			t.Fatalf("migration failed for %s/%s: %v", item.namespace, item.account, err)
		}
	}
	key, err := local.TeamIdentity(legacyTeamAccount, true)
	if err != nil || !bytes.Equal(key.Seed(), seed) {
		t.Fatalf("team identity changed: %v", err)
	}
	if err := local.Namespace(Model).Delete("same-id"); err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credential file permissions: %v", info.Mode())
	}

	// Changes to the old store no longer affect migrated values.
	for _, item := range fixtures {
		if err := keyring.Set(item.namespace, item.account, "legacy-replacement"); err != nil {
			t.Fatal(err)
		}
	}
	local, err = OpenLocal(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	for _, item := range fixtures {
		value, err := local.Namespace(item.namespace).Retrieve(item.account)
		if item.namespace == Model {
			var missing *ErrNotFound
			if !errors.As(err, &missing) {
				t.Fatal("forgotten model credential reappeared")
			}
		} else if err != nil || value != item.value {
			t.Fatalf("local value changed for %s/%s: %v", item.namespace, item.account, err)
		}
	}
	moved, err := local.TeamIdentity("different-app-path", false)
	if err != nil || !bytes.Equal(key, moved) {
		t.Fatalf("team identity changed after reopening: %v", err)
	}
}

func TestFreshInstallationUsesOnlyLocalCredentials(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	if err := keyring.Set(Server, "old", "legacy-fixture"); err != nil {
		t.Fatal(err)
	}
	local, err := OpenLocal(dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := local.TeamIdentity("new-installation", true)
	if err != nil || len(key) != ed25519.PrivateKeySize {
		t.Fatalf("could not create team identity: %v", err)
	}
	if err := local.Namespace(Server).Store("new", "local-fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get(Server, "new"); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("fresh credential reached the OS keyring: %v", err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	local, err = OpenLocal(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	if local.Namespace(Server).Has("old") || !local.Namespace(Server).Has("new") {
		t.Fatal("fresh installation accessed the legacy store or lost a local password")
	}
}
