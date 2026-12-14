// Package update retrieves and verifies TermFerry's published release assets.
package update

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	repository      = "jaydenluo/TermFerry"
	githubDownloads = "https://github.com/" + repository
	manifestURL     = "https://jaydenluo.github.io/TermFerry/latest.json"
	maxManifestSize = 64 << 10
	ReleasesURL     = "https://github.com/" + repository + "/releases/latest"
	maxAssetSize    = 256 << 20
)

//go:embed mirror-url.txt
var mirrorConfig string

var versionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type Release struct {
	Version   string `json:"version"`
	asset     asset
	alternate string
}

type InstallProgress struct {
	Stage  string `json:"stage"`
	Bytes  int64  `json:"bytes"`
	Total  int64  `json:"total"`
	Source string `json:"source,omitempty"`
}

type downloadProgress struct {
	InstallProgress
	report     func(InstallProgress)
	lastReport time.Time
}

func (p *downloadProgress) Write(data []byte) (int, error) {
	p.Bytes += int64(len(data))
	now := time.Now()
	if p.Bytes < p.Total && now.Sub(p.lastReport) >= 200*time.Millisecond {
		p.report(p.InstallProgress)
		p.lastReport = now
	}
	return len(data), nil
}

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

func Check(ctx context.Context, current, suffix string) (Release, error) {
	if suffix == "" {
		return Release{}, errors.New("automatic updates are unavailable on this platform")
	}
	client := &http.Client{
		Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return checkSources(ctx, client, mirrorBase(), manifestURL, current, suffix)
}

func mirrorBase() string {
	base := strings.TrimRight(strings.TrimSpace(mirrorConfig), "/")
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return ""
	}
	return base
}

func checkSources(ctx context.Context, client *http.Client, mirror, upstream, current, suffix string) (Release, error) {
	release, err := check(ctx, client, upstream, current, suffix)
	if err != nil {
		return Release{}, fmt.Errorf("verify release via GitHub: %w", err)
	}
	// Mirror downloads use the same size and digest from the GitHub manifest.
	if mirror != "" && release.Version != "" {
		release.alternate = packageURL(mirror, "v"+release.Version, release.asset.Name)
	}
	return release, nil
}

func check(ctx context.Context, client *http.Client, endpoint, current, suffix string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("TermFerry update manifest returned HTTP %d", res.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, maxManifestSize+1))
	if err != nil {
		return Release{}, err
	}
	if len(body) > maxManifestSize {
		return Release{}, errors.New("TermFerry update manifest is too large")
	}
	var published struct {
		Schema int     `json:"schema"`
		Tag    string  `json:"tag_name"`
		Assets []asset `json:"assets"`
	}
	if err := json.Unmarshal(body, &published); err != nil {
		return Release{}, fmt.Errorf("invalid TermFerry update manifest: %w", err)
	}
	if published.Schema != 1 {
		return Release{}, errors.New("unsupported TermFerry update manifest schema")
	}
	latest, err := versionParts(published.Tag)
	if err != nil || !strings.HasPrefix(published.Tag, "v") {
		return Release{}, errors.New("invalid TermFerry release tag")
	}
	installed, err := versionParts(current)
	if err != nil {
		return Release{}, err
	}
	if slices.Compare(latest[:], installed[:]) <= 0 {
		return Release{}, nil
	}

	name := "TermFerry-" + published.Tag + "-" + suffix
	expectedURL := packageURL(githubDownloads, published.Tag, name)
	for _, file := range published.Assets {
		if file.Name == name && file.URL == expectedURL && file.Size > 0 && file.Size <= maxAssetSize {
			digest, ok := strings.CutPrefix(file.Digest, "sha256:")
			if decoded, err := hex.DecodeString(digest); ok && err == nil && len(decoded) == sha256.Size {
				return Release{Version: published.Tag[1:], asset: file}, nil
			}
		}
	}
	return Release{}, errors.New("no verified update package for this platform")
}

func packageURL(base, tag, name string) string {
	return base + "/releases/download/" + tag + "/" + name
}

func versionParts(version string) ([3]uint64, error) {
	var parts [3]uint64
	matches := versionPattern.FindStringSubmatch(version)
	if len(matches) == 0 {
		return parts, fmt.Errorf("invalid version %q", version)
	}
	for i, part := range matches[1:] {
		number, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return parts, err
		}
		parts[i] = number
	}
	return parts, nil
}

func (release Release) download(ctx context.Context, client *http.Client, dir string, report func(InstallProgress)) (string, error) {
	progress := downloadProgress{
		InstallProgress: InstallProgress{Stage: "downloading", Total: release.asset.Size},
		report:          report,
	}
	report(progress.InstallProgress)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.asset.URL, nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("update download returned HTTP %d", res.StatusCode)
	}

	path := filepath.Join(dir, release.asset.Name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(file, hash, &progress), io.LimitReader(res.Body, release.asset.Size+1))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", err
	}
	if size != release.asset.Size {
		return "", errors.New("update package failed SHA-256 verification")
	}
	progress.Stage = "verifying"
	report(progress.InstallProgress)
	if !strings.EqualFold("sha256:"+hex.EncodeToString(hash.Sum(nil)), release.asset.Digest) {
		return "", errors.New("update package failed SHA-256 verification")
	}
	return path, nil
}

// Prepared holds the verified files until the user chooses to restart.
type Prepared struct {
	Version string
	dir     string
	work    string
	restart func() error
}

// Restart hands the prepared update to the platform's restart process.
func (p *Prepared) Restart() error {
	return p.restart()
}

// Discard removes the staging files when they have not been handed off.
func (p *Prepared) Discard() {
	_ = os.RemoveAll(p.work)
	_ = os.RemoveAll(p.dir)
}

// Prepare downloads, verifies, and stages the package for a later restart.
func (release Release) Prepare(ctx context.Context, report func(InstallProgress)) (*Prepared, error) {
	dir, err := os.MkdirTemp("", "termferry-update-")
	if err != nil {
		return nil, err
	}
	prepared := &Prepared{Version: release.Version, dir: dir}
	ready := false
	defer func() {
		if !ready {
			prepared.Discard()
		}
	}()
	client := &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, previous []*http.Request) error {
			host := req.URL.Hostname()
			origin := previous[0].URL
			sameOrigin := strings.EqualFold(req.URL.Host, origin.Host)
			githubAsset := origin.Hostname() == "github.com" &&
				(host == "github.com" || host == "release-assets.githubusercontent.com" || host == "objects.githubusercontent.com")
			if len(previous) >= 5 || req.URL.Scheme != "https" ||
				req.URL.User != nil || (!sameOrigin && !githubAsset) {
				return errors.New("unexpected update download redirect")
			}
			return nil
		},
	}
	pkg, source, err := release.downloadFastest(ctx, client, dir, report)
	if err != nil {
		return nil, err
	}
	report(InstallProgress{Stage: "staging", Bytes: release.asset.Size, Total: release.asset.Size, Source: source})
	if err := prepared.stage(ctx, pkg); err != nil {
		return nil, err
	}
	ready = true
	return prepared, nil
}

func (release Release) downloadFastest(ctx context.Context, client *http.Client, dir string, report func(InstallProgress)) (string, string, error) {
	if release.alternate == "" {
		path, err := release.download(ctx, client, dir, report)
		return path, "", err
	}

	raceDir, err := os.MkdirTemp(dir, "routes-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(raceDir)
	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	type result struct {
		path, source string
		err          error
	}
	results := make(chan result, 2)
	progress := make(chan InstallProgress, 8)
	for index, address := range []string{release.asset.URL, release.alternate} {
		route := release
		route.asset.URL = address
		go func() {
			source := "website"
			if strings.HasPrefix(address, githubDownloads+"/") {
				source = "github"
			}
			lane := filepath.Join(raceDir, strconv.Itoa(index))
			if err := os.Mkdir(lane, 0700); err != nil {
				results <- result{source: source, err: err}
				return
			}
			path, err := route.download(raceCtx, client, lane, func(next InstallProgress) {
				next.Source = source
				select {
				case progress <- next:
				case <-raceCtx.Done():
				}
			})
			results <- result{path, source, err}
		}()
	}
	var winner result
	var failures []error
	var downloaded int64 = -1
	for remaining := 2; remaining > 0; {
		select {
		case next := <-progress:
			if winner.path == "" && next.Stage == "downloading" && next.Bytes > downloaded {
				downloaded = next.Bytes
				report(next)
			}
		case finished := <-results:
			remaining--
			if finished.err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", finished.source, finished.err))
			} else if winner.path == "" {
				winner = finished
				cancel()
			}
		}
	}
	if winner.path == "" {
		return "", "", errors.Join(failures...)
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, release.asset.Name)
	if err := os.Rename(winner.path, path); err != nil {
		return "", "", err
	}
	report(InstallProgress{Stage: "verifying", Bytes: release.asset.Size, Total: release.asset.Size, Source: winner.source})
	return path, winner.source, nil
}
