package filesync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalCopyScheduling(t *testing.T) {
	ssd := diskInfo{"v1", "disk0", solidState}
	partition := diskInfo{"v2", "disk0", solidState}
	other := diskInfo{"v3", "disk1", solidState}
	hdd := diskInfo{"v4", "disk2", rotatingDisk}
	for _, tc := range []struct {
		name         string
		a, b         diskInfo
		count, large int
		want         localCopyPlan
	}{
		{"same volume", ssd, ssd, 100, 0, localCopyPlan{8, 1, true}},
		{"two partitions", ssd, partition, 100, 0, localCopyPlan{8, 1, false}},
		{"two SSDs", ssd, other, 100, 0, localCopyPlan{12, 1, false}},
		{"single large", ssd, other, 1, 1, localCopyPlan{1, 2, false}},
		{"mixed", ssd, partition, 100, 1, localCopyPlan{2, 2, false}},
		{"many large", ssd, other, 50, 50, localCopyPlan{4, 1, false}},
		{"mechanical", hdd, hdd, 100, 0, localCopyPlan{1, 1, true}},
		{"slow destination", ssd, hdd, 100, 1, localCopyPlan{1, 1, false}},
		{"unknown", diskInfo{}, diskInfo{}, 3, 1, localCopyPlan{2, 1, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := chooseLocalCopy(tc.a, tc.b, tc.count, tc.large); got != tc.want {
				t.Fatalf("plan %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLocalCopyParallelRanges(t *testing.T) {
	tree, _, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	data := make([]byte, 2*copyBlock+371)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if err := tree.root.WriteFile("input", data, 0600); err != nil {
		t.Fatal(err)
	}
	in, err := tree.root.Open("input")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := tree.root.Create("output")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	var total int64
	if err := copyLocalData(t.Context(), in, out, int64(len(data)), 2, func(n int64) { total += n }); err != nil {
		t.Fatal(err)
	}
	got, err := tree.root.ReadFile("output")
	if err != nil || !bytes.Equal(data, got) || total != int64(len(data)) {
		t.Fatalf("incorrect copy, reported %d bytes: %v", total, err)
	}
	if err := copyLocalData(t.Context(), in, out, int64(len(data)+1), 2, func(int64) {}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short read: %v", err)
	}
}

func TestLocalCopyApplyAndCancel(t *testing.T) {
	src, left, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, right, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	data := bytes.Repeat([]byte("termferry"), 256<<10)
	if err := src.root.WriteFile("file", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := dst.root.WriteFile("file", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	changes, err := Compare(t.Context(), Task{Policy: "mirror"}, src, dst)
	if err != nil || len(changes) != 1 {
		t.Fatalf("compare %+v: %v", changes, err)
	}
	ctx, op := NewOperation(0)
	defer op.Stop()
	// Force streaming so the test exercises an actual mid-file pause even on APFS.
	ctx = context.WithValue(ctx, localPlanKey{}, localCopyPlan{workers: 1, lanes: 1})
	paused := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Apply(ctx, src, dst, changes[0], func(int64) {
			if op.SetPaused(true) {
				select {
				case <-paused:
				default:
					close(paused)
				}
			}
		})
	}()
	select {
	case <-paused:
	case <-time.After(3 * time.Second):
		t.Fatal("no progress")
	}
	select {
	case err := <-done:
		t.Fatalf("finished while paused: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	op.Stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled copy returned %v", err)
	}
	entries, err := dst.ReadDir(".")
	if err != nil || len(entries) != 1 {
		t.Fatalf("staging files left: %v, %v", entries, err)
	}
	if got, err := dst.root.ReadFile("file"); err != nil || string(got) != "old" {
		t.Fatalf("original overwritten: %v", err)
	}
	ctx, workers := WithLocalCopy(t.Context(), left, right, changes)
	var total int64
	if err := Apply(ctx, src, dst, changes[0], func(n int64) { total += n }); err != nil {
		t.Fatal(err)
	}
	if workers != 1 || total != int64(len(data)) {
		t.Fatalf("workers=%d total=%d", workers, total)
	}
	if err := os.WriteFile(filepath.Join(left, "file"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := dst.root.ReadFile("file"); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("destination should be independent: %v", err)
	}
}
