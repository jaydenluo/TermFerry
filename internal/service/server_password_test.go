package service

import (
	"errors"
	"testing"

	"termferry/internal/vault"
)

type addServerPasswordVault struct {
	vault.Vault
	passwords map[string]string
	storeErr  error
}

func (v *addServerPasswordVault) Store(id, password string) error {
	if v.storeErr != nil {
		return v.storeErr
	}
	v.passwords[id] = password
	return nil
}

func TestAddServerSavesRequestedPassword(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	testVault := &addServerPasswordVault{
		passwords: make(map[string]string),
		storeErr:  errors.New("test keychain unavailable"),
	}
	svc.vault = testVault
	input := ServerInput{
		Alias: "test", Host: "example.test", User: "root",
		Password: "test password", RememberPassword: true,
	}
	if _, err := svc.AddServer(input); !errors.Is(err, testVault.storeErr) {
		t.Fatalf("AddServer error = %v, want keychain failure", err)
	}
	testVault.storeErr = nil
	server, err := svc.AddServer(input)
	if err != nil {
		t.Fatalf("retry after keychain failure: %v", err)
	}
	if testVault.passwords[server.ID] != input.Password {
		t.Fatal("new server password missing from keychain")
	}

	input.Alias = "legacy opt-out"
	input.RememberPassword = false
	server, err = svc.AddServer(input)
	if err != nil {
		t.Fatal(err)
	}
	if testVault.passwords[server.ID] != input.Password {
		t.Fatal("legacy opt-out prevented mandatory password storage")
	}
}
