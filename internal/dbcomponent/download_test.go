package dbcomponent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadVerifiesAndCachesComponent(t *testing.T) {
	var archive bytes.Buffer
	compressor := gzip.NewWriter(&archive)
	if _, err := compressor.Write([]byte("fixture executable")); err != nil {
		t.Fatal(err)
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive.Bytes()) }))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "component")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(archive.Bytes()))
	bad := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("different")))
	if err := download(context.Background(), server.Client(), server.URL, path, bad, int64(archive.Len())); err == nil || verifiedCache(path) {
		t.Fatal("accepted invalid component digest")
	}
	if err := download(context.Background(), server.Client(), server.URL, path, digest, int64(archive.Len())); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if !verifiedCache(path) {
		t.Fatal("verified component was unavailable offline")
	}
	if err := os.WriteFile(path, []byte("tampered executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if verifiedCache(path) {
		t.Fatal("accepted a corrupted cached component")
	}
}
