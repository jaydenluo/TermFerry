package service

import (
	"termferry/internal/model"
	"testing"
)

func TestServerDefaultPath(t *testing.T) {
	directory := t.TempDir()
	svc, err := New(directory)
	if err != nil {
		t.Fatal(err)
	}
	input := ServerInput{Alias: "directory", Host: "example.test", Port: 22, User: "root", Note: "preserve", Connection: &model.ConnectionSettings{DefaultPath: "/old", StartupScript: "echo ready", AuthMode: "ask"}}
	server, err := svc.AddServer(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetServerDefaultPath(server.ID, "/home/data/project/../subapi"); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		got, err := svc.servers.Get(server.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Connection.DefaultPath != want || got.Connection.StartupScript != "echo ready" || got.Connection.AuthMode != "ask" || got.Note != "preserve" {
			t.Fatalf("unexpected server after path update: %+v", got)
		}
	}
	check("/home/data/subapi")
	for _, invalid := range []string{"", "relative/path", "/path\x00invalid"} {
		if err := svc.SetServerDefaultPath(server.ID, invalid); err == nil {
			t.Fatalf("accepted invalid path %q", invalid)
		}
	}
	check("/home/data/subapi")
	if err := svc.SetServerDefaultPath("missing", "/tmp"); err == nil {
		t.Fatal("accepted missing server")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	check("/home/data/subapi")
	input.ID = server.ID
	input.Connection.DefaultPath = "/from-settings"
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	check("/from-settings")
}
