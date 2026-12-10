package service

import (
	"encoding/json"
	"runtime"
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
		Version: 1, SourceOS: runtime.GOOS,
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
	if result.Servers != 1 || result.Tasks != 1 || result.TasksNeedingLocalPath != 0 || result.ServerIDs["source-jump"] != existing.ID ||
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

func TestConfigurationBackupMigratesLocalSyncPaths(t *testing.T) {
	for _, source := range []struct {
		os, path string
	}{
		{"", "/Users/alex/project"},
		{"darwin", "/Users/alex/project"},
		{"windows", `C:\Users\alex\project`},
		{"windows", `\\share\team\project`},
		{"linux", "/home/alex/project"},
	} {
		if source.os == runtime.GOOS {
			continue
		}
		t.Run(source.os+" "+source.path, func(t *testing.T) {
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			backup := ConfigurationBackup{
				Version: 1, SourceOS: source.os,
				Servers: []BackupServer{
					{ID: "old-server", Alias: "target", Host: "target.example", Port: 22, User: "ops"},
				},
				Tasks: []filesync.Task{{
					Name: "Publish", Left: filesync.Endpoint{Path: source.path},
					Right:     filesync.Endpoint{ServerID: "old-server", Path: "/srv/app"},
					Direction: "right", Policy: "mirror", Include: "**/*.txt",
				}},
			}
			result, err := svc.ImportConfigurationBackup(backup)
			if err != nil || result.Servers != 1 || result.Tasks != 1 || result.TasksNeedingLocalPath != 1 {
				t.Fatalf("migration failed: %+v, %v", result, err)
			}
			repeated, err := svc.ImportConfigurationBackup(backup)
			if err != nil || repeated.Tasks != 0 || repeated.Skipped != 2 {
				t.Fatalf("duplicate import: %+v, %v", repeated, err)
			}
			exported, err := svc.ConfigurationBackup()
			if err != nil || len(exported.Tasks) != 1 || exported.SourceOS != runtime.GOOS {
				t.Fatalf("export after migration: %+v, %v", exported, err)
			}
			task := exported.Tasks[0]
			if !task.Left.NeedsLocalPath || task.Left.Path != source.path || task.Right.NeedsLocalPath ||
				task.Right.ServerID != result.ServerIDs["old-server"] || task.Right.Path != "/srv/app" ||
				task.Policy != "mirror" || task.Include != "**/*.txt" {
				t.Fatalf("migration changed task settings: %+v", task)
			}
			if _, err = svc.PreviewFileSync(task, nil); err == nil || err.Error() != "请编辑同步任务并重新指定本机目录" {
				t.Fatalf("unresolved path reached sync preview: %v", err)
			}
			task.Left = filesync.Endpoint{Path: t.TempDir()}
			if saved, err := svc.SaveFileSyncTask(task); err != nil || saved.ID != task.ID || saved.Left.NeedsLocalPath {
				t.Fatalf("replacing the local path failed: %+v, %v", saved, err)
			}
		})
	}
}

func TestConfigurationBackupSelectiveReplace(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	backup := ConfigurationBackup{
		Version: 1, SourceOS: runtime.GOOS,
		Servers: []BackupServer{{ID: "backup-host", Alias: "target", Host: "example.test", Port: 22, User: "ops"}},
		Groups:  []string{"Original"},
		Tasks: []filesync.Task{{
			Name: "Publish", Left: filesync.Endpoint{Path: t.TempDir()},
			Right: filesync.Endpoint{ServerID: "backup-host", Path: "/srv/app"}, Direction: "right", Policy: "update",
		}},
	}
	imported, err := svc.ImportConfigurationBackup(backup)
	if err != nil {
		t.Fatal(err)
	}
	backup.Groups = []string{"Replacement"}
	backup.Servers[0].DefaultPath = "/srv"
	backup.Tasks = []filesync.Task{}
	if _, err := svc.ImportConfigurationSections(backup, ConfigurationSections{Groups: true}, true); err != nil {
		t.Fatal(err)
	}
	after, err := svc.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	id := imported.ServerIDs["backup-host"]
	if len(after.Servers) != 1 || after.Servers[0].ID != id || after.Servers[0].DefaultPath != "" ||
		len(after.Tasks) != 1 || after.Tasks[0].Right.ServerID != id || !slices.Equal(after.Groups, backup.Groups) {
		t.Fatalf("group-only replacement changed other categories: %+v", after)
	}
	if _, err := svc.ImportConfigurationSections(backup, ConfigurationSections{Servers: true}, true); err != nil {
		t.Fatal(err)
	}
	after, err = svc.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Servers) != 1 || after.Servers[0].ID != id || after.Servers[0].DefaultPath != "/srv" ||
		len(after.Tasks) != 1 || after.Tasks[0].Right.ServerID != id || !slices.Equal(after.Groups, backup.Groups) {
		t.Fatalf("server-only replacement changed the sync task or group: %+v", after)
	}
	backup.Servers = []BackupServer{}
	if _, err := svc.ImportConfigurationSections(backup, ConfigurationSections{Servers: true}, true); err == nil {
		t.Fatal("replacement removed the server used by an unselected sync task")
	}
}
