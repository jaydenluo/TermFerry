package service

import (
	"context"
	"database/sql"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var cleanupLocal = flag.Bool("cleanup-local", false, "run cleanup on disposable PostgreSQL and MySQL servers")

func cleanupFixture(t *testing.T, engine string) (*Service, string, *sql.DB) {
	t.Helper()
	if !*cleanupLocal {
		t.Skip("use -args -cleanup-local to start isolated servers")
	}
	port := startCellEditFixture(t, engine)
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	user, pw := "termferry", ""
	if engine == DatabaseMySQL {
		user, pw = "root", "fixture-local-only"
	}
	profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "cleanup", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: "termferry"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.OpenDatabaseConnection(t.Context(), directDatabaseWorkspaceID, profile.ID, pw); err != nil {
		t.Fatal(err)
	}
	pool, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, "termferry")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE TABLE events (id int primary key, ts date, payload varchar(200))", "INSERT INTO events VALUES (1,'2020-01-01','old'),(2,'2020-01-02','old'),(3,'2020-01-03','keep'),(4,'2019-12-31','keep')"} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return svc, profile.ID, pool
}

func cleanupRange() DatabaseCleanupInput {
	return DatabaseCleanupInput{Database: "termferry", Table: "events", Action: "delete", Column: "ts", Start: "2020-01-01", End: "2020-01-03", MaxRows: 2, BatchSize: 1}
}

func TestCleanupLocalGuards(t *testing.T) {
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			svc, id, db := cleanupFixture(t, engine)
			ctx, ws := t.Context(), directDatabaseWorkspaceID
			in := cleanupRange()
			preview := func() string {
				p, err := svc.PreviewDatabaseCleanup(ctx, ws, id, in)
				if err != nil || p.ExpectedRows != 2 || len(p.SampleKeys[0]) != 1 {
					t.Fatalf("preview %+v %v", p, err)
				}
				return p.Version
			}
			v := preview()
			if _, err := db.Exec("UPDATE events SET payload='changed' WHERE id=2"); err != nil {
				t.Fatal(err)
			}
			if r, err := svc.RunDatabaseCleanup(ctx, ws, id, v, in, nil); err == nil {
				t.Fatalf("stale row accepted %+v", r)
			}
			in.Backup = &DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "bad.tfbackup"), ToolPath: "/missing/pg_dump"}
			r, err := svc.RunDatabaseCleanup(ctx, ws, id, preview(), in, nil)
			if err != nil || r.Status != "backup-failed" || r.Message == "" || r.DeletedRows != 0 {
				t.Fatalf("backup failure %+v %v", r, err)
			}
			t.Log(r.Message)
			if engine == DatabasePostgres {
				in.Backup.ToolPath = ""
				r, err = svc.RunDatabaseCleanup(ctx, ws, id, preview(), in, func(p DatabaseCleanupResult) {
					if p.Status == "verifying" {
						if err := os.Truncate(filepath.Join(p.BackupPath, databaseBackupPayloadName(engine)), 0); err != nil {
							t.Fatal(err)
						}
					}
				})
				if err != nil || r.Status != "backup-failed" || r.Message == "" || r.DeletedRows != 0 {
					t.Fatalf("corrupt archive %+v %v", r, err)
				}
				t.Log(r.Message)
			}
			in.Backup = &DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "changed.tfbackup")}
			if engine == DatabaseMySQL && *cellEditMySQLBin != "" {
				in.Backup.ToolPath = filepath.Join(*cellEditMySQLBin, "mysqldump")
			}
			r, err = svc.RunDatabaseCleanup(ctx, ws, id, preview(), in, func(p DatabaseCleanupResult) {
				if p.Status == "verifying" {
					if _, err := db.Exec("UPDATE events SET payload='postdump' WHERE id=2"); err != nil {
						t.Fatal(err)
					}
				}
			})
			if err != nil || r.Status != "stale" || r.DeletedRows != 0 {
				t.Fatalf("changed during backup %+v %v", r, err)
			}
			in.Backup = nil
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			r, err = svc.RunDatabaseCleanup(run, ws, id, preview(), in, func(p DatabaseCleanupResult) {
				if p.CommittedBatches == 1 {
					cancel()
				}
			})
			if err != nil || r.Status != "interrupted" || r.DeletedRows != 1 || r.CommittedBatches != 1 {
				t.Fatalf("cancel %+v %v", r, err)
			}
			if _, err := db.Exec("INSERT INTO events VALUES (1,'2020-01-01','other')"); err != nil {
				t.Fatal(err)
			}
			r, err = svc.RunDatabaseCleanup(ctx, ws, id, preview(), in, func(p DatabaseCleanupResult) {
				if p.CommittedBatches == 1 {
					if _, err := db.Exec("UPDATE events SET payload='later' WHERE id=2"); err != nil {
						t.Fatal(err)
					}
				}
			})
			if err != nil || r.Status != "failed" || r.DeletedRows != 1 || r.Message == "" {
				t.Fatalf("changed between batches %+v %v", r, err)
			}
			var left int
			if err := db.QueryRow("SELECT COUNT(*) FROM events WHERE id IN (2,3,4)").Scan(&left); err != nil || left != 3 {
				t.Fatalf("left %d: %v", left, err)
			}
		})
	}
}

func TestCleanupLocalSchedule(t *testing.T) {
	svc, id, db := cleanupFixture(t, DatabasePostgres)
	ctx, ws := t.Context(), directDatabaseWorkspaceID
	execute := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	execute("CREATE EXTENSION pgstattuple")
	execute("INSERT INTO events SELECT i,'2020-01-02',repeat('a',180) FROM generate_series(5,204) i")
	execute("CHECKPOINT")
	in := cleanupRange()
	in.MaxRows, in.BatchSize = 201, 50
	in.Backup = &DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "schedule.tfbackup")}
	at := time.Date(2032, 1, 1, 9, 5, 0, 0, time.Local)
	preview, err := svc.PreviewDatabaseCleanup(ctx, ws, id, in)
	if err != nil || !preview.AtLeast || preview.ExpectedRows != 201 || preview.EstimatedBytes == nil || *preview.EstimatedBytes == 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	save := func(v string, rule DatabaseCleanupInput) error {
		return svc.scheduleCleanupAt(ctx, at.Add(-time.Minute), ws, id, v, rule, "09:05")
	}
	altered := in
	altered.End = "2020-01-04"
	if save(preview.Version, altered) == nil {
		t.Fatal("accepted changed end")
	}
	if err := save(preview.Version, in); err != nil {
		t.Fatal(err)
	}
	if save(preview.Version, in) == nil {
		t.Fatal("duplicate schedule")
	}
	list := func() DatabaseCleanupSchedule {
		t.Helper()
		rows, err := svc.ListDatabaseCleanupSchedules(id)
		if err != nil || len(rows) != 1 {
			t.Fatalf("list %+v %v", rows, err)
		}
		return rows[0]
	}
	run := func(when time.Time) {
		t.Helper()
		if err := svc.runScheduledCleanups(ctx, when); err != nil {
			t.Fatal(err)
		}
	}
	run(at.Add(-time.Minute))
	if list().LastRun != "" {
		t.Fatal("ran early")
	}
	var file string
	if err := db.QueryRow("SELECT current_setting('data_directory') || '/' || pg_relation_filepath('events')").Scan(&file); err != nil {
		t.Fatal(err)
	}
	allocated := func() int64 {
		out, err := exec.Command("du", "-k", file).Output()
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.ParseInt(strings.Fields(string(out))[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n * 1024
	}
	before := allocated()
	run(at)
	r := list().Result
	if r.Status != "complete" || r.CommittedBatches != 5 || r.DeletedRows != 201 || r.PlannedRows != 201 || r.BeforeFreeBytes == nil || r.AfterFreeBytes == nil || r.BeforeBytes == nil || r.AfterBytes == nil {
		t.Fatalf("result %+v", r)
	}
	if m, err := svc.VerifyDatabaseBackup(ctx, r.BackupPath); err != nil || m.Tables[0] != "events" {
		t.Fatalf("backup %v %v", m, err)
	}
	execute("CHECKPOINT")
	t.Logf("expected %d rows %d B, deleted %d in %d batches, relation %d -> %d B, heap free %d -> %d B, heap disk allocation %d -> %d B", preview.ExpectedRows, *preview.EstimatedBytes, r.DeletedRows, r.CommittedBatches, *r.BeforeBytes, *r.AfterBytes, *r.BeforeFreeBytes, *r.AfterFreeBytes, before, allocated())
	run(at)
	if list().Result.BackupPath != r.BackupPath {
		t.Fatal("repeated slot")
	}
	var left int
	if err := db.QueryRow("SELECT count(*) FROM events WHERE id IN (3,4,204)").Scan(&left); err != nil || left != 3 {
		t.Fatalf("boundary %d %v", left, err)
	}
	execute("VACUUM events")
	var free int64
	if err := db.QueryRow("SELECT free_space FROM pgstattuple('events')").Scan(&free); err != nil {
		t.Fatal(err)
	}
	t.Logf("after VACUUM heap free %d B, disk allocation %d B", free, allocated())
	if err := svc.CloseDatabaseConnection(ws, id); err != nil {
		t.Fatal(err)
	}
	run(at.AddDate(0, 0, 1))
	if _, err := svc.OpenDatabaseConnection(ctx, ws, id, ""); err != nil {
		t.Fatal(err)
	}
	db, _, _, err = svc.DatabaseSession(ws, id, in.Database)
	if err != nil {
		t.Fatal(err)
	}
	if n := list().Result; n.DeletedRows != 1 || n.Status != "complete" || n.BackupPath == r.BackupPath {
		t.Fatalf("second day %+v", n)
	}
	execute("DROP TABLE events")
	execute("CREATE TABLE events (id int primary key, ts date, payload varchar(200))")
	execute("INSERT INTO events VALUES (1,'2020-01-01','new')")
	run(at.AddDate(0, 0, 2))
	if s := list(); s.NextRun != "" || s.Result.Status != "failed" || s.LastFailure == "" {
		t.Fatalf("replaced table %+v", s)
	} else {
		t.Log(s.LastFailure)
	}
}

func TestCleanupLocalStop(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "changed-rule"}[change], func(t *testing.T) {
			svc, id, db := cleanupFixture(t, DatabasePostgres)
			ctx, ws := t.Context(), directDatabaseWorkspaceID
			in := cleanupRange()
			at := time.Date(2032, 1, 1, 9, 5, 0, 0, time.Local)
			preview, err := svc.PreviewDatabaseCleanup(ctx, ws, id, in)
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.scheduleCleanupAt(ctx, at.Add(-time.Minute), ws, id, preview.Version, in, "09:05"); err != nil {
				t.Fatal(err)
			}
			rules, err := svc.ListDatabaseCleanupSchedules(id)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec("SELECT * FROM events FOR UPDATE"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- svc.runScheduledCleanups(ctx, at) }()
			deadline := time.Now().Add(10 * time.Second)
			for {
				var locked bool
				if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'DELETE FROM%')").Scan(&locked); err != nil {
					t.Fatal(err)
				}
				if locked {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("cleanup not waiting on lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			want := "interrupted"
			if change {
				want = "failed"
				// Simulate a second process editing this rule while DELETE waits for a lock.
				if _, err := svc.db.SQL().Exec("UPDATE database_cleanup_rules SET rule=CAST(rule || ' ' AS BLOB) WHERE id=?", rules[0].ID); err != nil {
					t.Fatal(err)
				}
				tx.Rollback()
			} else if err := svc.StopDatabaseCleanupSchedule(id, rules[0].ID, false); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			tx.Rollback()
			rules, err = svc.ListDatabaseCleanupSchedules(id)
			if err != nil || rules[0].Result.Status != want || rules[0].NextRun != "" || rules[0].LastFailure == "" {
				t.Fatalf("interrupt %+v %v", rules, err)
			}
			var count int
			if err := db.QueryRow("SELECT COUNT(*) FROM events").Scan(&count); err != nil || count != 4 {
				t.Fatal(count, err)
			}
		})
	}
}

func TestCleanupLocalScheduleFailure(t *testing.T) {
	svc, id, db := cleanupFixture(t, DatabasePostgres)
	ctx, ws := t.Context(), directDatabaseWorkspaceID
	in := cleanupRange()
	in.Backup = &DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "guard.tfbackup"), ToolPath: "/missing/pg_dump"}
	at := time.Date(2032, 1, 1, 9, 5, 0, 0, time.Local)
	p, err := svc.PreviewDatabaseCleanup(ctx, ws, id, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.scheduleCleanupAt(ctx, at.Add(-time.Minute), ws, id, p.Version, in, "09:05"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunDatabaseCleanup(ctx, ws, id, p.Version, in, nil); err == nil {
		t.Fatal("accepted previous session")
	}
	db, _, _, err = svc.DatabaseSession(ws, id, in.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.runScheduledCleanups(ctx, at); err != nil {
		t.Fatal(err)
	}
	rules, err := svc.ListDatabaseCleanupSchedules(id)
	if err != nil || len(rules) != 1 || rules[0].LastFailure == "" || rules[0].NextRun != "" || rules[0].Result.Status != "backup-failed" {
		t.Fatal(rules, err)
	}
	t.Log(rules[0].LastFailure)
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM events").Scan(&count); err != nil || count != 4 {
		t.Fatal(count, err)
	}
}
