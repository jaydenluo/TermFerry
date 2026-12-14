package update

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCheckStableReleaseAndAsset(t *testing.T) {
	const tag = "v1.10.0"
	const suffix = "macOS-universal.dmg"
	const name = "TermFerry-" + tag + "-" + suffix
	packageAsset := asset{
		Name: name, URL: "https://github.com/" + repository + "/releases/download/" + tag + "/" + name,
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("package"))), Size: 7,
	}
	for _, tc := range []struct {
		name, current, version string
		schema                 int
		tampered, wantError    bool
	}{
		{name: "newer minor version", current: "1.9.9", version: "1.10.0", schema: 1},
		{name: "same version", current: "1.10.0", schema: 1},
		{name: "no downgrade", current: "2.0.0", schema: 1},
		{name: "reject unknown schema", current: "1.0.0", schema: 2, wantError: true},
		{name: "reject unofficial package", current: "1.0.0", schema: 1, tampered: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := packageAsset
			if tc.tampered {
				file.URL = "https://example.com/" + file.Name
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"schema": tc.schema, "tag_name": tag, "assets": []asset{file},
				})
			}))
			defer server.Close()
			got, err := check(t.Context(), server.Client(), server.URL, tc.current, suffix)
			if (err != nil) != tc.wantError || got.Version != tc.version {
				t.Fatalf("got version %q and error %v", got.Version, err)
			}
		})
	}
}

func TestMirrorCheckSources(t *testing.T) {
	const tag = "v1.10.0"
	const suffix = "macOS-universal.dmg"
	const name = "TermFerry-" + tag + "-" + suffix
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/latest.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"schema": 1, "tag_name": tag, "assets": []asset{{
				Name: name, URL: packageURL(githubDownloads, tag, name), Size: 7,
				Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("package"))),
			}},
		})
	}))
	defer github.Close()

	const mirror = "https://mirror.example"
	release, err := checkSources(t.Context(), github.Client(), mirror, github.URL+"/latest.json", "1.9.0", suffix)
	if err != nil || release.Version != "1.10.0" || release.alternate != packageURL(mirror, tag, name) {
		t.Fatalf("unexpected release: %+v, %v", release, err)
	}
	if release, err := checkSources(t.Context(), github.Client(), mirror, github.URL+"/missing", "1.9.0", suffix); err == nil || release.Version != "" {
		t.Fatalf("accepted release without GitHub verification: %+v, %v", release, err)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (transport transportFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestDownloadFastest(t *testing.T) {
	const name = "TermFerry-v1.10.0-macOS-universal.dmg"
	for _, tc := range []struct {
		name, wantSource string
		corruptSite      bool
	}{
		{"site completes before GitHub", "website", false},
		{"site fails verification", "github", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := Release{Version: "1.10.0", asset: asset{
				Name: name, URL: packageURL(githubDownloads, "v1.10.0", name), Size: 7,
				Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("package"))),
			}, alternate: packageURL("https://mirror.example", "v1.10.0", name)}
			githubStarted := make(chan struct{})
			githubCancelled := make(chan struct{})
			client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				body := "package"
				if req.URL.Host == "github.com" {
					close(githubStarted)
					if !tc.corruptSite {
						<-req.Context().Done()
						close(githubCancelled)
						return nil, req.Context().Err()
					}
				} else {
					<-githubStarted
					if tc.corruptSite {
						body = "invalid"
					}
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			path, source, err := release.downloadFastest(ctx, client, t.TempDir(), func(InstallProgress) {})
			if err != nil || source != tc.wantSource {
				t.Fatalf("got source %q, error %v", source, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "package" {
				t.Fatalf("got %q, error %v", data, err)
			}
			if !tc.corruptSite {
				select {
				case <-githubCancelled:
				default:
					t.Fatal("slower route was not cancelled")
				}
			}
		})
	}
}

func TestDownloadVerifiesBytes(t *testing.T) {
	contents := strings.Repeat("package", 10_000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(contents))
	}))
	defer server.Close()
	file := asset{Name: "update.dmg", URL: server.URL, Size: int64(len(contents)),
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(contents)))}
	release := Release{asset: file}
	var reported []InstallProgress
	path, err := release.download(t.Context(), server.Client(), t.TempDir(), func(progress InstallProgress) {
		reported = append(reported, progress)
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != contents {
		t.Fatalf("unexpected downloaded asset: %q, %v", data, err)
	}
	if len(reported) < 3 ||
		reported[0] != (InstallProgress{Stage: "downloading", Total: file.Size}) ||
		reported[len(reported)-1] != (InstallProgress{Stage: "verifying", Bytes: file.Size, Total: file.Size}) {
		t.Fatalf("unexpected download stages: %+v", reported)
	}
	for i, progress := range reported[1 : len(reported)-1] {
		if progress.Stage != "downloading" || progress.Total != file.Size ||
			progress.Bytes <= reported[i].Bytes || progress.Bytes >= file.Size {
			t.Fatalf("unexpected intermediate progress: %+v", reported)
		}
	}

	for _, modified := range []asset{
		{Name: file.Name, URL: file.URL, Size: file.Size, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("changed")))},
		{Name: file.Name, URL: file.URL, Size: file.Size - 1, Digest: file.Digest},
	} {
		release.asset = modified
		if _, err := release.download(t.Context(), server.Client(), t.TempDir(), func(InstallProgress) {}); err == nil {
			t.Fatal("accepted invalid package")
		}
	}
}
