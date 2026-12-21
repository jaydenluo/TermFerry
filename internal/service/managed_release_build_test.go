package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestC03LocalBuildToRelease(t *testing.T) {
	s, session := c03Service(t)
	local, remote, bin := c03Root(t), c03Root(t), c03Root(t)
	c03Write(t, bin, "nginx", "#!/bin/sh\nexit 0\n", 0700)
	s.workspaces["ws"].conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin"}, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	parsed, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(parsed.Port())
	permission := ToolWrite | ToolShell
	src := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, local, permission)
	dst := c03Grant(t, s, session, "ws", ToolDirectoryResource, remote, permission)
	release := managedRelease{ID: uuid.NewString(), Build: goReleaseRecipe, Files: []managedTransfer{{LocalPath: "main.go", RemotePath: "app"}}, Nginx: true, HealthPort: port, HealthPath: "/"}
	malicious := release
	malicious.Build = "go-linux-amd64; echo unexpected"
	if validateManagedRelease(malicious) == nil {
		t.Fatal("accepted arbitrary recipe")
	}
	call := func() ToolResult {
		raw, _ := json.Marshal(release)
		run, err := session.Start(t.Context(), ToolRequest{Name: "files.release", Resource: dst, Peer: src, Arguments: raw})
		if err != nil {
			t.Fatal(err)
		}
		return <-run.Done
	}
	c03Write(t, local, "app", "stale", 0700)
	c03Write(t, local, "main.go", "invalid", 0600)
	approvals := 0
	var published string
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		approvals++
		if strings.HasPrefix(a.Command, "Local build") {
			if !strings.Contains(a.Command, local) || !strings.Contains(a.Command, goReleaseRecipe) || !strings.Contains(a.Difference, "SHA-256") {
				t.Error("incomplete local build approval")
			}
			if approvals == 2 {
				c03Write(t, local, "main.go", "changed", 0600)
			}
			return approvals != 1
		}
		published = a.Command
		return true
	})
	for i, reason := range []string{"denied", "denied", "offline Go build failed"} {
		result := call()
		if result.Status != ToolFailed || result.Err == nil || !strings.Contains(strings.ToLower(result.Err.Error()), strings.ToLower(reason)) || approvals != i+1 {
			t.Fatalf("failure %d: %v approvals %d", i, result.Err, approvals)
		}
		if files, err := os.ReadDir(remote); err != nil || len(files) != 0 {
			t.Fatal("failed build touched remote", files, err)
		}
	}
	c03Write(t, local, "main.go", "package main\nfunc main() {}\n", 0600)
	if result := call(); result.Status != ToolSucceeded {
		t.Fatalf("publish: %v approvals=%d", result.Err, approvals)
	}
	app, err := os.ReadFile(filepath.Join(remote, "app"))
	if err != nil || !strings.HasPrefix(string(app), "\x7fELF") || !strings.Contains(published, managedChecksum(app)) || approvals != 5 {
		t.Fatalf("unverified artifact %v %d", err, approvals)
	}
	c03File(t, local, "app", "stale")
	if result := call(); result.Status != ToolFailed || approvals != 5 {
		t.Fatal("repeated successful host")
	}
}

func TestC03RejectInvalidBuildOutput(t *testing.T) {
	root := c03Root(t)
	for _, tc := range []struct{ name, script string }{
		{"missing", "exit 0"},
		{"wrong-format", "echo text > app && /bin/chmod 700 app"},
		{"symlink", "/bin/ln -s main.go app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c03Write(t, root, tc.name, "#!/bin/sh\n"+tc.script+"\n", 0700)
			build, err := compileRelease(t.Context(), filepath.Join(root, tc.name), []byte("package main"))
			if err == nil || build != nil {
				t.Fatal("accepted invalid output")
			}
		})
	}
}
