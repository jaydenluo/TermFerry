package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termferry/internal/filesync"
	"termferry/internal/model"
)

func TestFileSyncSmartSFTPFallback(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	source, target := t.TempDir(), t.TempDir()
	port, key := fileSyncSFTPFixture(t)
	server, err := svc.AddServer(ServerInput{Alias: "SFTP only", Host: "127.0.0.1", Port: port, User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "ask"}})
	if err != nil {
		t.Fatal(err)
	}
	server.HostKeyFingerprint = key
	if err = svc.servers.UpdateStatus(server); err != nil {
		t.Fatal(err)
	}
	task, err := svc.SaveFileSyncTask(filesync.Task{Left: filesync.Endpoint{Path: source}, Right: filesync.Endpoint{ServerID: server.ID, Path: filepath.ToSlash(target)}, Transport: "auto", Policy: "update", Direction: "right"})
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(_, _ string, _ []string, _ []bool) ([]string, error) { return []string{"fixture"}, nil }
	var selected []string
	var total int64
	for i := range 18 {
		name := fmt.Sprintf("text-%02d.txt", i)
		data := name
		if i == 17 {
			data = strings.Repeat(name, 70000)
		}
		if err := os.WriteFile(filepath.Join(source, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if i != 16 {
			selected = append(selected, name)
			total += int64(len(data))
		}
	}
	plan, err := svc.PreviewFileSync(task, prompt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.StartFileSync(plan.ID, selected, prompt); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		p := svc.FileSyncProgress()
		if p.State != "running" || time.Now().After(deadline) {
			if p.State != "success" || p.Method != "sftp" || p.Completed != len(selected) || p.Bytes != total || p.Average <= 0 {
				t.Fatalf("%+v", p)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, name := range selected {
		expected, _ := os.ReadFile(filepath.Join(source, name))
		got, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || string(got) != string(expected) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != len(selected) {
		t.Fatalf("unexpected files: %v %v", entries, err)
	}
}

func TestFileSyncSpeedExcludesPausesAndResume(t *testing.T) {
	start := time.Now()
	m := transferMeter{start: start, sample: start}
	p := filesync.Progress{Bytes: 150, Resumed: 50, TotalBytes: 450}
	m.pause(true, start.Add(time.Second))
	m.pause(false, start.Add(11*time.Second))
	m.update(&p, start.Add(12*time.Second))
	if p.Speed != 50 || p.Average != 50 || p.ETA != 6 {
		t.Fatalf("rates: %+v", p)
	}
}
