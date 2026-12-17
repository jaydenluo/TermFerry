package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseCleanupThroughSSH(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	workspace := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), time.Minute)
			defer stop()
			profile, err := svc.SaveDatabaseProfile(workspace.WorkspaceID, service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
				Name: "Cleanup fixture", Engine: engine, Transport: "tcp", Host: "127.0.0.1", Username: "termferry", Database: "termferry",
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, workspace.WorkspaceID, profile.ID, os.Getenv("TERMFERRY_DATABASE_E2E_"+strings.ToUpper(engine)+"_PASSWORD")); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(workspace.WorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				"CREATE TABLE tf_cleanup (id INT PRIMARY KEY, created_at DATE NOT NULL)",
				"INSERT INTO tf_cleanup VALUES (1,'2020-01-01'), (2,'2021-01-01'), (3,'2025-01-01')",
			} {
				if _, err := pool.ExecContext(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			input := service.DatabaseCleanupInput{Database: "termferry", Table: "tf_cleanup", Column: "created_at", End: "2022-01-01", Action: "delete", MaxRows: 5, BatchSize: 1}
			preview, err := svc.PreviewDatabaseCleanup(ctx, workspace.WorkspaceID, profile.ID, input)
			if err != nil || preview.ExpectedRows != 2 || len(preview.SampleKeys) != 2 || !strings.Contains(preview.Filter, "UTC") || preview.Version == "" {
				t.Fatalf("initial cleanup preview: %+v, %v", preview, err)
			}
			if _, err := pool.ExecContext(ctx, "UPDATE tf_cleanup SET created_at='2024-01-01' WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.RunDatabaseCleanup(ctx, workspace.WorkspaceID, profile.ID, preview.Version, input, nil); err == nil {
				t.Fatal("stale cleanup preview was accepted")
			}
			if _, err := pool.ExecContext(ctx, "UPDATE tf_cleanup SET created_at='2020-01-01' WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			input.Backup = &service.DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "missing", "cleanup.tfbackup"), ToolPath: "/tool-does-not-exist"}
			preview, err = svc.PreviewDatabaseCleanup(ctx, workspace.WorkspaceID, profile.ID, input)
			if err != nil || preview.BackupPath != input.Backup.Path {
				t.Fatalf("backup preview %+v %v", preview, err)
			}
			result, err := svc.RunDatabaseCleanup(ctx, workspace.WorkspaceID, profile.ID, preview.Version, input, nil)
			if err != nil || result.Status != "backup-failed" || result.DeletedRows != 0 {
				t.Fatalf("failed backup guard: %+v %v", result, err)
			}
			input.Backup = nil
			preview, err = svc.PreviewDatabaseCleanup(ctx, workspace.WorkspaceID, profile.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			operation, interrupt := context.WithCancel(ctx)
			defer interrupt()
			result, err = svc.RunDatabaseCleanup(operation, workspace.WorkspaceID, profile.ID, preview.Version, input, func(update service.DatabaseCleanupResult) {
				if update.CommittedBatches == 1 {
					interrupt()
				}
			})
			if err != nil || result.Status != "interrupted" || result.DeletedRows != 1 || result.CommittedBatches != 1 {
				t.Fatalf("partial committed cleanup: %+v %v", result, err)
			}
			var selected int
			if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM tf_cleanup").Scan(&selected); err != nil || selected != 2 {
				t.Fatalf("remaining rows %d %v", selected, err)
			}
		})
	}
}

func TestDatabaseCleanupDorisPartition(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST") == "" {
		t.Skip("requires isolated Doris fixture")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	profile := externalDorisProfile(t, svc, ws)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	pool, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE DATABASE tf_cleanup_doris",
		`CREATE TABLE tf_cleanup_doris.events (id INT NOT NULL, title VARCHAR(64)) DUPLICATE KEY(id)
 PARTITION BY RANGE(id) (PARTITION p_old VALUES LESS THAN (10), PARTITION p_keep VALUES LESS THAN (20))
 DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ("replication_num" = "1")`,
		"INSERT INTO tf_cleanup_doris.events VALUES (1,'first'), (11,'keep')",
	} {
		if _, err := pool.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	in := service.DatabaseCleanupInput{Database: "tf_cleanup_doris", Table: "events", Action: "partition", Partition: "p_old", MaxRows: 5, BatchSize: 1, Backup: &service.DatabaseBackupInput{Path: filepath.Join(t.TempDir(), "doris.tfbackup")}}
	preview := func() service.DatabaseCleanupPreview {
		p, err := svc.PreviewDatabaseCleanup(ctx, ws.WorkspaceID, profile.ID, in)
		if err != nil || p.Bounds == "" {
			t.Fatal(p, err)
		}
		return p
	}
	old := preview()
	for _, q := range []string{"ALTER TABLE tf_cleanup_doris.events DROP PARTITION p_old", `ALTER TABLE tf_cleanup_doris.events ADD PARTITION p_old VALUES [("0"),("10"))`, "INSERT INTO tf_cleanup_doris.events VALUES (2,'replacement'),(3,'replacement')"} {
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = svc.RunDatabaseCleanup(ctx, ws.WorkspaceID, profile.ID, old.Version, in, nil); err == nil {
		t.Fatal("accepted replaced partition")
	}
	p := preview()
	for p.EstimatedBytes == nil || *p.EstimatedBytes == 0 {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Second)
		p = preview()
	}
	measure := func() (int64, int64) {
		stats, err := svc.ReadDatabaseSpace(ctx, ws.WorkspaceID, profile.ID, service.DatabaseSpaceInput{Database: in.Database})
		if err != nil || stats.RecycleBytes == nil {
			t.Fatal(stats, err)
		}
		project := os.Getenv("TERMFERRY_DATABASE_E2E_COMPOSE_PROJECT")
		if !strings.HasPrefix(project, "termferry-db-fixture-") {
			t.Fatal("requires fixture project")
		}
		be, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service=doris-be", "-q").Output()
		if err != nil || len(strings.Fields(string(be))) != 1 {
			t.Fatal("Doris BE", err)
		}
		used, err := exec.CommandContext(ctx, "docker", "exec", strings.TrimSpace(string(be)), "du", "-sk", "/opt/apache-doris/be/storage").CombinedOutput()
		if err != nil {
			t.Fatal(err, string(used))
		}
		kb, err := strconv.ParseInt(strings.Fields(string(used))[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return *stats.RecycleBytes, kb * 1024
	}
	recycle, disk := measure()
	r, err := svc.RunDatabaseCleanup(ctx, ws.WorkspaceID, profile.ID, p.Version, in, nil)
	if err != nil || r.Status != "complete" || r.DroppedPartitions != 1 || p.ExpectedRows != 2 || r.BeforeBytes == nil || r.AfterBytes == nil {
		t.Fatal(r, err)
	}
	var left, kept int
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*), MIN(id) FROM tf_cleanup_doris.events").Scan(&left, &kept); err != nil || left != 1 || kept != 11 {
		t.Fatal(left, kept, err)
	}
	afterRecycle, afterDisk := measure()
	t.Logf("estimated %d rows %d B, removed %d, visible %d -> %d B, recycle %d -> %d B, in-engine free unavailable, BE storage allocation %d -> %d B", p.ExpectedRows, *p.EstimatedBytes, 3-left, *r.BeforeBytes, *r.AfterBytes, recycle, afterRecycle, disk, afterDisk)
}
