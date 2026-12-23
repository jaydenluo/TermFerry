package filesync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

func TestGlobRulesSupportCommonPatterns(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"**/*.{jpg,png}", "Images/COVER.PNG", true},
		{"report-[0-9].csv", "report-7.CSV", true},
		{"report-[!0-9].csv", "report-a.csv", true},
		{"report-[!0-9].csv", "report-7.csv", false},
		{"docs/*.md", "docs/a/b.md", false},
	}
	for _, test := range tests {
		rules, err := globRules(test.pattern)
		if err != nil {
			t.Fatalf("%s: %v", test.pattern, err)
		}
		if got := matches(rules, test.name); got != test.want {
			t.Errorf("%s against %s = %v, want %v", test.pattern, test.name, got, test.want)
		}
	}
}

func TestFilterDirectoryIncludeIncludesChildren(t *testing.T) {
	rules, err := makeFilter(Task{Include: "cache/"})
	if err != nil {
		t.Fatal(err)
	}
	if !rules.allowed("cache/index.db") || rules.allowed("other/index.db") {
		t.Fatal("directory include should include descendants only")
	}
}

func putFile(t *testing.T, dir, name, content string, mtime time.Time) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func remoteTestTree(t *testing.T, root string) RemoteTree {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	server, err := sftp.NewServer(serverConn)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve() }()
	client, err := sftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	return RemoteTree{Client: client, Root: filepath.ToSlash(root)}
}

func TestSyncBetweenSFTPEndpoints(t *testing.T) {
	leftDir, rightDir := t.TempDir(), t.TempDir()
	older, newer := time.Unix(1_750_000_000, 0), time.Unix(1_750_000_001, 0)
	putFile(t, leftDir, "docs/报告.txt", "new", newer)
	putFile(t, leftDir, "shared.txt", "source", older)
	putFile(t, rightDir, "shared.txt", "target", newer)
	putFile(t, rightDir, "extra.txt", "remove", older)
	putFile(t, rightDir, "debug/keep.log", "keep", older)

	source, target := remoteTestTree(t, leftDir), remoteTestTree(t, rightDir)
	task := Task{Policy: "update", Include: "**/*.txt", Exclude: "debug/**"}
	ctx := context.Background()
	changes, err := Compare(ctx, task, source, target)
	if err != nil || len(changes) != 1 || changes[0].Path != "docs/报告.txt" {
		t.Fatalf("incremental preview: %+v, %v", changes, err)
	}
	task.Policy = "mirror"
	changes, err = Compare(ctx, task, source, target)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	var bytes int64
	for _, change := range changes {
		actions = append(actions, fmt.Sprintf("%s:%s", change.Action, change.Path))
		if err := Apply(ctx, source, target, change, func(n int64) { bytes += n }); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"copy:docs/报告.txt", "replace:shared.txt", "delete:extra.txt"}; !slices.Equal(actions, want) || bytes != 9 {
		t.Fatalf("actions %v; bytes %d", actions, bytes)
	}
	changes, err = Compare(ctx, task, source, target)
	if err != nil || len(changes) != 0 {
		t.Fatalf("repeat preview: %+v, %v", changes, err)
	}
	if data, err := os.ReadFile(filepath.Join(rightDir, "debug/keep.log")); err != nil || string(data) != "keep" {
		t.Fatalf("excluded file changed: %s, %v", data, err)
	}
}

func TestSyncRejectsChangedTargetAndCancelledCopy(t *testing.T) {
	leftDir, rightDir := t.TempDir(), t.TempDir()
	older, newer := time.Unix(1_750_000_000, 0), time.Unix(1_750_000_001, 0)
	putFile(t, leftDir, "report.txt", "new file", newer)
	putFile(t, rightDir, "report.txt", "old file", older)
	source, _, err := OpenLocal(leftDir)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, _, err := OpenLocal(rightDir)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	ctx := context.Background()
	task := Task{Policy: "mirror"}
	changes, err := Compare(ctx, task, source, target)
	if err != nil || len(changes) != 1 {
		t.Fatalf("unexpected preview: %+v, %v", changes, err)
	}
	putFile(t, rightDir, "report.txt", "someone else's edit", newer)
	if err := Apply(ctx, source, target, changes[0], func(int64) {}); err == nil {
		t.Fatal("stale preview overwrote the changed target")
	}

	changes, err = Compare(ctx, task, source, target)
	if err != nil || len(changes) != 1 {
		t.Fatalf("unexpected second preview: %+v, %v", changes, err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := Apply(cancelCtx, source, target, changes[0], func(int64) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(rightDir, "report.txt"))
	if err != nil || string(data) != "someone else's edit" {
		t.Fatalf("target changed: %q, %v", data, err)
	}
	entries, err := os.ReadDir(rightDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected temporary files: %v, %v", entries, err)
	}
}

func TestLargeSFTPTransfer(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	data := strings.Repeat("A block for a pipelined SFTP transfer\\n", 20000)
	putFile(t, left, "large.bin", data, time.Unix(1_750_000_000, 0))
	source, target := remoteTestTree(t, left), remoteTestTree(t, right)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	changes, err := Compare(ctx, Task{Policy: "update"}, source, target)
	if err != nil || len(changes) != 1 {
		t.Fatalf("unexpected preview: %+v, %v", changes, err)
	}
	var transferred int64
	if err := Apply(ctx, source, target, changes[0], func(n int64) { transferred += n }); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(right, "large.bin"))
	if err != nil || string(file) != data || transferred != int64(len(data)) {
		t.Fatalf("transfer mismatch, wrote %d bytes, reported %d: %v", len(file), transferred, err)
	}
}

func TestSyncEmptyDirectories(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	for _, dir := range []string{"nested/empty", "excluded", "existing"} {
		if err := os.MkdirAll(filepath.Join(left, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"existing", "target-only"} {
		if err := os.Mkdir(filepath.Join(right, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	source, target := remoteTestTree(t, left), remoteTestTree(t, right)
	ctx := context.Background()
	task := Task{Policy: "mirror", Exclude: "excluded/**"}
	changes, err := Compare(ctx, task, source, target)
	if err != nil || len(changes) != 0 {
		t.Fatalf("checkbox disabled: %+v, %v", changes, err)
	}
	task.SyncEmptyDirectories = true
	changes, err = Compare(ctx, task, source, target)
	if err != nil || len(changes) != 1 || changes[0].Action != "mkdir" || changes[0].Path != "nested/empty" {
		t.Fatalf("checkbox enabled: %+v, %v", changes, err)
	}
	if err := Apply(ctx, source, target, changes[0], func(int64) {
		t.Error("creating a directory should not transfer bytes")
	}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"nested/empty", "target-only"} {
		if info, err := os.Stat(filepath.Join(right, dir)); err != nil || !info.IsDir() {
			t.Fatalf("expected target directory %s: %v", dir, err)
		}
	}
	changes, err = Compare(ctx, task, source, target)
	if err != nil || len(changes) != 0 {
		t.Fatalf("repeat preview: %+v, %v", changes, err)
	}
}
