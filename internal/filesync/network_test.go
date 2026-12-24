package filesync

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNetworkRoutesOnLoopback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	for _, tc := range []struct {
		name, transport, method string
		src, dst, same, deny    bool
	}{
		{"archive upload", "auto", "gzip", false, true, false, false},
		{"archive download", "auto", "gzip", true, false, false, false},
		{"rsync upload", "rsync", "rsync", false, true, false, false},
		{"rsync download", "rsync", "rsync", true, false, false, false},
		{"direct batch", "auto", "direct", true, true, false, false},
		{"direct fallback", "auto", "relay", true, true, false, true},
		{"same host", "auto", "server", true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			bin, err := findRsync(ctx)
			if tc.transport == "rsync" || tc.method == "direct" || tc.deny {
				if err != nil {
					t.Skip(err)
				}
				if _, err = exec.LookPath("ssh"); err != nil {
					t.Skip(err)
				}
			}
			a, b := t.TempDir(), t.TempDir()
			from, to := RsyncEndpoint{Root: a}, RsyncEndpoint{Root: b}
			var source, target Tree
			if tc.src {
				from = loopbackRsyncHost(t, bin, a)
				source = remoteTestTree(t, a)
			} else {
				tree, _, err := OpenLocal(a)
				if err != nil {
					t.Fatal(err)
				}
				defer tree.Close()
				source = tree
			}
			if tc.dst {
				to = loopbackRsyncHost(t, bin, b, tc.deny)
				target = remoteTestTree(t, b)
			} else {
				tree, _, err := OpenLocal(b)
				if err != nil {
					t.Fatal(err)
				}
				defer tree.Close()
				target = tree
			}
			payload := strings.Repeat("abcde", 1000)
			now := time.Unix(1750000000, 0)
			for i := 0; i < 13; i++ {
				putFile(t, a, fmt.Sprintf("docs/-x '%02d [new].txt", i), payload, now)
			}
			putFile(t, a, "docs/unselected.txt", "private", now)
			putFile(t, b, "docs/-x '00 [new].txt", "old", now.Add(-time.Hour))
			changes, err := Compare(ctx, Task{Policy: "mirror", Exclude: "docs/unselected.txt"}, source, target)
			if err != nil || len(changes) != 13 {
				t.Fatalf("%v %v", len(changes), err)
			}
			method := ""
			net := &NetworkPlan{RTT: 15 * time.Millisecond, OnMethod: func(s string) { method = s }}
			ctx = WithNetwork(ctx, net)
			route := NewRoute(from, to, tc.transport, tc.same, net)
			defer route.Close()
			n := route.BatchSize(changes)
			if tc.same && n != 1 || !tc.same && n != 13 {
				t.Fatalf("batch size=%d", n)
			}
			staged, cleanup, err := route.Prepare(ctx, source, target, changes[:n])
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if method != tc.method {
				t.Fatalf("expected %s, got %s", tc.method, method)
			}
			old, err := os.ReadFile(filepath.Join(b, changes[0].Path))
			if err != nil || string(old) != "old" {
				t.Fatal("staging changed existing file")
			}
			var reported int64
			for _, c := range staged {
				if err := Apply(ctx, source, target, c, func(n int64) { reported += n }); err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(b, c.Path))
				if err != nil || string(got) != payload {
					t.Fatalf("%s mismatch: %v", c.Path, err)
				}
			}
			if reported != int64(n*len(payload)) {
				t.Fatalf("reported %d", reported)
			}
			if _, err := os.Stat(filepath.Join(b, "docs/unselected.txt")); !os.IsNotExist(err) {
				t.Fatal("unselected file copied")
			}
		})
	}
}

func TestRemoteHashAndAdaptiveRelay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	a, b := t.TempDir(), t.TempDir()
	src, dst := remoteTestTree(t, a), remoteTestTree(t, b)
	const name = "report ' end.txt"
	payload := strings.Repeat("termferry", 1<<17)
	putFile(t, a, name, payload, time.Now())
	sshHost := loopbackRsyncHost(t, "/usr/bin/rsync", a)
	src = NewRemoteTree(src.Client, src.Root, sshHost.Conn)
	hash, ok := src.remoteHash(t.Context(), name)
	if !ok || hash != fmt.Sprintf("%x", sha256.Sum256([]byte(payload))) {
		t.Fatalf("remote hash %q", hash)
	}
	changes, err := Compare(t.Context(), Task{Policy: "update"}, src, dst)
	if err != nil || len(changes) != 1 {
		t.Fatal(err)
	}
	var total int64
	if err := Apply(WithNetwork(t.Context(), &NetworkPlan{RTT: 90 * time.Millisecond}), src, dst, changes[0], func(n int64) { total += n }); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(b, name))
	if err != nil || string(got) != payload || total != int64(len(payload)) {
		t.Fatalf("relay %d %v", total, err)
	}
}

type failingRead struct {
	io.ReadCloser
	reader io.ReaderAt
}

func (f failingRead) ReadAt(data []byte, off int64) (int, error) {
	if off >= checkpointSize {
		return 0, errors.New("simulated interruption")
	}
	return f.reader.ReadAt(data, off)
}

type interruptedSource struct{ Tree }

func (s interruptedSource) Open(name string) (io.ReadCloser, error) {
	f, err := s.Tree.Open(name)
	if err != nil {
		return nil, err
	}
	return failingRead{f, f.(io.ReaderAt)}, nil
}

func TestNetworkResumeVerifiesBeforeCommit(t *testing.T) {
	for _, damage := range []bool{false, true} {
		a, b := t.TempDir(), t.TempDir()
		src, _, err := OpenLocal(a)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		dst := remoteTestTree(t, b)
		payload := strings.Repeat("x", checkpointSize+1001)
		putFile(t, a, "large", payload, time.Now())
		putFile(t, b, "large", "old", time.Unix(100, 0))
		changes, err := Compare(t.Context(), Task{Policy: "mirror"}, src, dst)
		if err != nil || len(changes) != 1 {
			t.Fatal(err)
		}
		var reused int64
		p := &NetworkPlan{Resume: new(ResumeSet), OnResume: func(n int64) { reused += n }}
		ctx := WithNetwork(t.Context(), p)
		err = Apply(ctx, interruptedSource{src}, dst, changes[0], func(int64) {})
		if err == nil {
			t.Fatal("expected interruption")
		}
		part, ok := p.Resume.parts.Load("large")
		if !ok || part.(partial).offset != checkpointSize {
			t.Fatalf("missing checkpoint: %+v", part)
		}
		if damage {
			f, err := os.OpenFile(filepath.Join(b, part.(partial).temp), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.Write([]byte("y")); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		err = Apply(ctx, src, dst, changes[0], func(int64) {})
		if (err != nil) != damage || reused != checkpointSize {
			t.Fatalf("damage=%v reuse=%d err=%v", damage, reused, err)
		}
		got, err := os.ReadFile(filepath.Join(b, "large"))
		if err != nil || damage && string(got) != "old" || !damage && string(got) != payload {
			t.Fatal("invalid committed data")
		}
		if entries, err := os.ReadDir(b); err != nil || len(entries) != 1 {
			t.Fatal("temporary file leaked")
		}
	}
}

func TestNetworkArchiveRejectsUnexpectedEntries(t *testing.T) {
	tree, _, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	for _, name := range []string{"../escape", "other", "/etc/passwd"} {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Close()
		if err := readArchive(t.Context(), &buf, tree, []Change{{Path: "allowed", staged: "tmp"}}, false); err == nil {
			t.Fatal("unexpected entry accepted")
		}
	}
}

func TestRequestWindow(t *testing.T) {
	w := requestWindow{size: initialWindow(100 * time.Millisecond)}
	w.sample(time.Second)
	if w.size != 192 {
		t.Fatal(w)
	}
	w.sample(2 * time.Second)
	if w.size != 96 {
		t.Fatal(w)
	}
}

func TestNetworkSmartLargeDeltaProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	bin, err := findRsync(t.Context())
	if err != nil {
		t.Skip(err)
	}
	if _, err = exec.LookPath("ssh"); err != nil {
		t.Skip(err)
	}
	from, to := t.TempDir(), t.TempDir()
	src, _, err := OpenLocal(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := remoteTestTree(t, to)
	pattern := strings.Repeat("abcd", 2<<20)
	putFile(t, from, "large data", pattern+"a", time.Now())
	putFile(t, to, "large data", pattern+"b", time.Unix(100, 0))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	changes, err := Compare(ctx, Task{Policy: "mirror"}, src, dst)
	if err != nil || len(changes) != 1 {
		t.Fatal(err)
	}
	var method string
	var total int64
	report := func(n int64) { total += n }
	plan := &NetworkPlan{OnMethod: func(value string) { method = value }, OnStage: report}
	route := NewRoute(RsyncEndpoint{Root: from}, loopbackRsyncHost(t, bin, to), "auto", false, plan)
	defer route.Close()
	staged, cleanup, err := route.Prepare(ctx, src, dst, changes)
	defer cleanup()
	if err != nil || method != "rsync" || total == 0 {
		t.Fatalf("method=%s bytes=%d err=%v", method, total, err)
	}
	if err := Apply(ctx, src, dst, staged[0], report); err != nil {
		t.Fatal(err)
	}
	if total != int64(len(pattern)+1) {
		t.Fatalf("progress %d", total)
	}
	got, err := os.ReadFile(filepath.Join(to, "large data"))
	if err != nil || string(got) != pattern+"a" {
		t.Fatal("delta did not update target")
	}
}

func TestNetworkBatchRechecksEditedDestination(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	srcDir, dstDir := t.TempDir(), t.TempDir()
	src, _, err := OpenLocal(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := remoteTestTree(t, dstDir)
	var names []string
	for i := range 12 {
		name := fmt.Sprintf("doc-%02d.txt", i)
		names = append(names, name)
		putFile(t, srcDir, name, "selected", time.Now())
	}
	putFile(t, dstDir, names[0], "old", time.Unix(123, 0))
	selected, err := PlanFileUpload(t.Context(), Task{}, src, names)
	if err != nil {
		t.Fatal(err)
	}
	var method string
	route := NewRoute(RsyncEndpoint{Root: srcDir}, loopbackRsyncHost(t, "/usr/bin/rsync", dstDir), "auto", false, &NetworkPlan{OnMethod: func(s string) { method = s }})
	defer route.Close()
	prepared, cleanup, err := route.Prepare(t.Context(), src, dst, selected)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if method != "tar" {
		t.Fatalf("expected tar, got %s", method)
	}
	putFile(t, dstDir, names[0], "edited during transfer", time.Now())
	err = Apply(t.Context(), src, dst, prepared[0], func(int64) {})
	if err == nil {
		t.Fatal("replaced a modified destination")
	}
	got, err := os.ReadFile(filepath.Join(dstDir, names[0]))
	if err != nil || string(got) != "edited during transfer" {
		t.Fatal("destination lost its edits")
	}
	if err := Apply(t.Context(), src, dst, prepared[1], func(int64) {}); err != nil {
		t.Fatal(err)
	}
}
