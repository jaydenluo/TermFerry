package service

import (
	"termferry/internal/model"
	"testing"
)

func TestServerListIncludesUserKeyAndRenamesOnlyAlias(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	server, err := svc.AddServer(ServerInput{Alias: "original", Host: "host.test", Port: 22, User: "root", Note: "keep", Connection: &model.ConnectionSettings{AuthMode: "ask", DefaultPath: "/data"}})
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.CreateKey(CreateKeyInput{Name: "user key", Algorithm: string(model.AlgoED25519)})
	if err != nil {
		t.Fatal(err)
	}
	for _, username := range []string{"root", "deploy"} {
		if _, err := svc.db.SQL().Exec(`INSERT INTO server_users(server_id,username,role) VALUES(?,?,'existing')`, server.ID, username); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.db.SQL().Exec(`INSERT INTO server_user_keys(server_id,username,key_id,authorized_line) VALUES(?,?,?,?)`, server.ID, username, key.ID, key.PublicKey); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.GetServer(server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Keys) != 1 || got.Keys[0].ID != key.ID || got.PrimaryKeyID != "" {
		t.Fatalf("user bindings incorrectly represented: %+v", got)
	}
	if err := svc.RenameServer(server.ID, "  renamed  "); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetServer(server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Alias != "renamed" || got.Host != "host.test" || got.Note != "keep" || got.Connection.DefaultPath != "/data" || len(got.Keys) != 1 {
		t.Fatalf("rename changed unrelated fields: %+v", got)
	}
	if err := svc.RenameServer(server.ID, " "); err == nil {
		t.Fatal("accepted blank name")
	}
	other, err := svc.AddServer(ServerInput{Alias: "occupied", Host: "other.test", Port: 22, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RenameServer(server.ID, other.Alias); err == nil {
		t.Fatal("accepted duplicate name")
	}
}
