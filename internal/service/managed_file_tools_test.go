package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func c03Root(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func c03File(t *testing.T, root, name, expected string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil || string(data) != expected {
		t.Fatalf("%s = %q (%v), expected %q", name, data, err, expected)
	}
}

func c03Write(t *testing.T, root, name, data string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func c03Service(t *testing.T) (*Service, *ToolSession) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	s, _ := toolTestService(t)
	openOpsFixture(t, s, filepath.Join(t.TempDir(), "ops.db"), "server", "other")
	s.diagnosticSlots = make(chan struct{}, 4)
	if err := s.registerManagedFileTools(); err != nil {
		t.Fatal(err)
	}
	session, err := s.OpenAgentToolSession("c03-fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.CloseToolSession(session) })
	return s, session
}

func c03SSH(t *testing.T, env []string, intercept func([]byte) []byte) *ssh.Client {
	t.Helper()
	return diagnosticFixture(t, func(command string, channel ssh.Channel) uint32 {
		input, err := io.ReadAll(channel)
		if err != nil {
			return 1
		}
		if intercept != nil {
			input = intercept(input)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		process := exec.CommandContext(ctx, "sh", "-c", command)
		process.WaitDelay = 2 * time.Second
		process.Env = append(os.Environ(), env...)
		process.Stdin = strings.NewReader(string(input))
		process.Stdout, process.Stderr = channel, channel.Stderr()
		if process.Run() != nil {
			return 1
		}
		return 0
	})
}

func c03Grant(t *testing.T, s *Service, session *ToolSession, workspace, kind, root string, permissions ToolPermission) string {
	t.Helper()
	ws := s.workspaces[workspace]
	return toolTestGrant(t, s, session, ToolResourceSpec{WorkspaceID: workspace, ServerID: ws.serverID,
		Account: ws.transferTarget.User, Kind: kind, ResourceID: root},
		ToolRule{Mode: ToolAutonomous, Permissions: permissions, ExpiresAt: time.Now().Add(time.Minute)})
}

func TestC03ManagedFilesOverSSH(t *testing.T) {
	s, session := c03Service(t)
	local, remote, outside := c03Root(t), c03Root(t), c03Root(t)
	var corruptStage, failBackup bool
	s.workspaces["ws"].conn = c03SSH(t, nil, func(input []byte) []byte {
		var request struct {
			Operation string `json:"operation"`
			Backup    string `json:"backup"`
		}
		if json.Unmarshal(input, &request) != nil {
			return input
		}
		if failBackup && request.Operation == "backup" {
			// Occupy the nonce just before the remote tries exclusive mkdir.
			if err := os.Mkdir(filepath.Join(remote, request.Backup), 0700); err != nil {
				t.Error(err)
			}
		}
		if corruptStage && request.Operation == "verify_backup" {
			// Corrupt a staged upload after the remote backup was generated.
			if err := os.WriteFile(filepath.Join(remote, request.Backup, "new0"), []byte("corrupted"), 0600); err != nil {
				t.Error(err)
			}
		}
		return input
	})
	remoteHandle := c03Grant(t, s, session, "ws", ToolDirectoryResource, remote, ToolWrite)
	localHandle := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, local, ToolWrite)

	c03Write(t, remote, "config", "key=old\n", 0640)
	c03Write(t, outside, "config", "outside", 0600)
	if err := os.Symlink(outside, filepath.Join(remote, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(outside, "config"), filepath.Join(remote, "hardlink")); err != nil {
		t.Fatal(err)
	}
	patch := managedFileInput{Path: "config", Patch: &managedPatch{Offset: 4, Before: "old", After: "new"}}
	allow := func(_ context.Context, approval ToolApproval) bool {
		if !strings.Contains(approval.Difference, "new") || !strings.Contains(approval.Difference, "old") {
			t.Errorf("patch preview missing diff: %+v", approval)
		}
		return true
	}
	s.SetToolApprovalHandler(allow)
	success := a04Call(t, session, "files.write", remoteHandle, "", patch)
	if success.Status != ToolSucceeded {
		t.Fatalf("patch: %v", success.Err)
	}
	c03File(t, remote, "config", "key=new\n")

	// Patch mismatch fails before approval and keeps target data.
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { t.Error("mismatched patch reached approval"); return true })
	if result := a04Call(t, session, "files.write", remoteHandle, "", patch); result.Status != ToolFailed {
		t.Fatal("stale exact patch succeeded")
	}
	content := "key=third\n"
	write := managedFileInput{Path: "config", Content: &content}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool {
		c03Write(t, remote, "config", "external", 0640)
		return true
	})
	if result := a04Call(t, session, "files.write", remoteHandle, "", write); result.Status != ToolFailed {
		t.Fatal("target changed during approval")
	}
	c03File(t, remote, "config", "external")

	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return false })
	if result := a04Call(t, session, "files.write", remoteHandle, "", write); !errors.Is(result.Err, ErrToolDenied) {
		t.Fatalf("declined write: %v", result.Err)
	}
	for _, path := range []string{"escape/config", "hardlink"} {
		escaped := managedFileInput{Path: path, Content: &content}
		if result := a04Call(t, session, "files.write", remoteHandle, "", escaped); result.Status != ToolFailed {
			t.Fatalf("out-of-scope write: %s", path)
		}
	}
	c03File(t, outside, "config", "outside")

	c03Write(t, local, "artifact", "binary\x00\xff", 0600)
	c03Write(t, remote, "obsolete", "old copy", 0600)
	upload := managedSync{Direction: "upload", Files: []managedTransfer{{LocalPath: "artifact", RemotePath: "artifact"}, {RemotePath: "obsolete", Delete: true}}}
	s.SetToolApprovalHandler(func(_ context.Context, approval ToolApproval) bool {
		if !strings.Contains(approval.Impact, "Local → remote") || !strings.Contains(approval.Difference, "DELETE") || approval.Risk != "high" {
			t.Errorf("upload preview missing direction or deletion: %+v", approval)
		}
		return true
	})
	failBackup = true
	if result := a04Call(t, session, "files.sync", remoteHandle, localHandle, upload); result.Status != ToolFailed ||
		!strings.Contains(result.Err.Error(), "backup unavailable") {
		t.Fatalf("backup failure did not abort: %v", result.Err)
	}
	failBackup = false
	corruptStage = true
	if result := a04Call(t, session, "files.sync", remoteHandle, localHandle, upload); result.Status != ToolFailed {
		t.Fatal("corrupted stage succeeded")
	}
	corruptStage = false
	if _, err := os.Stat(filepath.Join(remote, "artifact")); !os.IsNotExist(err) {
		t.Fatalf("failed transfer created artifact: %v", err)
	}
	c03File(t, remote, "obsolete", "old copy")
	if result := a04Call(t, session, "files.sync", remoteHandle, localHandle, upload); result.Status != ToolSucceeded {
		t.Fatalf("upload: %v", result.Err)
	}
	c03File(t, remote, "artifact", "binary\x00\xff")
	if _, err := os.Stat(filepath.Join(remote, "obsolete")); !os.IsNotExist(err) {
		t.Fatalf("approved deletion did not execute: %v", err)
	}

	s.SetToolApprovalHandler(func(_ context.Context, approval ToolApproval) bool {
		return strings.Contains(approval.Impact, "Remote → local")
	})
	download := managedSync{Direction: "download", Files: []managedTransfer{{RemotePath: "artifact", LocalPath: "download"}}}
	if result := a04Call(t, session, "files.sync", remoteHandle, localHandle, download); result.Status != ToolSucceeded {
		t.Fatalf("download: %v", result.Err)
	}
	c03File(t, local, "download", "binary\x00\xff")
	readOnlySession, _ := s.OpenAgentToolSession("read-only")
	readOnly := c03Grant(t, s, readOnlySession, "ws", ToolDirectoryResource, remote, 0)
	toolTestDenied(t, readOnlySession, readOnly, "files.write")
}

func TestC03ManagedReleasePartialFailureOverSSH(t *testing.T) {
	s, session := c03Service(t)
	local, healthy, unhealthy := c03Root(t), c03Root(t), c03Root(t)
	bin := c03Root(t)
	c03Write(t, bin, "nginx", `#!/bin/sh
printf '%s\n' "$*" >> "$TARGET/nginx.calls"
if [ "$1" = "-t" ] && grep -q INVALID "$TARGET/site.conf"; then
  echo invalid fixture configuration >&2
  exit 1
fi
`, 0700)
	c03Write(t, bin, "docker", `#!/bin/sh
case "$1" in
  inspect) printf '%s true started fixture-image\n' "$6" ;;
  restart) printf '%s\n' "$*" >> "$TARGET/docker.calls" ;;
  *) exit 1 ;;
esac
`, 0700)
	s.workspaces["ws"].conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin", "TARGET=" + healthy}, nil)
	s.workspaces["other-ws"].conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin", "TARGET=" + unhealthy}, nil)
	healthServer := func(root string) int {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := os.ReadFile(filepath.Join(root, "app"))
			if root == unhealthy && string(body) == "new version" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(server.Close)
		parsed, _ := url.Parse(server.URL)
		port, _ := strconv.Atoi(parsed.Port())
		return port
	}
	aPort, bPort := healthServer(healthy), healthServer(unhealthy)
	for _, root := range []string{healthy, unhealthy} {
		c03Write(t, root, "app", "old version", 0600)
		c03Write(t, root, "site.conf", "old config", 0600)
		c03Write(t, root, "database", "original", 0600)
	}
	c03Write(t, local, "app", "new version", 0600)
	c03Write(t, local, "site.conf", "new config", 0600)
	permission := ToolWrite | ToolShell
	localHandle := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, local, permission)
	a := c03Grant(t, s, session, "ws", ToolDirectoryResource, healthy, permission)
	b := c03Grant(t, s, session, "other-ws", ToolDirectoryResource, unhealthy, permission)
	approvals := 0
	s.SetToolApprovalHandler(func(_ context.Context, approval ToolApproval) bool {
		approvals++
		return strings.Contains(approval.Command, "nginx -t") && strings.Contains(approval.Command, "docker restart")
	})
	release := managedRelease{ID: uuid.NewString(), Nginx: true, ContainerID: strings.Repeat("b", 64),
		HealthPath: "/health", HealthPort: aPort,
		Files: []managedTransfer{{LocalPath: "site.conf", RemotePath: "site.conf"}, {LocalPath: "app", RemotePath: "app"}}}
	if result := a04Call(t, session, "files.release", a, localHandle, release); result.Status != ToolSucceeded {
		t.Fatalf("successful host release: %v", result.Err)
	}
	c03File(t, healthy, "site.conf", "new config")
	c03File(t, healthy, "app", "new version")
	c03File(t, filepath.Join(healthy, ".termferry-change-"+release.ID), "old0", "old config")
	release.HealthPort = bPort
	if result := a04Call(t, session, "files.release", b, localHandle, release); result.Status != ToolFailed ||
		!strings.Contains(result.Err.Error(), "recovery verified") {
		t.Fatalf("unhealthy host must restore baseline: %v", result.Err)
	}
	c03File(t, unhealthy, "app", "old version")
	c03File(t, unhealthy, "site.conf", "old config")
	c03File(t, unhealthy, "database", "original")
	for _, pair := range []struct{ handle, want string }{{a, "released"}, {b, "restored"}} {
		result := a04Call(t, session, "files.release_status", pair.handle, "", releaseReference{ID: release.ID})
		var status struct {
			Status string `json:"status"`
		}
		diagnosticResultJSON(t, result, &status)
		if status.Status != pair.want {
			t.Fatalf("release status %q, want %q (%v)", status.Status, pair.want, result.Err)
		}
	}
	release.HealthPort = aPort
	if result := a04Call(t, session, "files.release", a, localHandle, release); result.Status != ToolFailed || approvals != 2 {
		t.Fatalf("released host repeated: %v; approvals=%d", result.Err, approvals)
	}
	c03File(t, healthy, "nginx.calls", "-t\n-s reload\n")
	restart := "restart --time 3 " + release.ContainerID + "\n"
	c03File(t, healthy, "docker.calls", restart)
	c03File(t, unhealthy, "docker.calls", restart+restart)

	c03Write(t, local, "site.conf", "INVALID", 0600)
	release.ID = uuid.NewString()
	if result := a04Call(t, session, "files.release", a, localHandle, release); result.Status != ToolFailed ||
		!strings.Contains(result.Err.Error(), "recovery verified") {
		t.Fatalf("invalid config must recover before reload: %v", result.Err)
	}
	c03File(t, healthy, "site.conf", "new config")
	c03File(t, healthy, "nginx.calls", "-t\n-s reload\n-t\n")
	c03File(t, healthy, "docker.calls", restart)
}
