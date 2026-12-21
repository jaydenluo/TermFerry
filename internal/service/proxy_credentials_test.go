package service

import (
	"testing"

	"termferry/internal/model"
	"termferry/internal/vault"
)

type proxyTestVault map[string]string

func (v proxyTestVault) Store(id, secret string) error {
	v[id] = secret
	return nil
}

func (v proxyTestVault) Retrieve(id string) (string, error) {
	if secret, ok := v[id]; ok {
		return secret, nil
	}
	return "", &vault.ErrNotFound{ServerID: id}
}

func (v proxyTestVault) Delete(id string) error {
	delete(v, id)
	return nil
}

func (v proxyTestVault) Has(id string) bool {
	_, ok := v[id]
	return ok
}

func TestServerProxyCredentialsStayInVault(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	keychain := make(proxyTestVault)
	svc.vault = keychain
	input := ServerInput{Alias: "test", Host: "ssh.test", Port: 22, User: "root",
		Connection: &model.ConnectionSettings{ProxyURL: "socks5://user:p%40ss@proxy.test:1080"},
	}
	server, err := svc.AddServer(input)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.servers.Get(server.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range []*model.Server{server, profile} {
		if !current.Connection.ProxyAuth || current.Connection.ProxyURL != "socks5://proxy.test:1080" {
			t.Fatal("profile should contain only the proxy endpoint and authentication flag")
		}
	}
	input.ID, input.Connection = profile.ID, &profile.Connection
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	target, err := svc.connectionTarget(profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := target.Route.Proxy.User.Password()
	if target.Route.Proxy.User.Username() != "user" || password != "p@ss" {
		t.Fatal("SSH route did not retrieve the saved proxy credentials")
	}
	if value, err := svc.RevealProxyPassword(profile.ID); err != nil || value != "p@ss" {
		t.Fatalf("could not reveal only the proxy password: %v", err)
	}
	input.Connection.ProxyURL = "socks5://other.test:1080"
	if err := svc.UpdateServer(input); err == nil {
		t.Fatal("changing to a new proxy should require its own credentials")
	}
	input.Connection.ProxyAuth = false
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	if keychain.Has(proxyCredentialKey(profile.ID)) {
		t.Fatal("disabled proxy authentication left credentials in the keychain")
	}
}
