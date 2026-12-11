package service

import (
	"context"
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

func TestRetryFileSyncRefreshesOnlyUnfinishedSelections(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	source, target := t.TempDir(), t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("done.txt", "done")
	write("retry.txt", "before")
	task, err := svc.SaveFileSyncTask(filesync.Task{Left: filesync.Endpoint{Path: source}, Right: filesync.Endpoint{Path: target}, Direction: "right", Policy: "update", Transport: "sftp"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := svc.PreviewFileSync(task, nil)
	if err != nil {
		t.Fatal(err)
	}
	write("retry.txt", "changed after preview")
	if _, err = svc.StartFileSync(plan.ID, []string{"done.txt", "retry.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	wait := func() filesync.Progress {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			p := svc.FileSyncProgress()
			if p.State != "running" {
				return p
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("sync did not finish")
		return filesync.Progress{}
	}
	failed := wait()
	if failed.State != "failed" || failed.Completed != 1 || !failed.Retryable {
		t.Fatalf("failed progress = %+v", failed)
	}
	write("done.txt", "do not retransmit this completed file")
	write("new.txt", "not selected")
	next, err := svc.RetryFileSync(failed.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == failed.ID {
		t.Fatal("retry reused stale preview")
	}
	completed := wait()
	if completed.State != "success" || completed.Completed != 1 || completed.Retryable {
		t.Fatalf("retry progress = %+v", completed)
	}
	for name, want := range map[string]string{"done.txt": "done", "retry.txt": "changed after preview"} {
		got, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("unselected file transferred: %v", err)
	}
}

func TestFileSyncExecutesDeletionOnlySelection(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	source, target := t.TempDir(), t.TempDir()
	for _, name := range []string{"remove.sh", "keep.sh"} {
		if err := os.WriteFile(filepath.Join(target, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	task, err := svc.SaveFileSyncTask(filesync.Task{Name: "delete only", Left: filesync.Endpoint{Path: source}, Right: filesync.Endpoint{Path: target}, Direction: "right", Policy: "mirror", Transport: "rsync"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := svc.PreviewFileSync(task, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartFileSync(plan.ID, []string{"remove.sh"}, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		result := svc.FileSyncProgress()
		if result.State != "running" {
			if result.State != "success" || result.Completed != 1 || result.Total != 1 {
				t.Fatalf("delete result = %+v", result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deletion did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(target, "remove.sh")); !os.IsNotExist(err) {
		t.Fatalf("selected file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "keep.sh")); err != nil {
		t.Fatalf("unselected file removed: %v", err)
	}
}

func TestFileSyncComparisonCanPauseResumeAndStop(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	task := filesync.Task{
		Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
		Direction: "right", Policy: "update",
	}

	for _, stop := range []bool{false, true} {
		reached := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := svc.PreviewFileSync(task, nil, func(update filesync.ScanProgress) {
				if update.Phase == "scanning" && update.Side == "left" && update.Current == "." {
					select {
					case <-reached:
					default:
						close(reached)
						<-release
					}
				}
			})
			done <- err
		}()
		select {
		case <-reached:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("comparison did not start")
		}
		paused := svc.SetFileSyncPaused(true, true)
		close(release)
		if !paused {
			t.Fatal("failed to pause comparison")
		}
		select {
		case err := <-done:
			t.Fatalf("comparison returned while paused: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		if stop {
			if !svc.StopFileSyncComparison() {
				t.Fatal("failed to stop paused comparison")
			}
		} else if !svc.SetFileSyncPaused(true, false) {
			t.Fatal("failed to resume comparison")
		}
		select {
		case err := <-done:
			if stop && err != context.Canceled || !stop && err != nil {
				t.Fatalf("unexpected comparison result (stop=%v): %v", stop, err)
			}
		case <-time.After(time.Second):
			t.Fatal("comparison did not exit")
		}
	}
}

func TestPausedFileSyncStopsBeforeDispatchingFiles(t *testing.T) {
	for _, stop := range []bool{false, true} {
		left, right := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(left, "report.txt"), []byte("report"), 0600); err != nil {
			t.Fatal(err)
		}
		svc, err := New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		task := filesync.Task{
			Left: filesync.Endpoint{Path: left}, Right: filesync.Endpoint{Path: right},
			Direction: "right", Policy: "update",
		}
		preview, err := svc.PreviewFileSync(task, nil)
		if err != nil || len(preview.Changes) != 1 {
			t.Fatalf("unexpected preview: %+v, %v", preview, err)
		}
		ctx, operation := filesync.NewOperation(0)
		defer operation.Stop()
		state := &svc.fileSync
		state.transfer, state.cancel = operation, operation.Stop
		state.retry = &syncRetry{task: task, remaining: map[string]string{"report.txt": "copy"}}
		state.progress = filesync.Progress{State: "running", Total: 1}
		if !svc.SetFileSyncPaused(false, true) || !svc.FileSyncProgress().Paused {
			t.Fatal("failed to pause transfer")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.runFileSync(ctx, operation.Stop, state.preview, preview.Changes, nil)
		}()
		select {
		case <-done:
			t.Fatal("transfer finished while paused")
		case <-time.After(25 * time.Millisecond):
		}
		if stop {
			svc.CancelFileSync()
		} else if !svc.SetFileSyncPaused(false, false) {
			t.Fatal("failed to resume transfer")
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("transfer did not exit")
		}
		result := svc.FileSyncProgress()
		if stop && (result.State != "cancelled" || result.Completed != 0) ||
			!stop && (result.State != "success" || result.Completed != 1) || result.Paused {
			t.Fatalf("unexpected transfer result (stop=%v): %+v", stop, result)
		}
	}
}
