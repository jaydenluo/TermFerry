package filesync

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestDirectoryUploadPreservesScopeAndOverwritesMatchingMetadata(t *testing.T) {
	local, remote := t.TempDir(), t.TempDir()
	modified := time.Unix(1_750_000_000, 0)
	putFile(t, local, "web/app.js", "new", modified)
	putFile(t, local, "web/nested/add.js", "add", modified)
	putFile(t, local, "web/nested/excluded/secret.js", "private", modified)
	putFile(t, local, "web/ignore.log", "ignored", modified)
	putFile(t, local, "outside.js", "outside", modified)
	putFile(t, remote, "web/app.js", "old", modified)
	putFile(t, remote, "web/remote-only.js", "keep", modified)
	putFile(t, remote, "outside.js", "keep", modified)
	if err := os.Mkdir(filepath.Join(local, "web", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	source, _, err := OpenLocal(local)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target := remoteTestTree(t, remote)
	task := Task{
		Policy: "mirror", Include: "**/*.js\nweb/empty/", Exclude: "web/nested/excluded/",
		SyncEmptyDirectories: true,
	}
	dirs, err := ListUploadDirectories(task, source, "web")
	if err != nil || !slices.Equal(dirs, []string{"empty", "nested"}) {
		t.Fatalf("directory list = %v, %v", dirs, err)
	}
	for _, name := range []string{"../outside", "web/nested/excluded"} {
		if _, err := ListUploadDirectories(task, source, name); err == nil {
			t.Fatalf("listed disallowed path %q", name)
		}
	}
	changes, err := PlanDirectoryUpload(t.Context(), task, source, "web", nil)
	if err != nil || len(changes) != 3 {
		t.Fatalf("plan = %+v, %v", changes, err)
	}
	// A target-only path must never appear in the plan, even with a mirror task.
	for _, change := range changes {
		if err := Apply(t.Context(), source, target, change, func(int64) {}); err != nil {
			t.Fatalf("upload %s: %v", change.Path, err)
		}
	}
	for name, want := range map[string]string{
		"web/app.js": "new", "web/nested/add.js": "add", "web/remote-only.js": "keep", "outside.js": "keep",
	} {
		if got, err := os.ReadFile(filepath.Join(remote, filepath.FromSlash(name))); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"web/ignore.log", "web/nested/excluded"} {
		if _, err := target.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should be absent: %v", name, err)
		}
	}
	if info, err := target.Lstat("web/empty"); err != nil || !info.IsDir() {
		t.Fatalf("empty directory not created: %v", err)
	}
	retry, err := PlanDirectoryUpload(t.Context(), task, source, "web", map[string]string{"web/nested/add.js": "copy"})
	if err != nil || len(retry) != 1 || retry[0].Path != "web/nested/add.js" {
		t.Fatalf("retry = %+v, %v", retry, err)
	}
	if err := Apply(t.Context(), source, target, retry[0], func(int64) {}, func(_ context.Context, _, _ string, exists bool) error {
		if !exists {
			t.Error("existing target not detected for staged transfer")
		}
		return context.Canceled
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("staged transfer cancellation = %v", err)
	}
}
