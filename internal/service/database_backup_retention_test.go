package service

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func retentionFixture(t *testing.T) (*Service, DatabaseBackupPreset) {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	source := filepath.Join(t.TempDir(), "source.db")
	pool, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec("CREATE TABLE inventory(id INTEGER PRIMARY KEY); INSERT INTO inventory VALUES(1)")
	pool.Close()
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "inventory", Engine: DatabaseSQLite, LocalPath: source}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDatabaseConnection(t.Context(), directDatabaseWorkspaceID, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	return s, saveRetention(t, s, DatabaseBackupPreset{ProfileID: p.ID, Name: "inventory", Directory: t.TempDir(), Input: DatabaseBackupInput{Database: "main"}})
}

func saveRetention(t *testing.T, s *Service, p DatabaseBackupPreset) DatabaseBackupPreset {
	t.Helper()
	v, err := s.SaveDatabaseBackupPreset(directDatabaseWorkspaceID, p)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func retentionBackup(t *testing.T, s *Service, p DatabaseBackupPreset) string {
	t.Helper()
	v, err := s.CreateDatabaseBackupFromPreset(t.Context(), directDatabaseWorkspaceID, p.ProfileID, p.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return v.Path
}

func assertArchives(t *testing.T, s *Service, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := s.VerifyDatabaseBackup(t.Context(), path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
}

func assertExpired(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", path, err)
		}
	}
}

func TestBackupRetentionOwnership(t *testing.T) {
	s, p := retentionFixture(t)
	old := retentionBackup(t, s, p)
	busy := retentionBackup(t, s, p)
	replaced := retentionBackup(t, s, p)
	extra := retentionBackup(t, s, p)
	if err := os.WriteFile(filepath.Join(extra, "manual.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	other := p
	other.ID = ""
	sibling := retentionBackup(t, s, saveRetention(t, s, other))
	profiles, err := s.readDatabaseProfiles("WHERE id=?", p.ProfileID)
	if err != nil {
		t.Fatal(err)
	}
	profile := profiles[0]
	profile.ID = ""
	profile.Name = "other"
	second, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDatabaseConnection(t.Context(), directDatabaseWorkspaceID, second.ID, ""); err != nil {
		t.Fatal(err)
	}
	other.ProfileID = second.ID
	foreign := retentionBackup(t, s, saveRetention(t, s, other))
	manual := databaseBackupPresetPath(p.Directory, time.Now())
	for _, path := range []string{manual, replaced} {
		if _, err := s.CreateDatabaseBackup(t.Context(), directDatabaseWorkspaceID, p.ProfileID, DatabaseBackupInput{Path: path, Overwrite: true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	unlock, err := lockDatabaseBackupPath(busy)
	if err != nil {
		t.Fatal(err)
	}
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	latest := retentionBackup(t, s, p)
	unlock()
	assertExpired(t, old)
	assertArchives(t, s, busy, replaced, extra, manual, foreign, sibling, latest)
	preview, err := s.PreviewDatabaseBackupRetention(t.Context(), directDatabaseWorkspaceID, p.ProfileID, p.ID)
	if err != nil || len(preview.Expired) != 1 || preview.Expired[0] != busy {
		t.Fatalf("preview %+v %v", preview, err)
	}
	assertArchives(t, s, busy, latest)
	next := retentionBackup(t, s, p)
	assertExpired(t, busy, latest)
	assertArchives(t, s, next, replaced, extra, manual, foreign, sibling)
}

func TestBackupRetentionValidationAndPath(t *testing.T) {
	s, p := retentionFixture(t)
	old := retentionBackup(t, s, p)
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	failed, err := s.CreateDatabaseBackupFromPreset(context.Background(), directDatabaseWorkspaceID, p.ProfileID, p.ID, func(progress DatabaseBackupProgress) {
		if progress.Stage == "validating" {
			drafts, err := filepath.Glob(filepath.Join(p.Directory, "."+filepath.Base(progress.Path)+".partial-*"))
			if err != nil || len(drafts) != 1 {
				t.Fatalf("draft: %v %v", drafts, err)
			}
			if err = os.Truncate(filepath.Join(drafts[0], "database.sqlite3"), 1); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err == nil {
		t.Fatal("corrupt draft accepted")
	}
	t.Log(err)
	assertArchives(t, s, old)
	job := retentionJobs(t, s)[failed.Path]
	if job.Status != "failed" || job.Retention != nil || job.PartialPath == "" {
		t.Fatalf("failed backup incorrectly confirmed: %+v", job)
	}
	previous := retentionBackup(t, s, p)
	assertExpired(t, old)
	if info, err := os.Stat(job.PartialPath); err != nil || !info.IsDir() {
		t.Fatalf("unconfirmed draft missing: %v", err)
	}
	newDir := filepath.Join(t.TempDir(), filepath.Base(p.Directory))
	if err = os.Mkdir(newDir, 0700); err != nil {
		t.Fatal(err)
	}
	p.Directory = newDir
	p = saveRetention(t, s, p)
	moved := retentionBackup(t, s, p)
	if err = os.Rename(moved, moved+".original"); err != nil {
		t.Fatal(err)
	}
	if err = os.CopyFS(moved, os.DirFS(moved+".original")); err != nil {
		t.Fatal(err)
	}
	newer := retentionBackup(t, s, p)
	assertArchives(t, s, previous, moved, newer)
}

func retentionJobs(t *testing.T, s *Service) map[string]DatabaseBackupJob {
	t.Helper()
	rows, err := s.ListDatabaseBackupJobs()
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]DatabaseBackupJob{}
	for _, job := range rows {
		jobs[job.Path] = job
	}
	return jobs
}

func TestBackupRetentionCalendarBoundary(t *testing.T) {
	s, p := retentionFixture(t)
	before := retentionBackup(t, s, p)
	exact := retentionBackup(t, s, p)
	after := retentionBackup(t, s, p)
	// Seed the actual persisted completion times around leap-day midnight.
	midnight := time.Date(2024, 2, 29, 0, 0, 0, 0, time.Local)
	jobs := retentionJobs(t, s)
	for i, path := range []string{before, exact, after} {
		j := jobs[path]
		j.FinishedAt = midnight.Add(time.Duration(i - 1)).UTC()
		if err := s.saveDatabaseBackupJob(j); err != nil {
			t.Fatal(err)
		}
	}
	p.RetentionMode, p.RetentionValue = "days", 2
	p = saveRetention(t, s, p)
	record, err := s.retentionPreset(p.ProfileID, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := midnight.AddDate(0, 0, 1)
	report, err := s.sweepDatabaseBackups(t.Context(), record, nil, now)
	if err != nil || len(report.Expired) != 1 || report.Expired[0] != before {
		t.Fatalf("boundary preview: %+v %v", report, err)
	}
	assertArchives(t, s, before, exact, after)
	trigger := jobs[after]
	report, err = s.sweepDatabaseBackups(t.Context(), record, &trigger, now)
	if err != nil || report.Removed != 1 {
		t.Fatalf("boundary cleanup: %+v %v", report, err)
	}
	assertExpired(t, before)
	assertArchives(t, s, exact, after)
	report, err = s.sweepDatabaseBackups(t.Context(), record, &trigger, now.AddDate(0, 0, 10))
	if err != nil || report.Removed != 1 {
		t.Fatalf("last copy: %+v %v", report, err)
	}
	assertExpired(t, exact)
	assertArchives(t, s, after)
}

func TestBackupRetentionInterruptedRetry(t *testing.T) {
	s, p := retentionFixture(t)
	blocked := retentionBackup(t, s, p)
	first := retentionBackup(t, s, p)
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	if err := os.Chmod(blocked, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(blocked, 0700)
	// Root and platforms without Unix mode enforcement cannot inject EACCES.
	if err := os.WriteFile(filepath.Join(blocked, "probe"), nil, 0600); err == nil {
		t.Skip("filesystem does not enforce directory write permissions")
	}
	latest := retentionBackup(t, s, p)
	jobs := retentionJobs(t, s)
	report := jobs[latest].Retention
	if report == nil || report.Removed != 1 || report.Error == "" || jobs[blocked].CleanupState != "removing" || jobs[first].CleanupState != "removed" {
		t.Fatalf("interruption %+v", report)
	}
	t.Logf("first pass %+v", report)
	assertExpired(t, first)
	assertArchives(t, s, blocked, latest)
	if err := os.Chmod(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	retry, err := New(s.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer retry.Close()
	if _, err = retry.OpenDatabaseConnection(t.Context(), directDatabaseWorkspaceID, p.ProfileID, ""); err != nil {
		t.Fatal(err)
	}
	newest := retentionBackup(t, retry, p)
	jobs = retentionJobs(t, retry)
	report = jobs[newest].Retention
	if report == nil || report.Removed != 2 || report.Error != "" || jobs[first].CleanupBy != jobs[latest].ID || jobs[blocked].CleanupBy != jobs[newest].ID {
		t.Fatalf("retry %+v", report)
	}
	t.Logf("retry %+v", report)
	assertExpired(t, first, blocked, latest)
	assertArchives(t, retry, newest)
}

func TestBackupRetentionLiveSQLiteAndSchedule(t *testing.T) {
	s, p := retentionFixture(t)
	busy := retentionBackup(t, s, p)
	old := retentionBackup(t, s, p)
	other, err := s.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "open archive", Engine: DatabaseSQLite, LocalPath: filepath.Join(busy, "database.sqlite3")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDatabaseConnection(t.Context(), directDatabaseWorkspaceID, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	p.RetentionMode, p.RetentionValue, p.DailyAt = "count", 1, "10:30"
	now := time.Date(2030, 3, 2, 10, 30, 0, 0, time.Local)
	if _, err = s.saveDatabaseBackupPresetAt(now.Add(-time.Minute), directDatabaseWorkspaceID, p); err != nil {
		t.Fatal(err)
	}
	if err = s.runScheduledDatabaseBackups(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	assertExpired(t, old)
	pool, _, _, err := s.DatabaseSession(directDatabaseWorkspaceID, other.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	var id int
	if err = pool.QueryRow("SELECT id FROM inventory").Scan(&id); err != nil || id != 1 {
		t.Fatalf("%d %v", id, err)
	}
	if err = s.CloseDatabaseConnection(directDatabaseWorkspaceID, other.ID); err != nil {
		t.Fatal(err)
	}
	assertArchives(t, s, busy)
	next := retentionBackup(t, s, p)
	assertExpired(t, busy)
	assertArchives(t, s, next)
}

// A separate SQLite process locks the payload, without touching TermFerry's
// manifest or its in-process path registry.
func TestBackupRetentionExternalReader(t *testing.T) {
	if path := os.Getenv("TERMFERRY_RETENTION_READER"); path != "" {
		db, err := sql.Open("sqlite", sqliteDatabaseURI(path, "ro"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		var id int
		if err := tx.QueryRow("SELECT id FROM inventory").Scan(&id); err != nil {
			t.Fatal(err)
		}
		fmt.Println(id)
		bufio.NewReader(os.Stdin).ReadByte()
		return
	}
	s, p := retentionFixture(t)
	busy := retentionBackup(t, s, p)
	old := retentionBackup(t, s, p)
	reader := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBackupRetentionExternalReader$")
	reader.Env = append(os.Environ(), "TERMFERRY_RETENTION_READER="+filepath.Join(busy, "database.sqlite3"))
	in, err := reader.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := reader.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Stderr = os.Stderr
	if err = reader.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if reader.ProcessState == nil {
			in.Close()
			reader.Wait()
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "1\n" {
		t.Fatalf("external read: %q %v", line, err)
	}
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	preview, err := s.PreviewDatabaseBackupRetention(t.Context(), directDatabaseWorkspaceID, p.ProfileID, p.ID)
	if err != nil || preview.Skipped != 1 || len(preview.Expired) != 0 {
		t.Fatalf("preview with active reader: %+v %v", preview, err)
	}
	newest := retentionBackup(t, s, p)
	report := retentionJobs(t, s)[newest].Retention
	in.Close()
	if err := reader.Wait(); err != nil {
		t.Fatal(err)
	}
	if report == nil || report.Skipped != 1 || report.Removed != 1 || report.Error != "" {
		t.Fatalf("external reader not protected: %+v", report)
	}
	assertExpired(t, old)
	assertArchives(t, s, busy, newest)
	next := retentionBackup(t, s, p)
	assertExpired(t, busy, newest)
	assertArchives(t, s, next)
}

func TestBackupRetentionStalePolicyAndCancellation(t *testing.T) {
	s, p := retentionFixture(t)
	original := retentionBackup(t, s, p)
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	for _, change := range []string{"cancel", "edit", "damage"} {
		ctx, cancel := context.WithCancel(t.Context())
		result, err := s.CreateDatabaseBackupFromPreset(ctx, directDatabaseWorkspaceID, p.ProfileID, p.ID, func(progress DatabaseBackupProgress) {
			if progress.Stage != "done" {
				return
			}
			switch change {
			case "cancel":
				cancel()
			case "edit":
				edited := p
				edited.RetentionValue = 5
				saveRetention(t, s, edited)
			case "damage":
				if err := os.Truncate(filepath.Join(progress.Path, "database.sqlite3"), 16); err != nil {
					t.Fatal(err)
				}
			}
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		report := retentionJobs(t, s)[result.Path].Retention
		if report == nil || report.Removed != 0 || report.Error == "" {
			t.Fatalf("%s: %+v", change, report)
		}
		assertArchives(t, s, original)
		t.Log(change, report.Error)
		p = saveRetention(t, s, p)
	}
}

func TestBackupRetentionTwoCopies(t *testing.T) {
	s, p := retentionFixture(t)
	p.RetentionMode, p.RetentionValue = "count", 2
	p = saveRetention(t, s, p)
	oldest := retentionBackup(t, s, p)
	previous := retentionBackup(t, s, p)
	latest := retentionBackup(t, s, p)
	assertExpired(t, oldest)
	assertArchives(t, s, previous, latest)
	for _, value := range []int{-1, 0, 36501} {
		p.RetentionValue = value
		if _, err := s.SaveDatabaseBackupPreset(directDatabaseWorkspaceID, p); err == nil {
			t.Fatal("invalid retention accepted")
		}
	}
}

// Hold the policy mutex so the filesystem can change after the new package
// has been verified but before the first expired package is unlinked.
func TestBackupRetentionChangeDuringSweep(t *testing.T) {
	for _, change := range []string{"directory", "payload", "manifest", "preserved-mtime"} {
		t.Run(change, func(t *testing.T) {
			s, p := retentionFixture(t)
			old := retentionBackup(t, s, p)
			newest := retentionBackup(t, s, p)
			p.RetentionMode, p.RetentionValue = "count", 1
			p = saveRetention(t, s, p)
			record, err := s.retentionPreset(p.ProfileID, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			jobs := retentionJobs(t, s)
			trigger, candidate := jobs[newest], jobs[old]
			resolved, err := filepath.EvalSymlinks(old)
			if err != nil {
				t.Fatal(err)
			}
			s.databaseBackupPresetMu.Lock()
			done := make(chan error, 1)
			go func() {
				_, err := s.sweepDatabaseBackups(t.Context(), record, &trigger, time.Now())
				done <- err
			}()
			defer func() {
				s.databaseBackupPresetMu.Unlock()
				if err := <-done; err == nil {
					t.Error("cleanup continued with a stale backup")
				}
				assertArchives(t, s, old)
				if state := retentionJobs(t, s)[candidate.Path].CleanupState; state != "" {
					t.Errorf("unexpected cleanup state: %s", state)
				}
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, locked := databaseBackupPaths.Load(resolved); locked {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("sweep did not lock the old package")
				}
				time.Sleep(time.Millisecond)
			}
			switch change {
			case "directory":
				moved := filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(p.Directory, moved); err != nil {
					t.Fatal(err)
				}
				old = filepath.Join(moved, filepath.Base(old))
				if err := os.Mkdir(p.Directory, 0700); err != nil {
					t.Fatal(err)
				}
			case "payload":
				if err := os.Truncate(filepath.Join(newest, "database.sqlite3"), 1); err != nil {
					t.Fatal(err)
				}
			case "manifest":
				if err := os.Truncate(filepath.Join(newest, databaseBackupManifestName), 1); err != nil {
					t.Fatal(err)
				}
			case "preserved-mtime":
				path := filepath.Join(newest, "database.sqlite3")
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, make([]byte, info.Size()), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBackupRetentionRetryAfterUnlink(t *testing.T) {
	s, p := retentionFixture(t)
	old := retentionBackup(t, s, p)
	first := retentionBackup(t, s, p)
	jobs := retentionJobs(t, s)
	interrupted := jobs[old]
	interrupted.CleanupState, interrupted.CleanupBy = "removing", jobs[first].ID
	if err := s.saveDatabaseBackupJob(interrupted); err != nil {
		t.Fatal(err)
	}
	// Filesystem committed, process stopped before the final history write.
	for _, name := range []string{"database.sqlite3", databaseBackupManifestName, "."} {
		if err := os.Remove(filepath.Join(old, name)); err != nil {
			t.Fatal(err)
		}
	}
	p.RetentionMode, p.RetentionValue = "count", 1
	p = saveRetention(t, s, p)
	preview, err := s.PreviewDatabaseBackupRetention(t.Context(), directDatabaseWorkspaceID, p.ProfileID, p.ID)
	if err != nil || len(preview.Expired) != 0 || retentionJobs(t, s)[old].CleanupState != "removing" {
		t.Fatalf("preview changed history: %+v %v", preview, err)
	}
	next := retentionBackup(t, s, p)
	jobs = retentionJobs(t, s)
	if jobs[old].CleanupState != "removed" || jobs[old].CleanupBy != jobs[first].ID || jobs[old].CleanupAt == "" ||
		jobs[next].Retention == nil || jobs[next].Retention.Removed != 1 {
		t.Fatalf("retry history: %+v %+v", jobs[old], jobs[next].Retention)
	}
	assertExpired(t, old, first)
	assertArchives(t, s, next)
}

func TestBackupRetentionPartialRemoval(t *testing.T) {
	s, p := retentionFixture(t)
	resume := retentionBackup(t, s, p)
	unconfirmed := retentionBackup(t, s, p)
	previous := retentionBackup(t, s, p)
	jobs := retentionJobs(t, s)
	// Both directories contain only their manifest. Only one has a
	// recorded cleanup operation that authorizes finishing the removal.
	for _, path := range []string{resume, unconfirmed} {
		job := jobs[path]
		job.CleanupState = "removing"
		if path == resume {
			job.CleanupBy = jobs[previous].ID
		}
		if err := s.saveDatabaseBackupJob(job); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(path, "database.sqlite3")); err != nil {
			t.Fatal(err)
		}
	}
	p.RetentionMode, p.RetentionValue = "count", 2
	p = saveRetention(t, s, p)
	preview, err := s.PreviewDatabaseBackupRetention(t.Context(), directDatabaseWorkspaceID, p.ProfileID, p.ID)
	if err != nil || len(preview.Expired) != 1 || preview.Expired[0] != resume {
		t.Fatalf("partial removal preview: %+v %v", preview, err)
	}
	next := retentionBackup(t, s, p)
	assertExpired(t, resume)
	assertArchives(t, s, previous, next)
	if _, err := os.Stat(filepath.Join(unconfirmed, databaseBackupManifestName)); err != nil {
		t.Fatal(err)
	}
	jobs = retentionJobs(t, s)
	if jobs[resume].CleanupState != "removed" || jobs[next].Retention == nil || jobs[next].Retention.Removed != 1 {
		t.Fatalf("partial cleanup history: %+v %+v", jobs[resume], jobs[next].Retention)
	}
}
