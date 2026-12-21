package filesync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGitUploadSelectionUsesWorkingTreeAndTaskRelativePaths(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "--quiet")
	now := time.Now()
	for _, name := range []string{"app/changed.js", "app/deleted.js", "outside.js"} {
		putFile(t, repo, name, "old", now.Add(-time.Minute))
	}
	putFile(t, repo, ".gitignore", "*.log\n", now)
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "fixture")
	putFile(t, repo, "app/changed.js", "stage", now)
	git("add", "app/changed.js")
	putFile(t, repo, "app/changed.js", "working version", now)
	putFile(t, repo, "app/sub/new file.js", "new", now)
	putFile(t, repo, "app/ignored.log", "ignored", now)
	putFile(t, repo, "app/excluded.js", "excluded", now)
	putFile(t, repo, "outside.js", "changed outside", now)
	if err := os.Remove(filepath.Join(repo, "app", "deleted.js")); err != nil {
		t.Fatal(err)
	}
	source, root, err := OpenLocal(filepath.Join(repo, "app"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	task := Task{Include: "**/*.js", Exclude: "excluded.js"}
	files, err := ListGitUploadFiles(t.Context(), task, source, root)
	want := []GitUploadFile{{"changed.js", "MM"}, {"sub/new file.js", "??"}}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("Git files = %+v, %v", files, err)
	}
	if _, err := PlanFileUpload(t.Context(), task, source, []string{"../outside.js", "changed.js"}); err == nil {
		t.Fatal("accepted path outside local root")
	}
	changes, err := PlanFileUpload(t.Context(), task, source, []string{files[0].Path, files[0].Path})
	if err != nil || len(changes) != 1 {
		t.Fatalf("file plan = %+v, %v", changes, err)
	}
	remote := t.TempDir()
	target := remoteTestTree(t, remote)
	if err := Apply(t.Context(), source, target, changes[0], func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(remote, "changed.js")); err != nil || string(data) != "working version" {
		t.Fatalf("remote file = %q, %v", data, err)
	}
	if _, err := target.Lstat("sub/new file.js"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected file should be absent: %v", err)
	}
}

func TestOverwriteBackupRestoresOnlyTheUploadedVersion(t *testing.T) {
	local, remote, private := t.TempDir(), t.TempDir(), t.TempDir()
	when := time.Unix(1_750_000_000, 0)
	putFile(t, local, "app.conf", "new", when)
	putFile(t, remote, "app.conf", "old", when.Add(-time.Minute))
	if err := os.Chmod(filepath.Join(remote, "app.conf"), 0640); err != nil {
		t.Fatal(err)
	}
	source, _, err := OpenLocal(local)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target := remoteTestTree(t, remote)
	changes, err := PlanFileUpload(t.Context(), Task{}, source, []string{"app.conf"})
	if err != nil {
		t.Fatal(err)
	}
	assertContent := func(want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(remote, "app.conf"))
		if err != nil || string(data) != want {
			t.Fatalf("remote = %q, %v, want %q", data, err, want)
		}
	}
	if err := ApplyWithBackup(t.Context(), source, target, changes[0], func(int64) {},
		func(ctx context.Context, target Tree, name, staged string) error {
			return errors.New("fixture backup unavailable")
		}); err == nil {
		t.Fatal("backup failure must prevent overwrite")
	}
	assertContent("old")
	output, err := os.OpenFile(filepath.Join(private, "data"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	var backup OverwriteBackup
	err = ApplyWithBackup(t.Context(), source, target, changes[0], func(int64) {},
		func(ctx context.Context, target Tree, name, staged string) error {
			saved, err := SaveOverwriteBackup(ctx, target, name, staged, output)
			backup = saved
			return err
		})
	if err := errors.Join(err, output.Close()); err != nil {
		t.Fatal(err)
	}
	assertContent("new")
	old, _, err := OpenLocal(private)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	putFile(t, remote, "app.conf", "alt", when)
	if err := RestoreOverwriteBackup(t.Context(), old, target, backup); err == nil || !strings.Contains(err.Error(), "远程文件已变更") {
		t.Fatalf("restore after independent edit = %v", err)
	}
	assertContent("alt")
	putFile(t, remote, "app.conf", "new", when)
	if err := RestoreOverwriteBackup(t.Context(), old, target, backup); err != nil {
		t.Fatal(err)
	}
	assertContent("old")
	if info, err := target.Lstat("app.conf"); err != nil || info.Mode().Perm() != 0640 || !info.ModTime().Equal(when.Add(-time.Minute)) {
		t.Fatalf("restored metadata = %v, %v", info, err)
	}
}
