package dbcomponent

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const releaseBase = "https://github.com/jaydenluo/TermFerry/releases/download/"
const maxArchive = 128 << 20
const maxExecutable = 256 << 20

var versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
var downloadSlots sync.Map

// Ensure reuses a verified local component or installs the matching release asset.
func Ensure(ctx context.Context, dataDir, version, engine string) (string, error) {
	if engine != "duckdb" && engine != "clickhouse" || !versionPattern.MatchString(version) {
		return "", errors.New("database component release is unavailable")
	}
	if !((runtime.GOOS == "darwin" || runtime.GOOS == "linux") && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") || runtime.GOOS == "windows" && runtime.GOARCH == "amd64") {
		return "", errors.New("database components are unavailable on this platform")
	}
	name := fmt.Sprintf("termferry-%s-v%s-%s-%s", engine, version, runtime.GOOS, runtime.GOARCH)
	path := filepath.Join(dataDir, "components", name)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	slot, _ := downloadSlots.LoadOrStore(path, make(chan struct{}, 1))
	lock := slot.(chan struct{})
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-lock }()
	if ok := verifiedCache(path); ok {
		return path, nil
	}
	client := &http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		host := req.URL.Hostname()
		if len(via) > 5 || req.URL.Scheme != "https" || (host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
			return errors.New("invalid component download redirect")
		}
		return nil
	}}
	asset := name + ".gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/jaydenluo/TermFerry/releases/tags/v"+version, nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("database component release lookup: HTTP %d", res.StatusCode)
	}
	var release struct {
		Draft  bool
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name, Digest string
			Size         int64
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&release); err != nil {
		return "", err
	}
	if !release.Draft && release.Tag == "v"+version {
		for _, a := range release.Assets {
			if a.Name == asset {
				return path, download(ctx, client, releaseBase+release.Tag+"/"+asset, path, a.Digest, a.Size)
			}
		}
	}
	return "", errors.New("matching database component was not published")
}

func verifiedCache(path string) bool {
	checksum, err := os.ReadFile(path + ".sha256")
	if err != nil || len(checksum) != 64 {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxExecutable {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, io.LimitReader(f, maxExecutable+1))
	return err == nil && hex.EncodeToString(h.Sum(nil)) == string(checksum)
}

func download(ctx context.Context, client *http.Client, url, path, digest string, size int64) error {
	want, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	if err != nil || !strings.HasPrefix(digest, "sha256:") || len(want) != sha256.Size || size <= 0 || size > maxArchive {
		return errors.New("invalid database component checksum or size")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(path), ".download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("database component download: HTTP %d", response.StatusCode)
	}
	archive, err := os.Create(filepath.Join(work, "archive.gz"))
	if err != nil {
		return err
	}
	defer archive.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(archive, hash), io.LimitReader(response.Body, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(hex.EncodeToString(want)) {
		return errors.New("database component checksum verification failed")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	staged := filepath.Join(work, "component")
	file, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	hash.Reset()
	n, err = io.Copy(io.MultiWriter(file, hash), io.LimitReader(reader, maxExecutable+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if n <= 0 || n > maxExecutable {
		return errors.New("invalid database component executable size")
	}
	if err := os.WriteFile(staged+".sha256", []byte(hex.EncodeToString(hash.Sum(nil))), 0600); err != nil {
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		return err
	}
	return os.Rename(staged+".sha256", path+".sha256")
}
