// Package update retrieves and verifies TermFerry's published release assets.
package update

import (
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
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	repository   = "jaydenluo/TermFerry"
	releaseAPI   = "https://api.github.com/repos/" + repository + "/releases/latest"
	ReleasesURL  = "https://github.com/" + repository + "/releases/latest"
	maxAssetSize = 256 << 20
)

var versionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type Release struct {
	Version string `json:"version"`
	asset   asset
}

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

func Check(ctx context.Context, current, suffix string) (Release, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	return check(ctx, client, releaseAPI, current, suffix)
}

func check(ctx context.Context, client *http.Client, endpoint, current, suffix string) (Release, error) {
	if suffix == "" {
		return Release{}, errors.New("automatic updates are unavailable on this platform")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	res, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub Releases returned HTTP %d", res.StatusCode)
	}

	var published struct {
		Tag        string  `json:"tag_name"`
		Draft      bool    `json:"draft"`
		Prerelease bool    `json:"prerelease"`
		Assets     []asset `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&published); err != nil {
		return Release{}, err
	}
	if published.Draft || published.Prerelease {
		return Release{}, nil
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
	url := "https://github.com/" + repository + "/releases/download/" + published.Tag + "/" + name
	for _, file := range published.Assets {
		if file.Name == name && file.URL == url && file.Size > 0 && file.Size <= maxAssetSize {
			digest, ok := strings.CutPrefix(file.Digest, "sha256:")
			if decoded, err := hex.DecodeString(digest); ok && err == nil && len(decoded) == sha256.Size {
				return Release{Version: published.Tag[1:], asset: file}, nil
			}
		}
	}
	return Release{}, errors.New("no verified update package for this platform")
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

func (release Release) download(ctx context.Context, client *http.Client, dir string) (string, error) {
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
	size, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(res.Body, release.asset.Size+1))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", err
	}
	if size != release.asset.Size || !strings.EqualFold("sha256:"+hex.EncodeToString(hash.Sum(nil)), release.asset.Digest) {
		return "", errors.New("update package failed SHA-256 verification")
	}
	return path, nil
}

// Install downloads and verifies the package, then prepares a platform-specific restart.
func (release Release) Install(ctx context.Context, beforeRestart func() error) error {
	dir, err := os.MkdirTemp("", "termferry-update-")
	if err != nil {
		return err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	client := &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, previous []*http.Request) error {
			host := req.URL.Hostname()
			if len(previous) >= 5 || req.URL.Scheme != "https" ||
				(host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
				return errors.New("unexpected update download redirect")
			}
			return nil
		},
	}
	pkg, err := release.download(ctx, client, dir)
	if err != nil {
		return err
	}
	if err := installPackage(ctx, pkg, beforeRestart); err != nil {
		return err
	}
	started = true
	return nil
}
