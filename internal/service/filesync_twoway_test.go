package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"termferry/internal/filesync"
)

func TestTwoWaySyncPersistsCommonContentAndResolvesConflicts(t *testing.T) {
	data, left, right := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(dir, name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		// Identical sizes and timestamps must not hide competing edits.
		stamp := time.Unix(1_750_000_000, 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dir, name, want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
	write(left, "shared.txt", "000")
	write(right, "shared.txt", "000")
	write(left, "left.txt", "left")
	write(right, "right.txt", "right")
	svc, err := New(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	task, err := svc.SaveFileSyncTask(filesync.Task{Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right}, Direction: "right", Policy: "two-way"})
	if err != nil {
		t.Fatal(err)
	}
	preview := func() filesync.Preview {
		t.Helper()
		plan, err := svc.PreviewFileSync(task, nil)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	run := func(plan filesync.Preview, paths []string, decisions map[string]string) filesync.Progress {
		t.Helper()
		if _, err := svc.StartFileSync(plan.ID, paths, nil, decisions); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			progress := svc.FileSyncProgress()
			if progress.State != "running" {
				return progress
			}
			if time.Now().After(deadline) {
				t.Fatal("sync did not finish")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if result := run(preview(), []string{"left.txt", "right.txt"}, nil); result.State != "success" {
		t.Fatal(result)
	}
	check(right, "left.txt", "left")
	check(left, "right.txt", "right")
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(data)
	if err != nil {
		t.Fatal(err)
	}
	write(right, "shared.txt", "111")
	plan := preview()
	if len(plan.Changes) != 1 || plan.Changes[0].Action != "replace" || plan.Changes[0].Direction != "right" {
		t.Fatalf("expected right-only change, got %+v", plan.Changes)
	}
	// A write that preserves metadata must still invalidate an already reviewed preview.
	write(left, "shared.txt", "222")
	if result := run(plan, []string{"shared.txt"}, nil); result.State != "failed" {
		t.Fatal(result)
	}
	check(left, "shared.txt", "222")
	plan = preview()
	if len(plan.Changes) != 1 || plan.Changes[0].Action != "conflict" {
		t.Fatalf("expected a conflict, got %+v", plan.Changes)
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"shared.txt"}, nil); err == nil {
		t.Fatal("accepted unresolved conflict")
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"shared.txt"}, nil, map[string]string{"shared.txt": "both"}); err == nil {
		t.Fatal("accepted removed conflict choice")
	}
	if result := run(plan, []string{"shared.txt"}, map[string]string{"shared.txt": "left"}); result.State != "success" {
		t.Fatal(result)
	}
	check(left, "shared.txt", "222")
	check(right, "shared.txt", "222")
	if plan := preview(); len(plan.Changes) != 0 {
		t.Fatalf("unexpected changes after resolution: %+v", plan.Changes)
	}
	if err := os.Remove(filepath.Join(right, "shared.txt")); err != nil {
		t.Fatal(err)
	}
	plan = preview()
	if len(plan.Changes) != 1 || plan.Changes[0].Action != "delete" || plan.Changes[0].Direction != "right" {
		t.Fatalf("expected left-side deletion, got %+v", plan.Changes)
	}
	if result := run(plan, []string{"shared.txt"}, nil); result.State != "success" {
		t.Fatal(result)
	}
	if _, err := os.Stat(filepath.Join(left, "shared.txt")); !os.IsNotExist(err) {
		t.Fatalf("left file should be removed: %v", err)
	}
}

func TestIncrementalPreviewRequiresApprovalToOverwriteNewerTarget(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	for index, dir := range []string{left, right} {
		name := filepath.Join(dir, "report.txt")
		if err := os.WriteFile(name, []byte(dir), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1_750_000_000+int64(index), 0)
		if err := os.Chtimes(name, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	plan, err := svc.PreviewFileSync(filesync.Task{Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right}, Direction: "right", Policy: "update"}, nil)
	if err != nil || len(plan.Changes) != 1 || !plan.Changes[0].Review || plan.Changes[0].Left == nil || plan.Changes[0].Right == nil {
		t.Fatalf("expected protected comparison: %+v, %v", plan, err)
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"report.txt"}, nil); err == nil {
		t.Fatal("accepted overwrite without approval")
	}
}

func TestFileSyncPreviewReportsDirectorySizesWithinRules(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	for _, root := range []string{left, right} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(root, "docs", "shared.txt")
		if err := os.WriteFile(name, []byte("same"), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1_750_000_000, 0)
		if err := os.Chtimes(name, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(right, "docs", "nested", "new.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(right, "docs", "nested", "ignored.log"), []byte("excluded"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(right, "docs", "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	for _, policy := range []string{"update", "two-way"} {
		t.Run(policy, func(t *testing.T) {
			task, err := svc.SaveFileSyncTask(filesync.Task{
				Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
				Direction: "left", Policy: policy, Exclude: "**/*.log", SyncEmptyDirectories: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			preview, err := svc.PreviewFileSync(task, nil)
			if err != nil {
				t.Fatal(err)
			}
			history, err := svc.LastFileSyncComparison(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, dirs := range []map[string]filesync.DirectorySize{preview.Directories, history.Directories} {
				docs, nested, empty := dirs["docs"], dirs["docs/nested"], dirs["docs/empty"]
				if docs.Left == nil || *docs.Left != 4 || docs.Right == nil || *docs.Right != 7 {
					t.Fatalf("unexpected recursive totals: %+v", dirs)
				}
				if nested.Left == nil || *nested.Left != 0 || nested.Right == nil || *nested.Right != 3 {
					t.Fatalf("unexpected nested totals: %+v", dirs)
				}
				if empty.Left != nil || empty.Right == nil || *empty.Right != 0 {
					t.Fatalf("expected an absent folder on the left and an empty folder on the right: %+v", dirs)
				}
			}
		})
	}
}

func TestFileSyncDirectionReusesDirectorySnapshotAndDigests(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	for root, name := range map[string]string{left: "left.txt", right: "right.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	task, err := svc.SaveFileSyncTask(filesync.Task{
		Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
		Direction: "right", Policy: "update",
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := svc.PreviewFileSync(task, nil)
	if err != nil || len(preview.Changes) != 1 || preview.Changes[0].Path != "left.txt" {
		t.Fatalf("unexpected first preview: %+v, %v", preview, err)
	}
	expires := svc.fileSync.preview.expires
	switchTo := func(direction, policy string) {
		t.Helper()
		var err error
		task.Direction, task.Policy = direction, policy
		task, err = svc.SaveFileSyncTask(task)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.StartFileSync(preview.ID, []string{preview.Changes[0].Path}, nil); err == nil {
			t.Fatal("accepted execution with the old preview")
		}
		next, err := svc.ReplanFileSync(task, preview.ID, nil)
		if err != nil || next.ID == preview.ID || !svc.fileSync.preview.expires.Equal(expires) {
			t.Fatalf("expected a fresh plan with the original scan expiry: %+v, %v", next, err)
		}
		preview = next
	}

	// Neither the one-way reverse nor a later cached two-way plan needs to open the roots.
	offline := filepath.Join(t.TempDir(), "offline")
	if err := os.Rename(right, offline); err != nil {
		t.Fatal(err)
	}
	switchTo("left", "update")
	if len(preview.Changes) != 1 || preview.Changes[0].Path != "right.txt" {
		t.Fatalf("unexpected reversed preview: %+v", preview.Changes)
	}
	if err := os.Rename(offline, right); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(right, "after-scan.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	switchTo("left", "two-way")
	if len(preview.Changes) != 2 || !svc.fileSync.preview.snapshot.HasDigests() {
		t.Fatalf("expected digests for the original two entries: %+v", preview.Changes)
	}
	if err := os.Rename(right, offline); err != nil {
		t.Fatal(err)
	}
	switchTo("right", "update")
	switchTo("right", "two-way")
	if len(preview.Changes) != 2 {
		t.Fatalf("unexpected cached two-way preview: %+v", preview.Changes)
	}

	task.Exclude = "*.txt"
	task, err = svc.SaveFileSyncTask(task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReplanFileSync(task, preview.ID, nil); err == nil {
		t.Fatal("accepted a listing from different filter rules")
	}
}
