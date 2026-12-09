package update

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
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
		name, current, version                 string
		prerelease, draft, tampered, wantError bool
	}{
		{name: "newer minor version", current: "1.9.9", version: "1.10.0"},
		{name: "same version", current: "1.10.0"},
		{name: "no downgrade", current: "2.0.0"},
		{name: "skip prerelease", current: "1.0.0", prerelease: true},
		{name: "skip draft", current: "1.0.0", draft: true},
		{name: "reject unofficial package", current: "1.0.0", tampered: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := packageAsset
			if tc.tampered {
				file.URL = "https://example.com/" + file.Name
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": tag, "draft": tc.draft, "prerelease": tc.prerelease, "assets": []asset{file},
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

func TestDownloadVerifiesBytes(t *testing.T) {
	const contents = "package"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(contents))
	}))
	defer server.Close()
	file := asset{Name: "update.dmg", URL: server.URL, Size: int64(len(contents)),
		Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(contents)))}
	release := Release{asset: file}
	path, err := release.download(t.Context(), server.Client(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != contents {
		t.Fatalf("unexpected downloaded asset: %q, %v", data, err)
	}

	for _, modified := range []asset{
		{Name: file.Name, URL: file.URL, Size: file.Size, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("changed")))},
		{Name: file.Name, URL: file.URL, Size: file.Size - 1, Digest: file.Digest},
	} {
		release.asset = modified
		if _, err := release.download(t.Context(), server.Client(), t.TempDir()); err == nil {
			t.Fatal("accepted invalid package")
		}
	}
}
