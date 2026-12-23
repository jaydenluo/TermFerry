package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEncryptedConfigurationMigration(t *testing.T) {
	create := func() *Service {
		s, err := New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	source, target := create(), create()
	const pass = "backup-fixture"
	const local = `{"shortcuts":[],"shortcutGroups":[],"favorites":{}}`
	server, err := source.AddServer(ServerInput{Alias: "fixture", Host: "test.example", User: "ops", Port: 22, Password: "server-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = source.CreateDatabaseProfile(server.ID, DatabaseConnectionInput{Profile: DatabaseProfile{Name: "db", Engine: DatabasePostgres, Username: "reader"}, Password: "database-fixture", RememberPassword: true})
	if err != nil {
		t.Fatal(err)
	}
	contents, err := source.EncryptConfiguration(local, pass)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewEncryptedConfiguration(contents, pass)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"server-fixture", "database-fixture", pass} {
		if strings.Contains(contents, secret) || strings.Contains(preview, secret) {
			t.Fatal("plaintext secret exposed")
		}
	}
	if !strings.Contains(preview, `"passwordCount":2`) || strings.Contains(contents, "test.example") {
		t.Fatal("unexpected snapshot")
	}
	sections := ConfigurationSections{Servers: true}
	if _, err := target.ImportEncryptedConfiguration(contents, "wrong", sections, true, true); err == nil {
		t.Fatal("accepted wrong passphrase")
	}
	var envelope encryptedConfiguration
	json.Unmarshal([]byte(contents), &envelope)
	envelope.Data[15] ^= 1
	corrupted, _ := json.Marshal(envelope)
	if _, err := PreviewEncryptedConfiguration(string(corrupted), pass); err == nil {
		t.Fatal("accepted modified file")
	}
	restore := func(replace, include bool) *ConfigurationImport {
		result, err := target.ImportEncryptedConfiguration(contents, pass, sections, replace, include)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := restore(false, true)
	id := first.ServerIDs[server.ID]
	if first.Passwords != 2 || id == server.ID {
		t.Fatal("missing remapped passwords")
	}
	check := func(expected string) {
		if got, err := target.vault.Retrieve(id); err != nil || got != expected {
			t.Fatal("server credential mismatch")
		}
		profiles, err := target.ListSavedDatabaseProfiles()
		if err != nil || len(profiles) != 1 || profiles[0].ServerID != id {
			t.Fatal("database mapping mismatch")
		}
		if got, err := target.GetSavedDatabaseProfilePassword(id, profiles[0].ID); err != nil || got != "database-fixture" {
			t.Fatal("database credential mismatch")
		}
	}
	check("server-fixture")
	if err := target.vault.Store(id, "local-fixture"); err != nil {
		t.Fatal(err)
	}
	restore(false, true)
	check("local-fixture")
	restore(true, true)
	check("server-fixture")
	restore(true, false)
	if target.vault.Has(id) {
		t.Fatal("unexpected password")
	}
	if restore(false, true).Passwords != 2 {
		t.Fatal("missing passwords on merge")
	}
	check("server-fixture")
}
