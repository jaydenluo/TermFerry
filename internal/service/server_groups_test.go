package service

import (
	"slices"
	"testing"
)

func TestMoveServerToGroupPreservesProfile(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	date := "2028-02-29"
	server, err := svc.AddServer(ServerInput{
		Alias: "legacy", Host: "example.test", User: "root",
		Group: "已有分组", Note: "保留原备注", ExpiryDate: &date,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateServerGroup("目标分组"); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"目标分组", ""} {
		if err := svc.MoveServerToGroup(server.ID, group); err != nil {
			t.Fatal(err)
		}
		saved, err := svc.GetServer(server.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Group != group || saved.Note != server.Note || saved.ExpiryDate != date {
			t.Fatalf("unexpected profile after move: %+v", saved)
		}
	}
	groups, err := svc.ListServerGroups()
	if err != nil || !slices.Contains(groups, "已有分组") {
		t.Fatalf("source group missing: %v, %v", groups, err)
	}
}

func TestServerGroupsPersistWithoutServers(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if _, err := svc.AddServer(ServerInput{Alias: "legacy", Host: "example.test", User: "root", Group: "已有分组"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{" ", "已有分组"} {
		if err := svc.CreateServerGroup(name); err == nil {
			t.Fatalf("accepted invalid or existing group %q", name)
		}
	}
	if err := svc.CreateServerGroup("  空分组  "); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateServerGroup("空分组"); err == nil {
		t.Fatal("accepted duplicate group")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	groups, err := reopened.ListServerGroups()
	if err != nil || !slices.Equal(groups, []string{"空分组"}) {
		t.Fatalf("saved groups = %v, error = %v", groups, err)
	}
	servers, err := reopened.ListServers()
	if err != nil || len(servers) != 1 || servers[0].Group != "已有分组" {
		t.Fatalf("servers = %v, error = %v", servers, err)
	}
}

func TestRenameServerGroupUpdatesMembersAndEmptyGroups(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	server, err := svc.AddServer(ServerInput{Alias: "legacy", Host: "example.test", User: "root", Group: "旧分组", Note: "保留备注"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateServerGroup("空分组"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RenameServerGroup("旧分组", "空分组"); err == nil {
		t.Fatal("rename accepted an existing destination")
	}
	saved, err := svc.GetServer(server.ID)
	if err != nil || saved.Group != "旧分组" {
		t.Fatalf("rejected rename changed the server: %v, %v", saved, err)
	}
	if err := svc.RenameServerGroup("旧分组", " 新名称 "); err != nil {
		t.Fatal(err)
	}
	if err := svc.RenameServerGroup("空分组", "空分组新名"); err != nil {
		t.Fatal(err)
	}
	saved, err = svc.GetServer(server.ID)
	if err != nil || saved.Group != "新名称" || saved.Note != server.Note {
		t.Fatalf("unexpected server after rename: %v, %v", saved, err)
	}
	groups, err := svc.ListServerGroups()
	if err != nil || !slices.Equal(groups, []string{"新名称", "空分组新名"}) {
		t.Fatalf("unexpected groups after rename: %v, %v", groups, err)
	}
}
