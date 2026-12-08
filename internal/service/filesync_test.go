package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"termferry/internal/filesync"
)

func TestFileSyncPreviewReportsMissingDirectory(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	left := t.TempDir()
	right := filepath.Join(t.TempDir(), "missing")
	_, err = svc.PreviewFileSync(filesync.Task{
		Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
		Direction: "right", Policy: "update",
	}, nil)
	if want := "打开右侧目录失败，目录「" + right + "」不存在"; err == nil || err.Error() != want {
		t.Fatalf("preview error = %v, want %q", err, want)
	}
}

func TestSavedFileSyncRunsInSelectedDirection(t *testing.T) {
	data, left, right := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(right, "report.txt"), []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	draft := filesync.Task{
		Name: "  ", Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
		Direction: "left", Policy: "update",
	}
	plan, err := svc.PreviewFileSync(draft, nil)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("preview without a name = %+v, %v", plan, err)
	}
	task, err := svc.SaveFileSyncTask(draft)
	if err != nil {
		t.Fatal(err)
	}
	wantName := "本机 · " + filepath.Base(right) + " → 本机 · " + filepath.Base(left)
	if task.Name != wantName {
		t.Fatalf("task name = %q, want %q", task.Name, wantName)
	}
	plan, err = svc.PreviewFileSync(task, nil)
	if err != nil || len(plan.Changes) != 1 || plan.Changes[0].Path != "report.txt" {
		t.Fatalf("preview = %+v, %v", plan, err)
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"unreviewed.txt"}, nil); err == nil {
		t.Fatal("accepted a path outside the preview")
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"report.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		progress := svc.FileSyncProgress()
		if progress.State != "running" || time.Now().After(deadline) {
			if progress.State != "success" || progress.Completed != 1 || progress.Bytes != 6 {
				t.Fatalf("progress = %+v", progress)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if result, err := os.ReadFile(filepath.Join(left, "report.txt")); err != nil || string(result) != "report" {
		t.Fatalf("left file = %q, %v", result, err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(data)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := svc.ListFileSyncTasks()
	if err != nil || len(tasks) != 1 || tasks[0].ID != task.ID || tasks[0].Name != wantName || tasks[0].LastResult != "success" {
		t.Fatalf("saved tasks = %+v, %v", tasks, err)
	}
	comparison, err := svc.LastFileSyncComparison(task.ID)
	if err != nil || comparison.ComparedAt == "" || comparison.Direction != "left" ||
		comparison.LeftRoot != plan.LeftRoot || comparison.RightRoot != plan.RightRoot ||
		len(comparison.Changes) != 1 || comparison.Changes[0].Path != "report.txt" {
		t.Fatalf("comparison after reopen = %+v, %v", comparison, err)
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"report.txt"}, nil); err == nil {
		t.Fatal("accepted a preview from the previous app session")
	}
	if err := svc.DeleteFileSyncTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if deleted, err := svc.LastFileSyncComparison(task.ID); err != nil || deleted.ComparedAt != "" {
		t.Fatalf("comparison after task deletion = %+v, %v", deleted, err)
	}
}
