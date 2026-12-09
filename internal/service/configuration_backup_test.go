package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"termferry/internal/filesync"
)

func TestConfigurationBackupMerge(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	existing, err := svc.AddServer(ServerInput{Alias: "jump", Host: "jump.example", Port: 22, User: "ops", Note: "do not export"})
	if err != nil {
		t.Fatal(err)
	}
	task := filesync.Task{
		ID: "source-task", Name: "Publish",
		Left:      filesync.Endpoint{Path: t.TempDir()},
		Right:     filesync.Endpoint{ServerID: "source-target", Path: "/srv/app"},
		Direction: "right", Policy: "update", LastRun: "old execution",
	}
	backup := ConfigurationBackup{
		Version: 1,
		Servers: []BackupServer{
			{ID: "source-target", Alias: "target", Host: "target.example", Port: 22, User: "ops", JumpIDs: []string{"source-jump"}},
			{ID: "source-jump", Alias: "jump", Host: "jump.example", Port: 22, User: "ops"},
		},
		Groups: []string{"Empty group"},
		Tasks:  []filesync.Task{task},
	}
	result, err := svc.ImportConfigurationBackup(backup)
	if err != nil {
		t.Fatal(err)
	}
	if result.Servers != 1 || result.Tasks != 1 || result.ServerIDs["source-jump"] != existing.ID ||
		result.ServerIDs["source-target"] == "source-target" {
		t.Fatalf("unexpected import: %+v", result)
	}
	exported, err := svc.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	if len(exported.Tasks) != 1 || exported.Tasks[0].Right.ServerID != result.ServerIDs["source-target"] ||
		exported.Tasks[0].LastRun != "" || !slices.Contains(exported.Groups, "Empty group") {
		t.Fatalf("unexpected backup: %+v", exported)
	}
	index := slices.IndexFunc(exported.Servers, func(server BackupServer) bool { return server.Alias == "target" })
	if index < 0 || !slices.Equal(exported.Servers[index].JumpIDs, []string{existing.ID}) {
		t.Fatalf("jump host not remapped: %+v", exported.Servers)
	}
	data, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "do not export") || strings.Contains(string(data), "privateKey") || strings.Contains(string(data), "password") {
		t.Fatalf("unexpected secret-bearing fields: %s", data)
	}
	repeated, err := svc.ImportConfigurationBackup(backup)
	if err != nil || repeated.Servers != 0 || repeated.Tasks != 0 || repeated.Skipped != 3 {
		t.Fatalf("repeating the same import must preserve existing configuration: %+v, %v", repeated, err)
	}

	backup.Servers[0].Alias = "new but invalid"
	backup.Servers[1].Host = "different.example"
	backup.Groups = []string{"Must not persist"}
	if _, err = svc.ImportConfigurationBackup(backup); err == nil {
		t.Fatal("expected conflicting jump host to reject import")
	}
	exported, err = svc.ConfigurationBackup()
	if err != nil || len(exported.Servers) != 2 || slices.Contains(exported.Groups, "Must not persist") {
		t.Fatalf("invalid import changed existing configuration: %+v, %v", exported, err)
	}
}
