package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"termferry/internal/model"
)

func TestConfigurationServerRoutes(t *testing.T) {
	create := func() *Service {
		s, err := New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	source, target := create(), create()
	add := func(alias string, cfg model.ConnectionSettings) string {
		v, err := source.AddServer(ServerInput{Alias: alias, Host: alias + ".invalid", User: "fixture", Note: "private-note", Connection: &cfg})
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	first := add("first", model.ConnectionSettings{AuthMode: "ask", ProxyDisabled: true, ProxyURL: "http://offline.invalid:8080"})
	second := add("second", model.ConnectionSettings{AuthMode: "interactive"})
	zero := 0
	const script = "cd /srv\necho ready"
	host := add("app", model.ConnectionSettings{JumpIDs: []string{second, first}, AuthMode: "credential", CredentialServerID: first, ProxyURL: "socks5://fixture-user:fixture-pass@proxy.invalid:1080", DefaultPath: "/srv", StartupScript: script, HeartbeatMS: &zero, TimeoutMS: 5000})
	plain, err := source.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	const local = `{"shortcuts":[],"shortcutGroups":[],"favorites":{}}`
	const pass = "fixture passphrase"
	encrypted, err := source.EncryptConfiguration(local, pass)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewEncryptedConfiguration(encrypted, pass)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(raw), encrypted, preview} {
		if strings.Contains(s, "fixture-user") || strings.Contains(s, "fixture-pass") {
			t.Fatal("exposed proxy credentials")
		}
	}
	if strings.Contains(string(raw), "private-note") || !strings.Contains(preview, `"passwordCount":1`) {
		t.Fatal("unexpected backup metadata")
	}
	sections := ConfigurationSections{Servers: true}
	result, err := target.ImportConfigurationSections(*plain, sections, false)
	if err != nil {
		t.Fatal(err)
	}
	id := result.ServerIDs[host]
	check := func(auth, notes bool) {
		t.Helper()
		v, err := target.servers.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		cfg := v.Connection
		if cfg.ProxyAuth != auth || cfg.ProxyURL != "socks5://proxy.invalid:1080" || cfg.ProxyDisabled || cfg.TimeoutMS != 5000 || cfg.HeartbeatMS == nil || *cfg.HeartbeatMS != 0 || cfg.DefaultPath != "/srv" || cfg.StartupScript != script || cfg.AuthMode != "credential" || cfg.CredentialServerID != result.ServerIDs[first] || !slices.Equal(cfg.JumpIDs, []string{result.ServerIDs[second], result.ServerIDs[first]}) {
			t.Fatal("connection options or route changed")
		}
		if (v.Note == "private-note") != notes {
			t.Fatal("unexpected note")
		}
		jump, err := target.servers.Get(result.ServerIDs[first])
		if err != nil || !jump.Connection.ProxyDisabled || jump.Connection.ProxyURL != "http://offline.invalid:8080" {
			t.Fatal("disabled proxy not retained")
		}
		if auth {
			if pwd, err := target.RevealProxyPassword(id); err != nil || pwd != "fixture-pass" {
				t.Fatalf("missing proxy credential: %v", err)
			}
		} else if target.vault.Has(proxyCredentialKey(id)) {
			t.Fatal("unexpected credentials")
		}
	}
	check(false, false)
	for _, tc := range []struct {
		replace, restore bool
		count            int
	}{{false, true, 1}, {false, true, 0}, {true, true, 1}, {true, false, 0}} {
		imported, err := target.ImportEncryptedConfiguration(encrypted, pass, sections, tc.replace, tc.restore)
		if err != nil || imported.Passwords != tc.count || imported.ServerIDs[host] != id {
			t.Fatalf("restore %+v: %+v, %v", tc, imported, err)
		}
		check(tc.restore, tc.replace)
	}
	fresh := create()
	migrated, err := fresh.ImportEncryptedConfiguration(encrypted, pass, sections, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if pwd, err := fresh.RevealProxyPassword(migrated.ServerIDs[host]); err != nil || pwd != "fixture-pass" {
		t.Fatal("fresh import did not remap proxy credential")
	}
}

func TestConfigurationInvalidRoute(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, bad := range []BackupServer{
		{ProxyURL: "http://user:secret@proxy.invalid:8080"},
		{ProxyURL: "invalid"},
		{AuthMode: "credential", CredentialServerID: "missing"},
		{JumpIDs: []string{"self"}},
	} {
		bad.ID, bad.Alias, bad.Host, bad.User, bad.Port = "self", "fixture", "fixture.invalid", "ops", 22
		if _, err := svc.ImportConfigurationBackup(ConfigurationBackup{Version: 1, Servers: []BackupServer{bad}}); err == nil {
			t.Fatal("invalid route accepted")
		}
	}
}
