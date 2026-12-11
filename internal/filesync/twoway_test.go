package filesync

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTwoWaySyncResolvesSFTPConflictAndRespectsFilters(t *testing.T) {
	leftDir, rightDir := t.TempDir(), t.TempDir()
	stamp := time.Unix(1_750_000_000, 0)
	putFile(t, leftDir, "config.txt", "left", stamp)
	putFile(t, rightDir, "config.txt", "right", stamp)
	putFile(t, leftDir, "excluded/keep.txt", "keep", stamp)
	task := Task{Policy: "two-way", Exclude: "excluded"}
	left, right := remoteTestTree(t, leftDir), remoteTestTree(t, rightDir)
	snapshot, err := ScanForPreview(t.Context(), task, left, right)
	if err != nil {
		t.Fatal(err)
	}
	changes, _, _, _, err := snapshot.CompareTwoWay(t.Context(), left, right, nil)
	if err != nil || len(changes) != 1 || changes[0].Action != "conflict" {
		t.Fatalf("unexpected preview: %+v, %v", changes, err)
	}
	resolved, err := changes[0].Resolve("right")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyResolved(t.Context(), right, left, resolved, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(leftDir, "config.txt"))
	if err != nil || string(got) != "right" {
		t.Fatalf("left version: %q, %v", got, err)
	}
}
