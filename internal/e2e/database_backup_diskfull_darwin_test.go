package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"termferry/internal/service"
)

func newDatabaseBackupDiskFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	image := filepath.Join(base, "backup.dmg")
	mount := filepath.Join(base, "volume")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "hdiutil", "create", "-size", "32m", "-fs", "HFS+", "-nospotlight", "-volname", "TermFerryBackupTest", image).CombinedOutput(); err != nil {
		t.Fatalf("create bounded disk image: %v\n%s", err, out)
	}
	if out, err := exec.CommandContext(ctx, "hdiutil", "attach", "-nobrowse", "-noverify", "-noautoopen", "-mountpoint", mount, image).CombinedOutput(); err != nil {
		t.Fatalf("mount bounded disk image: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "hdiutil", "detach", mount).CombinedOutput(); err != nil {
			if forcedOut, forcedErr := exec.CommandContext(ctx, "hdiutil", "detach", "-force", mount).CombinedOutput(); forcedErr != nil {
				t.Errorf("detach bounded disk image: %v\n%s\nforced: %v\n%s", err, out, forcedErr, forcedOut)
			}
		}
	})
	return mount
}

func databaseFixtureAvailableSpace(t *testing.T, mount string) int64 {
	t.Helper()
	var volume, parent syscall.Statfs_t
	if err := syscall.Statfs(mount, &volume); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Statfs(filepath.Dir(mount), &parent); err != nil {
		t.Fatal(err)
	}
	if volume.Fsid == parent.Fsid || int64(volume.Blocks)*int64(volume.Bsize) > 32<<20 {
		t.Fatal("expected an isolated filesystem no larger than 32 MiB")
	}
	return int64(volume.Bavail) * int64(volume.Bsize)
}

func fillDatabaseBackupDiskFixture(t *testing.T, mount string, targetFree int64) int64 {
	t.Helper()
	remaining := databaseFixtureAvailableSpace(t, mount) - targetFree
	if remaining <= 0 {
		t.Fatal("bounded volume has insufficient room for the fixture filler")
	}
	file, err := os.OpenFile(filepath.Join(mount, "filler"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buf := make([]byte, 128<<10)
	for remaining > 0 {
		n, err := file.Write(buf[:min(remaining, int64(len(buf)))])
		if err != nil {
			t.Fatal(err)
		}
		remaining -= int64(n)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	return databaseFixtureAvailableSpace(t, mount)
}

func TestDatabaseWorkspaceBackupPreservesArchiveOnDiskFull(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DISK_FULL") != "1" {
		t.Skip("enable the isolated macOS disk image with TERMFERRY_DATABASE_E2E_DISK_FULL=1")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
		Name: "disk full backup", Engine: service.DatabasePostgres, Transport: "docker",
		ContainerID: os.Getenv("TERMFERRY_DATABASE_E2E_POSTGRES18_DOCKER_ID"), Username: "termferry", Database: "termferry",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, os.Getenv("TERMFERRY_DATABASE_E2E_POSTGRES_PASSWORD")); err != nil {
		t.Fatal(err)
	}
	database, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, "CREATE TABLE disk_full_backup (id integer PRIMARY KEY, payload text)"); err != nil {
		t.Fatal(err)
	}
	mount := newDatabaseBackupDiskFixture(t)
	path := filepath.Join(mount, "previous.tfbackup")
	input := service.DatabaseBackupInput{Path: path, Schema: "public", Tables: []string{"disk_full_backup"}}
	previous, err := svc.CreateDatabaseBackup(ctx, ws.WorkspaceID, profile.ID, input, nil)
	if err != nil || len(previous.Manifest.Files) != 1 {
		t.Fatalf("initial backup: %+v, %v", previous, err)
	}
	const rows = 6000
	if _, err := database.ExecContext(ctx, `INSERT INTO disk_full_backup
		SELECT id, string_agg(gen_random_uuid()::text, '')
		FROM generate_series(1, $1) AS ids(id) CROSS JOIN generate_series(1, 32) GROUP BY id`, rows); err != nil {
		t.Fatal(err)
	}
	available := fillDatabaseBackupDiskFixture(t, mount, 512<<10)
	if available < 256<<10 || available > 512<<10 {
		t.Fatalf("expected 256–512 KiB available to write an actual partial payload, got %d bytes", available)
	}
	input.Overwrite = true
	result, err := svc.CreateDatabaseBackup(ctx, ws.WorkspaceID, profile.ID, input, nil)
	if !errors.Is(err, syscall.ENOSPC) || result.PartialPath == "" {
		t.Fatalf("expected filesystem ENOSPC and partial result, got %+v: %v", result, err)
	}
	partial, err := os.Stat(filepath.Join(result.PartialPath, previous.Manifest.Files[0].Name))
	if err != nil || partial.Size() < 128<<10 {
		t.Fatalf("expected partial data written before disk filled: %v, %v", partial, err)
	}
	manifest, err := svc.VerifyDatabaseBackup(ctx, path)
	if err != nil || len(manifest.Files) != 1 || manifest.Files[0] != previous.Manifest.Files[0] {
		t.Fatalf("completed archive failed post-error verification: %+v, %v", manifest, err)
	}
	jobs, err := svc.ListDatabaseBackupJobs()
	if err != nil || len(jobs) != 2 || jobs[0].Status != "failed" || jobs[0].Stage != "dumping" ||
		jobs[0].PartialPath != result.PartialPath || !strings.Contains(jobs[0].Error, syscall.ENOSPC.Error()) {
		t.Fatalf("disk-full failure was not recorded: %+v, %v", jobs, err)
	}
	t.Logf("filesystem returned ENOSPC with %d bytes initially free and %d bytes written; prior SHA-256 verified: %s", available, partial.Size(), manifest.Files[0].SHA256)
}
