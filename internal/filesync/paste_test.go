package filesync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func pasteWrite(t *testing.T, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}
func pasteCheck(t *testing.T, name, content string) {
	t.Helper()
	if data, err := os.ReadFile(name); err != nil || string(data) != content {
		t.Fatalf("%s: %q %v", name, data, err)
	}
}

func TestPasteMerge(t *testing.T) {
	dst := t.TempDir()
	src := filepath.Join(t.TempDir(), "项目 A")
	if err := os.MkdirAll(filepath.Join(src, "空目录"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"skip", "replace", "newer", "older", "equal"} {
		from := pasteWrite(t, filepath.Join(src, "sub", name), "source")
		to := pasteWrite(t, filepath.Join(dst, "项目 A/sub", name), "target")
		a, b := time.Unix(1700000000, 0), time.Unix(1700000000, 0)
		switch name {
		case "newer":
			a = a.Add(time.Hour)
		case "older":
			b = b.Add(time.Hour)
		}
		if err := os.Chtimes(from, a, a); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(to, b, b); err != nil {
			t.Fatal(err)
		}
	}
	keep := pasteWrite(t, filepath.Join(dst, "项目 A/unique"), "keep")
	other := pasteWrite(t, filepath.Join(t.TempDir(), "other"), "plus")
	var last PasteProgress
	p := Paste{Paths: []string{src, other, other}, Directory: dst, Verify: true, Update: func(s PasteProgress) { last = s }, Decide: func(c PasteConflict) string {
		switch filepath.Base(c.Name) {
		case "skip":
			return "skip"
		case "replace":
			return "replace"
		default:
			return "newer"
		}
	}}
	if err := p.Run(t.Context()); err != nil {
		t.Fatal(err, last)
	}
	if last.Done != 3 || last.Files != 6 || last.Skipped != 3 || last.Total != 16 || last.Bytes != 16 {
		t.Fatal(last)
	}
	for _, name := range []string{"skip", "replace", "newer", "older", "equal"} {
		want := "target"
		if name == "replace" || name == "newer" {
			want = "source"
		}
		pasteCheck(t, filepath.Join(dst, "项目 A/sub", name), want)
		pasteCheck(t, filepath.Join(src, "sub", name), "source")
	}
	pasteCheck(t, keep, "keep")
	pasteCheck(t, filepath.Join(dst, "other"), "plus")
	if fi, err := os.Stat(filepath.Join(dst, "项目 A/空目录")); err != nil || !fi.IsDir() {
		t.Fatal(err)
	}
}

func TestPasteCancelChangeAndRetry(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	x := pasteWrite(t, filepath.Join(src, "a"), "copy")
	y := pasteWrite(t, filepath.Join(src, "b"), "copy2")
	target := pasteWrite(t, filepath.Join(dst, "a"), "original")
	p := Paste{Paths: []string{x, y}, Directory: dst, Decide: func(PasteConflict) string { return "cancel" }}
	if err := p.Run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	pasteCheck(t, target, "original")
	p.Decide = func(PasteConflict) string { pasteWrite(t, target, "externally changed"); return "replace" }
	if err := p.Run(t.Context()); err == nil {
		t.Fatal("overwrote concurrent change")
	}
	pasteCheck(t, target, "externally changed")
	pasteCheck(t, filepath.Join(dst, "b"), "copy2")
	pasteWrite(t, filepath.Join(dst, "b"), "do not retry")
	p.Decide = func(c PasteConflict) string {
		if c.Name != "a" {
			t.Fatalf("repeated successful file: %q", c.Name)
		}
		return "replace"
	}
	if err := p.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	pasteCheck(t, target, "copy")
	pasteCheck(t, filepath.Join(dst, "b"), "do not retry")
}

func TestPasteRejectUnsafeTargets(t *testing.T) {
	root := t.TempDir()
	f := pasteWrite(t, filepath.Join(root, "dir/sub/file"), "data")
	for _, dst := range []string{root, filepath.Join(root, "dir"), filepath.Dir(f)} {
		job := Paste{Paths: []string{filepath.Join(root, "dir")}, Directory: dst}
		if err := job.Run(t.Context()); err == nil {
			t.Fatal("accepted recursive target", dst)
		}
	}
	ext := t.TempDir()
	dest := t.TempDir()
	if err := os.Symlink(ext, filepath.Join(dest, "dir")); err != nil {
		t.Skip(err)
	}
	job := Paste{Paths: []string{filepath.Join(root, "dir")}, Directory: dest}
	if err := job.Run(t.Context()); err == nil {
		t.Fatal("accepted symlink")
	}
	if entries, err := os.ReadDir(ext); err != nil || len(entries) != 0 {
		t.Fatal("escaped target")
	}
}

func TestPasteCannotOverwriteAnotherSource(t *testing.T) {
	dst := t.TempDir()
	selected := pasteWrite(t, filepath.Join(dst, "folder", "original"), "old")
	folder := filepath.Join(t.TempDir(), "folder")
	pasteWrite(t, filepath.Join(folder, "original"), "new")
	job := Paste{Paths: []string{folder, selected}, Directory: dst, Decide: func(PasteConflict) string { return "replace" }}
	if err := job.Run(t.Context()); err == nil {
		t.Fatal("allowed overlapping sources")
	}
	pasteCheck(t, selected, "old")
}

func TestPasteNestedSelection(t *testing.T) {
	dst := t.TempDir()
	folder := filepath.Join(t.TempDir(), "folder")
	child := pasteWrite(t, filepath.Join(folder, "original"), "data")
	job := Paste{Paths: []string{child, folder}, Directory: dst}
	if err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	pasteCheck(t, filepath.Join(dst, "folder", "original"), "data")
	if _, err := os.Stat(filepath.Join(dst, "original")); !os.IsNotExist(err) {
		t.Fatal("duplicate child")
	}
}
