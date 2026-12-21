package service

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestA04SSHFileToolsIntegration(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("fixture requires python3")
	}
	s, spec := toolTestService(t)
	workspaceID := spec.WorkspaceID
	s.diagnosticSlots = make(chan struct{}, 4)
	if err := s.registerDataReadTools(); err != nil {
		t.Fatal(err)
	}
	remote, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(root, name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(root, name string) {
		t.Helper()
		if err := os.Symlink(outside, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	write(outside, "secret", "outside")
	link(remote, "escaped")
	link(local, "escaped")
	write(local, "report", "first")
	write(remote, "report", "second")
	write(remote, "log", strings.Repeat("unmatched long line\n", 1200000)+"hit first\nignored\nhit second\n")

	// Execute the actual fixed program over an isolated loopback SSH transport.
	workspace := s.workspaces[workspaceID]
	var noPython atomic.Bool
	workspace.conn = diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		if noPython.Load() {
			command = "PATH=/nonexistent; " + command
		}
		process := exec.Command("sh", "-c", command)
		process.Stdout, process.Stderr = channel, channel.Stderr()
		if err := process.Run(); err != nil {
			return 1
		}
		return 0
	})
	agent, grantedRemote := diagnosticSession(t, s, ToolDirectoryResource, workspaceID, remote)
	grantedLocal := diagnosticGrant(t, s, agent, ToolLocalDirectoryResource, workspaceID, local)

	page := toolFilePage{toolFilePath: toolFilePath{Path: "log"}, Contains: "hit", Limit: 1}
	first := a04Call(t, agent, "files.read_lines", grantedRemote, "", page)
	var lines struct{ Lines []toolFileLine }
	diagnosticResultJSON(t, first, &lines)
	if first.Status != ToolSucceeded || first.NextCursor == "" || len(lines.Lines) != 1 || lines.Lines[0].Number != 1200001 || lines.Lines[0].Text != "hit first" {
		t.Fatalf("remote filtering: %+v %+v", first, lines)
	}
	page.Cursor = first.NextCursor
	_, body, _ := strings.Cut(page.Cursor, ".")
	if decoded, err := base64.RawURLEncoding.DecodeString(body); err != nil || strings.Contains(string(decoded), page.Contains) {
		t.Fatal("cursor should not include the filter")
	}
	changed := page
	changed.Contains = "ignored"
	if result := a04Call(t, agent, "files.read_lines", grantedRemote, "", changed); !errors.Is(result.Err, ErrToolArguments) {
		t.Fatalf("cursor accepted a changed filter: %v", result.Err)
	}
	second := a04Call(t, agent, "files.read_lines", grantedRemote, "", page)
	diagnosticResultJSON(t, second, &lines)
	if second.Status != ToolSucceeded || second.NextCursor != "" || len(lines.Lines) != 1 || lines.Lines[0].Number != 1200003 {
		t.Fatalf("pagination: %+v %+v", second, lines)
	}
	page.Cursor += "X"
	if result := a04Call(t, agent, "files.read_lines", grantedRemote, "", page); !errors.Is(result.Err, ErrToolArguments) {
		t.Fatalf("tampered cursor: %v", result.Err)
	}
	page.Cursor = first.NextCursor
	write(remote, "log", "changed\nhit replacement\n")
	if result := a04Call(t, agent, "files.read_lines", grantedRemote, "", page); result.Status != ToolFailed {
		t.Fatal("stale cursor accepted")
	}

	search := a04Call(t, agent, "files.search", grantedRemote, "", toolFilePage{Limit: 1})
	var names struct {
		Paths   []string
		Skipped int
	}
	diagnosticResultJSON(t, search, &names)
	if len(names.Paths) != 1 || names.Paths[0] != "log" || names.Skipped != 1 || search.NextCursor == "" {
		t.Fatalf("search: %+v %+v", search, names)
	}
	next := a04Call(t, agent, "files.search", grantedRemote, "", toolFilePage{Limit: 1, Cursor: search.NextCursor})
	diagnosticResultJSON(t, next, &names)
	if len(names.Paths) != 1 || names.Paths[0] != "report" || next.NextCursor != "" {
		t.Fatalf("search page: %+v %+v", next, names)
	}

	compare := a04Call(t, agent, "files.compare", grantedRemote, grantedLocal, toolFileComparison{})
	if compare.Status != ToolSucceeded {
		t.Fatal(compare.Err)
	}
	var diff struct {
		Direction      string
		Source, Target ToolResource
		Changes        []toolFileDifference
	}
	diagnosticResultJSON(t, compare, &diff)
	if diff.Direction != "local_to_remote" || diff.Source.Handle != grantedLocal || diff.Target.Handle != grantedRemote ||
		len(diff.Changes) != 2 || diff.Changes[0].Kind != "targetOnly" || diff.Changes[1].Kind != "changed" || diff.Changes[1].Source.SHA256 == diff.Changes[1].Target.SHA256 {
		t.Fatalf("comparison: %+v", diff)
	}
	write(remote, "added", "new")
	if result := a04Call(t, agent, "files.search", grantedRemote, "", toolFilePage{Cursor: search.NextCursor}); result.Status != ToolFailed {
		t.Fatal("continued a changed directory listing")
	}
	for _, path := range []string{"../secret", outside + "/secret"} {
		raw, _ := json.Marshal(map[string]string{"path": path})
		if _, err := agent.Start(t.Context(), ToolRequest{Name: "files.read_lines", Resource: grantedRemote, Arguments: raw}); !errors.Is(err, ErrToolArguments) {
			t.Fatalf("path validation: %v", err)
		}
	}
	if result := a04Call(t, agent, "files.read_lines", grantedRemote, "", map[string]string{"path": "escaped/secret"}); result.Status != ToolFailed {
		t.Fatal("remote link followed")
	}
	if result := a04Call(t, agent, "files.compare", grantedRemote, grantedLocal, toolFileComparison{LocalPath: "escaped"}); result.Status != ToolFailed {
		t.Fatal("local link followed")
	}
	raw := json.RawMessage(`{"localPath":"../outside"}`)
	if _, err := agent.Start(t.Context(), ToolRequest{Name: "files.compare", Resource: grantedRemote, Peer: grantedLocal, Arguments: raw}); !errors.Is(err, ErrToolArguments) {
		t.Fatalf("local traversal: %v", err)
	}
	if _, err := agent.Start(t.Context(), ToolRequest{Name: "files.compare", Resource: grantedRemote, Arguments: json.RawMessage("{}")}); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("missing local grant: %v", err)
	}

	// The first scan window has no matches. Its cursor must still advance to
	// the first line beyond the 64 MiB budget on the SSH peer.
	const prefixLines = (64 << 20) / 4096
	write(remote, "large", strings.Repeat(strings.Repeat("x", 4095)+"\n", prefixLines)+"hit beyond scan window\n")
	largePage := toolFilePage{toolFilePath: toolFilePath{Path: "large"}, Contains: "hit", Limit: 1}
	result := a04Call(t, agent, "files.read_lines", grantedRemote, "", largePage)
	diagnosticResultJSON(t, result, &lines)
	if result.Status != ToolSucceeded || result.NextCursor == "" || !result.Truncated || len(lines.Lines) != 0 {
		t.Fatalf("missing scan continuation: %+v %+v", result, lines)
	}
	largePage.Cursor = result.NextCursor
	result = a04Call(t, agent, "files.read_lines", grantedRemote, "", largePage)
	diagnosticResultJSON(t, result, &lines)
	if result.Status != ToolSucceeded || result.NextCursor != "" || len(lines.Lines) != 1 || lines.Lines[0].Number != prefixLines+1 {
		t.Fatalf("scan continuation: %+v %+v", result, lines)
	}
	if err := os.Remove(filepath.Join(remote, "large")); err != nil {
		t.Fatal(err)
	}
	noPython.Store(true)
	result = a04Call(t, agent, "files.search", grantedRemote, "", toolFilePage{})
	if result.Status != ToolFailed || result.Err == nil || !strings.Contains(result.Err.Error(), "require Python 3") {
		t.Fatalf("missing Python diagnostic: %+v", result)
	}
	noPython.Store(false)

	if err := os.Link(filepath.Join(outside, "secret"), filepath.Join(remote, "hard")); err != nil {
		t.Fatal(err)
	}
	if result := a04Call(t, agent, "files.read_lines", grantedRemote, "", map[string]string{"path": "hard"}); result.Status != ToolFailed {
		t.Fatal("remote hard link followed")
	}
	if err := os.Remove(filepath.Join(remote, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(outside, "secret"), filepath.Join(local, "hard")); err != nil {
		t.Fatal(err)
	}
	if result := a04Call(t, agent, "files.compare", grantedRemote, grantedLocal, toolFileComparison{}); !errors.Is(result.Err, ErrToolDenied) {
		t.Fatalf("local hard link not denied: %+v", result)
	}
	// Replacing a granted directory with a different real directory must
	// invalidate the handle even if the absolute path stays the same.
	subdir := filepath.Join(local, "nested")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	write(subdir, "nested-file", "test")
	nested := diagnosticGrant(t, s, agent, ToolLocalDirectoryResource, workspaceID, subdir)
	if result := a04Call(t, agent, "files.compare", grantedRemote, grantedLocal, toolFileComparison{LocalPath: "nested"}); result.Status != ToolSucceeded {
		t.Fatalf("nested comparison failed: %+v", result)
	}
	if err := os.Rename(subdir, subdir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	if result := a04Call(t, agent, "files.compare", grantedRemote, nested, toolFileComparison{}); !errors.Is(result.Err, ErrToolDenied) {
		t.Fatalf("replacement directory accepted: %+v", result)
	}

	// Serve the first page normally, then hold the continuation to exercise cancellation.
	workspace.conn.Close()
	cancelSvc, cancelSpec := toolTestService(t)
	cancelWorkspace := cancelSpec.WorkspaceID
	cancelSvc.diagnosticSlots = make(chan struct{}, 4)
	if err := cancelSvc.registerDataReadTools(); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var requests atomic.Int32
	cancelSvc.workspaces[cancelWorkspace].conn = diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		if requests.Add(1) == 1 {
			process := exec.Command("sh", "-c", command)
			process.Stdout, process.Stderr = channel, channel.Stderr()
			if err := process.Run(); err != nil {
				return 1
			}
			return 0
		}
		waiting <- struct{}{}
		<-release
		return 0
	})
	cancelSession, cancelGrant := diagnosticSession(t, cancelSvc, ToolDirectoryResource, cancelWorkspace, remote)
	first = a04Call(t, cancelSession, "files.read_lines", cancelGrant, "", map[string]any{"path": "log", "limit": 1})
	if first.Status != ToolSucceeded || first.NextCursor == "" {
		t.Fatalf("missing continuation: %+v", first)
	}
	call := diagnosticCall(t, cancelSession, "files.read_lines", cancelGrant, map[string]any{"path": "log", "limit": 1, "cursor": first.NextCursor})

	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("remote page did not start")
	}
	if !cancelSession.Cancel(call.ID) {
		t.Fatal("unable to cancel reading")
	}
	select {
	case result := <-call.Done:
		if result.Status != ToolCanceled || result.Content != nil {
			t.Fatalf("canceled page: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation blocked on the SSH peer")
	}
}
