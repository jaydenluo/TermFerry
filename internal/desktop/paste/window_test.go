package paste

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"termferry/internal/filesync"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestQueueAndWindow(t *testing.T) {
	base, src, dst := t.TempDir(), t.TempDir(), t.TempDir()
	var paths []string
	for _, name := range []string{"a", "b"} {
		f := filepath.Join(src, name)
		paths = append(paths, f)
		if err := os.WriteFile(f, []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	makeWindow := func() *Window {
		w := &Window{base: base, ready: make(chan struct{}, 1), job: filesync.Paste{Directory: dst, Paths: paths}}
		w.start()
		t.Cleanup(w.Cancel)
		return w
	}
	first := makeWindow()
	waitFor(t, func() bool { return first.Snapshot().Conflict != nil })
	second := makeWindow()
	second.Pause(true)
	waitFor(t, func() bool { entries, _ := os.ReadDir(filepath.Join(base, "paste-queue")); return len(entries) == 3 })
	if s := second.Snapshot(); s.Phase != "waiting" || !s.Paused {
		t.Fatal(s)
	}
	first.Cancel()
	<-first.done
	if first.Snapshot().Phase != "cancelled" {
		t.Fatal(first.Snapshot())
	}
	second.Pause(false)
	waitFor(t, func() bool { return second.Snapshot().Conflict != nil })
	id := second.Snapshot().Question
	second.Choose(id-1, "replace", true)
	if second.Snapshot().Conflict == nil {
		t.Fatal("stale conflict answer applied")
	}
	second.Choose(id, "replace", true)
	waitFor(t, func() bool { return second.Snapshot().Phase == "complete" })
	if second.Snapshot().Progress.Done != 2 {
		t.Fatal(second.Snapshot())
	}
	for _, name := range []string{"a", "b"} {
		if b, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(b) != "new" {
			t.Fatal(name, err)
		}
	}
}

func TestQueueCancelAndStaleTicket(t *testing.T) {
	base := t.TempDir()
	f, _, err := enqueue(t.Context(), filepath.Join(base, "paste-queue"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := queued(ctx, base, func() error { t.Fatal("ran out of order"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	f.Close()
	if err := queued(t.Context(), base, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(base, "paste-queue")); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
}
