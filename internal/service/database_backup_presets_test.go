package service

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDatabaseBackupPresetSchedule(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "source.db")
	pool, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.ExecContext(ctx, "CREATE TABLE sample (id INTEGER PRIMARY KEY)")
	_ = pool.Close()
	if err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	svc, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "Scheduled SQLite", Engine: DatabaseSQLite, LocalPath: source,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 1, 7, 13, 0, 0, time.Local)
	preset, err := svc.saveDatabaseBackupPresetAt(now.Add(-time.Minute), directDatabaseWorkspaceID, DatabaseBackupPreset{
		ProfileID: profile.ID, Name: "Daily", Directory: dir, DailyAt: "07:13", Input: DatabaseBackupInput{Note: "restore test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.CreateDatabaseBackupFromPreset(ctx, directDatabaseWorkspaceID, profile.ID, preset.ID, nil)
	if err != nil || result.Manifest.Note != "restore test" {
		t.Fatalf("backup from preset: %+v / %v", result, err)
	}
	if preset.NextRun != "2030-01-01 07:13" {
		t.Fatalf("next run: %v", preset)
	}
	var triggers sync.WaitGroup
	for range 8 {
		triggers.Go(func() {
			if err := svc.runScheduledDatabaseBackups(ctx, now); err != nil {
				t.Error(err)
			}
		})
	}
	triggers.Wait()
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 2 || jobs[0].Path == jobs[1].Path {
		t.Fatalf("expected one daily archive plus one manual archive: %+v / %v", jobs, err)
	}
	for _, job := range jobs {
		manifest, verifyErr := svc.VerifyDatabaseBackup(ctx, job.Path)
		if verifyErr != nil || manifest.Note != "restore test" {
			t.Fatalf("verify backup %q: %+v / %v", job.Path, manifest, verifyErr)
		}
	}
	if jobs[0].SessionMode != "reused" || jobs[0].ScheduleReason == "" {
		t.Fatalf("reuse: %+v", jobs[0])
	}
	if _, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CloseDatabaseConnection(directDatabaseWorkspaceID, profile.ID); err != nil {
		t.Fatal(err)
	}
	tomorrow := now.AddDate(0, 0, 1)
	for range 2 {
		if err := svc.runScheduledDatabaseBackups(ctx, tomorrow); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err = svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 3 || jobs[0].Status != "succeeded" || jobs[0].SessionMode != "temporary" || jobs[0].ProfileID != profile.ID {
		t.Fatalf("offline schedule: %+v / %v", jobs, err)
	}
	if _, err := svc.VerifyDatabaseBackup(ctx, jobs[0].Path); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "main"); err == nil || len(svc.workspaces) != 0 {
		t.Fatal("temporary session leaked")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, stamp := range []time.Time{tomorrow, tomorrow.AddDate(0, 0, 1).Add(3 * time.Hour), tomorrow.AddDate(0, 0, 1)} {
		if err := svc.runScheduledDatabaseBackups(ctx, stamp); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err = svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 4 || jobs[0].Status != "missed" || jobs[0].ScheduledAt != "2030-01-03 07:13" || jobs[0].ScheduleReason == "" {
		t.Fatalf("missed: %+v / %v", jobs, err)
	}
	list, err := svc.ListDatabaseBackupPresets(profile.ID)
	if err != nil || len(list) != 1 || list[0].NextRun != "2030-01-04 07:13" {
		t.Fatalf("next run: %+v / %v", list, err)
	}
}

func TestDatabaseBackupScheduleCalendar(t *testing.T) {
	for _, c := range []struct {
		rule               string
		day                int
		times, after, want string
	}{
		{"monthly", 31, "07:13", "2032-01-31 07:13", "2032-02-29 07:13"},
		{"monthly", 31, "07:13", "2032-02-29 07:13", "2032-03-31 07:13"},
		{"monthly", 31, "07:13", "2031-01-31 07:13", "2031-02-28 07:13"},
		{"weekly", 1, "01:00", "2026-12-31 07:13", "2027-01-04 01:00"},
		{"custom", 0, "18:00, 07:13,13:45", "2026-12-31 07:13", "2026-12-31 13:45"},
		{"", 0, "07:13", "2026-12-31 07:13", "2027-01-01 07:13"},
	} {
		p := DatabaseBackupPreset{Frequency: c.rule, ScheduleDay: c.day, DailyAt: c.times}
		if err := p.normalizeSchedule(); err != nil {
			t.Fatal(err)
		}
		at, err := time.ParseInLocation(backupMinute, c.after, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.nextBackupMinute(at); got != c.want {
			t.Errorf("%+v got %q", c, got)
		}
	}
	for _, p := range []DatabaseBackupPreset{{Frequency: "weekly", DailyAt: "12:00"}, {Frequency: "monthly", ScheduleDay: 32, DailyAt: "12:00"}, {Frequency: "daily", DailyAt: "7:00"}, {Frequency: "custom", DailyAt: "00:00,00:00"}, {Frequency: "custom", DailyAt: "25:00"}, {Frequency: "other"}} {
		if p.normalizeSchedule() == nil {
			t.Errorf("accepted %+v", p)
		}
	}
}

func TestDatabaseBackupScheduleSharedStore(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "shared.db")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE marker(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	first, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	ctx := context.Background()
	p, err := first.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "shared", Engine: DatabaseSQLite, LocalPath: source,
	}})
	if err != nil {
		t.Fatal(err)
	}
	const ws = directDatabaseWorkspaceID
	if _, err := first.OpenDatabaseConnection(ctx, ws, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2032, 2, 29, 7, 2, 0, 0, time.Local)
	if _, err := first.saveDatabaseBackupPresetAt(now.Add(-2*time.Minute), ws, DatabaseBackupPreset{
		Name: "shared", ProfileID: p.ID, Directory: dir, Frequency: "custom", DailyAt: "07:01,07:02",
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.CloseDatabaseConnection(ws, p.ID); err != nil {
		t.Fatal(err)
	}
	// Both instances wake in the next valid slot. Only the winner may
	// record the missed slot and publish the current archive.
	var triggers sync.WaitGroup
	start := make(chan struct{})
	for _, svc := range []*Service{first, second} {
		triggers.Go(func() {
			<-start
			if err := svc.runScheduledDatabaseBackups(ctx, now); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	triggers.Wait()
	jobs, err := first.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 2 {
		t.Fatalf("want one missed slot and one archive, got %d jobs: %v", len(jobs), err)
	}
	missed := 0
	for _, job := range jobs {
		if job.ScheduledAt == "2032-02-29 07:01" && job.Status == "missed" && job.ScheduleReason != "" {
			missed++
			continue
		}
		if job.ScheduledAt != "2032-02-29 07:02" || job.Status != "succeeded" || job.SessionMode != "temporary" {
			t.Fatalf("unexpected job: %+v", job)
		}
		if _, err := first.VerifyDatabaseBackup(ctx, job.Path); err != nil {
			t.Fatal(err)
		}
	}
	if missed != 1 {
		t.Fatalf("wanted one missed slot, got %d", missed)
	}
	list, err := second.ListDatabaseBackupPresets(p.ID)
	if err != nil || len(list) != 1 || list[0].NextRun != "2032-03-01 07:01" {
		t.Fatalf("next run: %+v %v", list, err)
	}
}

func TestDatabaseBackupScheduleCancelQueued(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ctx := context.Background()
	now := time.Date(2032, 2, 29, 7, 13, 0, 0, time.Local)
	legacy := databaseBackupPresetRecord{DatabaseBackupPreset: DatabaseBackupPreset{ID: "old", ProfileID: "p", DailyAt: "07:13"}, LastScheduled: "2032-02-29"}
	monthly := databaseBackupPresetRecord{DatabaseBackupPreset: DatabaseBackupPreset{ID: "monthly", ProfileID: "p", DailyAt: "07:13", Frequency: "monthly", ScheduleDay: 31, NextRun: "2032-02-29 07:13"}}
	if err := svc.writeDatabaseBackupPresets([]databaseBackupPresetRecord{legacy, monthly}, ""); err != nil {
		t.Fatal(err)
	}
	due, err := svc.claimDatabaseBackups(ctx, now)
	if err != nil || len(due) != 1 || due[0].record.ID != "monthly" {
		t.Fatalf("legacy duplicate or missed February slot: %+v %v", due, err)
	}
	if err := svc.DeleteDatabaseBackupPreset("p", "monthly"); err != nil {
		t.Fatal(err)
	}
	if due[0].ctx.Err() == nil {
		t.Fatal("obsolete scheduled connection still queued")
	}
	if err := svc.runScheduledDatabaseBackup(due[0], now); err != nil {
		t.Fatal(err)
	}
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 1 || jobs[0].Status != "canceled" || jobs[0].SessionMode != "" {
		t.Fatalf("canceled before connection: %+v %v", jobs, err)
	}
}

func TestDatabaseBackupScheduleLegacySSHWithoutTrust(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	srv, err := svc.AddServer(ServerInput{Alias: "legacy", Host: "127.0.0.1", Port: 2222, User: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.CreateDatabaseProfile(srv.ID, DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "legacy", Engine: DatabasePostgres, Transport: "tcp", Username: "fixture",
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := databaseBackupPresetRecord{DatabaseBackupPreset: DatabaseBackupPreset{
		ID: "legacy", ProfileID: profile.ID, DailyAt: "07:13", Directory: t.TempDir(),
	}, Engine: profile.Engine, Signature: databaseBackupProfileSignature(profile)}
	if err := svc.writeDatabaseBackupPresets([]databaseBackupPresetRecord{r}, ""); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2032, 2, 29, 7, 13, 0, 0, time.Local)
	for range 2 {
		if err := svc.runScheduledDatabaseBackups(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 1 || jobs[0].Status != "failed" || jobs[0].SessionMode != "" || !strings.Contains(jobs[0].Error, "核对指纹") {
		t.Fatalf("untrusted legacy endpoint: %+v %v", jobs, err)
	}
}
