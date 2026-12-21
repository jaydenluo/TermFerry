package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestManagedReleaseLanguageArtifacts(t *testing.T) {
	for _, tc := range []struct {
		recipe, output, entry string
		sources               []string
		content               []string
		verify                []string
		want                  string
	}{
		{nodeReleaseRecipe, "web.tgz", "", []string{"package.json", "index.js"},
			[]string{`{"name":"termferry-fixture","version":"1.0.0","scripts":{"prepack":"exit 1","prepare":"exit 1"}}`, "module.exports = 42\n"},
			[]string{"tar", "-xOzf", "web.tgz", "package/index.js"}, "module.exports = 42\n"},
		{javaReleaseRecipe, "app.jar", "", []string{"Main.java"},
			[]string{`package example; public class Main { public static void main(String[] a) { System.out.println("java-ok"); } }`},
			[]string{"java", "-cp", "app.jar", "example.Main"}, "java-ok\n"},
		{pythonReleaseRecipe, "app.pyz", "main:run", []string{"main.py", "lib.py"},
			[]string{"from lib import VALUE\ndef run(): print(VALUE)\n", "VALUE = 'python-ok'\n"},
			[]string{"python3", "-I", "app.pyz"}, "python-ok\n"},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			if tc.recipe == javaReleaseRecipe {
				bin, err := releaseJavaBin(t.Context())
				if err != nil {
					t.Skip(err)
				}
				t.Logf("using JDK from %s", bin)
				tc.verify[0] = filepath.Join(bin, "java")
			}
			s, session := c03Service(t)
			local, remote, bin := c03Root(t), c03Root(t), c03Root(t)
			c03Write(t, bin, "nginx", "#!/bin/sh\nexit 0\n", 0700)
			s.workspaces["ws"].conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin"}, nil)
			for i, path := range tc.sources {
				c03Write(t, local, path, tc.content[i], 0600)
			}
			c03Write(t, local, tc.output, "stale local", 0600)
			c03Write(t, remote, tc.output, "previous", 0600)
			health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
			defer health.Close()
			src := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, local, ToolWrite|ToolShell)
			dst := c03Grant(t, s, session, "ws", ToolDirectoryResource, remote, ToolWrite|ToolShell)
			r := managedRelease{ID: uuid.NewString(), Build: tc.recipe, Sources: tc.sources, EntryPoint: tc.entry,
				Files: []managedTransfer{{LocalPath: tc.output, RemotePath: tc.output}},
				Nginx: true, HealthPort: health.Listener.Addr().(*net.TCPAddr).Port, HealthPath: "/health"}
			var approvals []string
			tamper := tc.recipe == pythonReleaseRecipe
			s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
				approvals = append(approvals, a.Command)
				if tamper {
					c03Write(t, local, "lib.py", "VALUE = 'changed after preview'\n", 0600)
					tamper = false
				}
				return a.Risk == "high" && strings.Contains(a.Command, tc.recipe)
			})
			wantFailure := ErrToolDenied.Error()
			switch tc.recipe {
			case javaReleaseRecipe:
				c03Write(t, local, "Main.java", "invalid Java", 0600)
				wantFailure = "Java compile failed"
			case nodeReleaseRecipe:
				c03Write(t, local, "package.json", "{}", 0600)
				wantFailure = "invalid Node.js package"
			}
			result := a04Call(t, session, "files.release", dst, src, r)
			if result.Status != ToolFailed || result.Err == nil || !strings.Contains(result.Err.Error(), wantFailure) || len(approvals) != 1 {
				t.Fatalf("expected %s before publish approval: %v, %v", wantFailure, result.Err, approvals)
			}
			c03File(t, remote, tc.output, "previous")
			if _, err := os.Stat(filepath.Join(remote, ".termferry-change-"+r.ID)); !os.IsNotExist(err) {
				t.Fatal("failed build created release state", err)
			}
			t.Logf("publication blocked, previous artifact intact: %v", result.Err)
			for i, path := range tc.sources {
				c03Write(t, local, path, tc.content[i], 0600)
			}
			approvals = nil
			if result := a04Call(t, session, "files.release", dst, src, r); result.Status != ToolSucceeded {
				t.Fatalf("publish failed: %v", result.Err)
			}
			c03File(t, local, tc.output, "stale local")
			path := filepath.Join(remote, tc.output)
			artifact, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("archive permissions: %v %v", info, err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(artifact))
			if len(approvals) != 2 || !strings.Contains(approvals[0], tc.sources[0]) || !strings.Contains(approvals[1], digest) {
				t.Fatalf("expected source and artifact approvals, got %v", approvals)
			}
			verify := exec.CommandContext(t.Context(), tc.verify[0], tc.verify[1:]...)
			verify.Dir = remote
			output, err := verify.Output()
			if err != nil || string(output) != tc.want {
				t.Fatalf("independent verification: %q %v", output, err)
			}
			t.Logf("%s SHA-256 %s, verified %q", tc.output, digest, output)
		})
	}
}

func TestManagedReleaseLanguageValidation(t *testing.T) {
	base := managedRelease{ID: uuid.NewString(), Nginx: true, HealthPort: 8080, HealthPath: "/health", Files: []managedTransfer{{LocalPath: "dist/app", RemotePath: "app"}}}
	for _, tc := range []struct {
		recipe, entry string
		sources       []string
	}{
		{"python-zip; echo invalid", "", []string{"main.py"}},
		{pythonReleaseRecipe, "", []string{"../main.py"}},
		{pythonReleaseRecipe, "", []string{"/main.py"}},
		{pythonReleaseRecipe, "", []string{"main.py", "main.py"}},
		{pythonReleaseRecipe, "", []string{"README"}},
		{pythonReleaseRecipe, "main:run()\nprint(1)", []string{"main.py"}},
		{pythonReleaseRecipe, "other:run", []string{"main.py"}},
		{nodeReleaseRecipe, "", []string{"package.json", ".npmrc"}},
		{nodeReleaseRecipe, "", []string{"index.js"}},
		{javaReleaseRecipe, "", []string{"Main.java", "Processor.class"}},
		{"", "", []string{"main.py"}},
	} {
		r := base
		r.Build, r.EntryPoint, r.Sources = tc.recipe, tc.entry, tc.sources
		if validateManagedRelease(r) == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	mixed := base
	mixed.Build, mixed.Sources = pythonReleaseRecipe, []string{"api.py"}
	mixed.Files = append(mixed.Files, managedTransfer{LocalPath: "dist/app", RemotePath: "index.html"})
	if validateManagedRelease(mixed) == nil {
		t.Fatal("accepted an ambiguous build and prebuilt file mapping")
	}
	base.HealthPort, base.HealthPath = 0, ""
	for _, checks := range [][]managedHealthCheck{{{8080, "/"}, {8080, "/"}}, {{0, "/"}}, {{8080, "/\r\n"}}, {{8080, "http://example.invalid"}}} {
		base.HealthChecks = checks
		if validateManagedRelease(base) == nil {
			t.Errorf("accepted checks %+v", checks)
		}
	}
	data, err := buildReleaseArtifact(t.Context(), pythonReleaseRecipe, map[string][]byte{"main.py": []byte("print(1)")}, "")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) != 1 || archive.File[0].Name != "main.py" {
		t.Fatalf("plain ZIP: %v", err)
	}
}

// Each SSH fixture has its own document root and loopback listener. Only
// nginx activation is stubbed. HTTP requests run the installed Python app.
func TestF03PageAndAPIRecoveryOverSSH(t *testing.T) {
	s, session := c03Service(t)
	local, bin := c03Root(t), c03Root(t)
	c03Write(t, bin, "nginx", "#!/bin/sh\nexit 0\n", 0700)
	site := func(root, version string) {
		c03Write(t, root, "index.html", "<h1>"+version+"</h1>", 0600)
		code := fmt.Sprintf("def run(): print('{\"version\":\"%s\"}')\n", version)
		app, err := buildReleaseArtifact(t.Context(), pythonReleaseRecipe, map[string][]byte{"api.py": []byte(code)}, "api:run")
		if err != nil {
			t.Fatal(err)
		}
		c03Write(t, root, "api.pyz", string(app), 0600)
	}
	c03Write(t, local, "index.html", "<h1>v2</h1>", 0600)
	c03Write(t, local, "api.py", `def run(): print('{"version":"v2"}')`, 0600)
	c03Write(t, local, "api.pyz", "stale local output", 0600)
	src := c03Grant(t, s, session, "ws", ToolLocalDirectoryResource, local, ToolWrite|ToolShell)
	s.SetToolApprovalHandler(func(_ context.Context, a ToolApproval) bool {
		if strings.HasPrefix(a.Command, "Local build") {
			return a.Risk == "high" && strings.Contains(a.Command, "api.py") && strings.Contains(a.Command, "api:run")
		}
		return a.Risk == "high" && strings.Contains(a.Difference, "index.html") && strings.Contains(a.Difference, "api.pyz") &&
			strings.Contains(a.Verification, "/index.html") && strings.Contains(a.Verification, "/api/version")
	})
	r := managedRelease{ID: uuid.NewString(), Nginx: true, Build: pythonReleaseRecipe, Sources: []string{"api.py"}, EntryPoint: "api:run",
		Files: []managedTransfer{{LocalPath: "api.pyz", RemotePath: "api.pyz"}, {LocalPath: "index.html", RemotePath: "index.html"}},
	}
	type host struct {
		handle, serverID, version, state string
		http                             *httptest.Server
	}
	var hosts []host
	for _, ws := range []string{"ws", "other-ws"} {
		root := c03Root(t)
		site(root, "v1")
		s.workspaces[ws].conn = c03SSH(t, []string{"PATH=" + bin + ":/usr/bin:/bin"}, nil)
		dst := c03Grant(t, s, session, ws, ToolDirectoryResource, root, ToolWrite|ToolShell)
		fail := ws == "other-ws"
		var newPage, newAPI atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("/index.html", func(w http.ResponseWriter, req *http.Request) {
			data, err := os.ReadFile(filepath.Join(root, "index.html"))
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			if string(data) == "<h1>v2</h1>" {
				newPage.Store(true)
			}
			w.Header().Set("Content-Type", "text/html")
			w.Write(data)
		})
		mux.HandleFunc("/api/version", func(w http.ResponseWriter, req *http.Request) {
			data, err := exec.CommandContext(req.Context(), "python3", "-I", filepath.Join(root, "api.pyz")).Output()
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			if strings.TrimSpace(string(data)) == `{"version":"v2"}` {
				newAPI.Store(true)
				if fail {
					http.Error(w, "injected failure", http.StatusServiceUnavailable)
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(data)
		})
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		port := server.Listener.Addr().(*net.TCPAddr).Port
		r.HealthChecks = []managedHealthCheck{{port, "/index.html"}, {port, "/api/version"}}
		result := a04Call(t, session, "files.release", dst, src, r)
		if !newPage.Load() || !newAPI.Load() {
			t.Fatalf("%s did not check both v2 endpoints: %v", ws, result.Err)
		}
		if fail {
			wantError := fmt.Sprintf("HTTP 503 for 127.0.0.1:%d/api/version", port)
			if result.Status != ToolFailed || result.Err == nil || !strings.Contains(result.Err.Error(), "recovery verified") ||
				!strings.Contains(result.Err.Error(), wantError) {
				t.Fatalf("expected verified rollback after HTTP 503: %v", result.Err)
			}
			t.Log(result.Err)
			hosts = append(hosts, host{dst, "other", "v1", "restored", server})
		} else {
			if result.Status != ToolSucceeded {
				t.Fatalf("publish failed: %v", result.Err)
			}
			hosts = append(hosts, host{dst, "server", "v2", "released", server})
		}
	}
	c03File(t, local, "api.pyz", "stale local output")
	for _, h := range hosts {
		result := a04Call(t, session, "files.release_status", h.handle, "", releaseReference{ID: r.ID})
		var status struct {
			Status   string `json:"status"`
			ServerID string `json:"serverId"`
		}
		diagnosticResultJSON(t, result, &status)
		if status.Status != h.state || status.ServerID != h.serverID {
			t.Fatalf("host status %+v, expected %s", status, h.state)
		}
		for path, want := range map[string]string{"/index.html": "<h1>" + h.version + "</h1>", "/api/version": `{"version":"` + h.version + `"}`} {
			resp, err := h.http.Client().Get(h.http.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || strings.TrimSpace(string(body)) != want {
				t.Fatalf("%s %s: %s %q %v", h.state, path, resp.Status, body, err)
			}
			t.Logf("%s %s %s %s %s", status.ServerID, status.Status, path, resp.Status, strings.TrimSpace(string(body)))
		}
	}
}
