//go:build backup_schedule

package service

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Exercise SQLITE_FULL on a bounded, disposable volume.
func TestScheduledDiskFull(t *testing.T) {
	for _, mode := range []string{"archive-only", "archive-and-history", "full-before-claim"} {
		t.Run(mode, func(t *testing.T) { scheduledDiskFull(t, mode) })
	}
}

func scheduledDiskFull(t *testing.T, mode string) {
	dir := t.TempDir()
	mount, image := filepath.Join(dir, "volume"), filepath.Join(dir, "test.dmg")
	if err := os.Mkdir(mount, 0700); err != nil {
		t.Fatal(err)
	}
	disk := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("hdiutil", args...).CombinedOutput(); err != nil {
			t.Fatalf("hdiutil: %v %s", err, out)
		}
	}
	disk("create", "-size", "32m", "-fs", "HFS+", "-nospotlight", "-volname", "TermFerrySchedule", image)
	disk("attach", "-nobrowse", "-noverify", "-noautoopen", "-mountpoint", mount, image)
	defer disk("detach", mount)
	path := filepath.Join(dir, "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE sample AS SELECT randomblob(40000000) AS payload"); err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	if mode != "archive-only" {
		store = filepath.Join(mount, "data")
	}
	svc, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	p, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "fixture", Engine: DatabaseSQLite, LocalPath: path}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const ws = directDatabaseWorkspaceID
	if _, err := svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2032, 1, 31, 7, 0, 0, 0, time.Local)
	if _, err := svc.saveDatabaseBackupPresetAt(at.Add(-time.Minute), ws, DatabaseBackupPreset{Name: "full", ProfileID: p.ID, DailyAt: "07:00", Directory: mount}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CloseDatabaseConnection(ws, p.ID); err != nil {
		t.Fatal(err)
	}
	preFull := mode == "full-before-claim"
	if preFull {
		// Never fill an unbounded filesystem, even if mounting failed.
		f, err := os.Create(filepath.Join(mount, "filler"))
		if err != nil {
			t.Fatal(err)
		}
		block := make([]byte, 4096)
		for range 8192 {
			if _, err = f.Write(block); err != nil {
				break
			}
		}
		_ = f.Close()
		if !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("expected ENOSPC: %v", err)
		}
	}
	if err := svc.runScheduledDatabaseBackups(ctx, at); err == nil && !preFull {
		t.Fatal("expected disk full")
	}
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 1 || jobs[0].Status != "failed" || (!preFull && jobs[0].PartialPath == "") || !strings.Contains(jobs[0].Error, "释放空间") {
		t.Fatalf("%+v %v", jobs, err)
	}
	if _, err := os.Stat(jobs[0].Path); !os.IsNotExist(err) {
		t.Fatal("incomplete archive published")
	}
	t.Log(jobs[0].Error)
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.ListDatabaseBackupJobs()
	if err != nil || len(got) != 1 || got[0] != jobs[0] {
		t.Fatalf("reopened history: %+v %v", got, err)
	}
}
