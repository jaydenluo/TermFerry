package filesync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"
)

type FileVersion struct {
	Bytes    int64  `json:"bytes"`
	Modified string `json:"modified"`
}

func fileVersion(file stamp) *FileVersion {
	if !file.Exists {
		return nil
	}
	return &FileVersion{Bytes: file.Size, Modified: file.Time.Format(time.RFC3339Nano)}
}

func digestFile(ctx context.Context, tree Tree, name string, size int64) (string, error) {
	if err := Checkpoint(ctx); err != nil {
		return "", err
	}
	if remote, ok := tree.(RemoteTree); ok && size >= 256<<10 {
		if digest, ok := remote.remoteHash(ctx, name); ok {
			return digest, nil
		}
		if err := Checkpoint(ctx); err != nil {
			return "", err
		}
	}
	reader, err := tree.Open(name)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, err = io.Copy(progressWriter{ctx, hash, func(int64) {}}, reader)
	if err := errors.Join(err, reader.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func checkedDigest(ctx context.Context, tree Tree, name string, expected stamp) (string, error) {
	before, err := checkedPath(tree, name, false)
	if err != nil {
		return "", err
	}
	if before != expected {
		return "", errors.New("预览后文件已变更，请重新比较")
	}
	if !expected.Exists {
		return "", nil
	}
	hash, err := digestFile(ctx, tree, name, expected.Size)
	if err != nil {
		return "", err
	}
	after, err := checkedPath(tree, name, false)
	if err == nil && after != before {
		err = errors.New("读取期间文件已变更，请重新比较")
	}
	return hash, err
}

func verifyPair(ctx context.Context, source, target Tree, change Change) error {
	for _, file := range []struct {
		tree  Tree
		name  string
		stamp stamp
		hash  string
	}{
		{source, change.Path, change.source, change.sourceHash},
		{target, change.Path, change.target, change.targetHash},
	} {
		actual, err := checkedDigest(ctx, file.tree, file.name, file.stamp)
		if err != nil {
			return err
		}
		if actual != file.hash {
			return errors.New("预览后文件内容已变更，请重新比较")
		}
	}
	return nil
}

// HasDigests reports whether a previous two-way plan recorded the file contents.
func (s DirectorySnapshot) HasDigests() bool { return s.digests != nil }

// CompareTwoWay detects changes against the last common content of each path.
// The returned snapshot includes the digests for later direction switches.
func (s DirectorySnapshot) CompareTwoWay(ctx context.Context, left, right Tree, baseline map[string]string) ([]Change, map[string]string, map[string]DirectorySize, DirectorySnapshot, error) {
	result, rules := s.entries, s.rules
	digests := s.digests
	if !s.HasDigests() {
		digests = make(map[string][2]string)
	}
	paths := make(map[string]bool)
	for _, entries := range []map[string]stamp{result.from, result.to} {
		for name := range entries {
			paths[name] = true
		}
	}
	common := make(map[string]string, len(paths))
	changes := []Change{}
	for name := range paths {
		if err := Checkpoint(ctx); err != nil {
			return nil, nil, nil, s, err
		}
		l, r := result.from[name], result.to[name]
		inScope := rules.inScope(name)
		if l.Mode.IsDir() || r.Mode.IsDir() {
			// Directory filters may explicitly match a trailing slash.
			if !inScope && (!rules.inScope(name+"/") || matches(rules.exclude, name)) ||
				matches(rules.exclude, name+"/") {
				continue
			}
			if l.Exists && r.Exists && l.Mode.IsDir() != r.Mode.IsDir() {
				return nil, nil, nil, s, fmt.Errorf("同步路径类型冲突: %s", name)
			}
			if result.fromEmpty[name] && !r.Exists {
				changes = append(changes, Change{Path: name, Action: "mkdir", Direction: "left", source: l})
			}
			if result.toEmpty[name] && !l.Exists {
				changes = append(changes, Change{Path: name, Action: "mkdir", Direction: "right", source: r})
			}
			continue
		}
		if !inScope {
			continue
		}
		if l.Exists && !l.Mode.IsRegular() || r.Exists && !r.Mode.IsRegular() {
			if l.Mode.IsRegular() && l.Exists || r.Mode.IsRegular() && r.Exists {
				return nil, nil, nil, s, fmt.Errorf("同步路径类型冲突: %s", name)
			}
			continue
		}
		pair := digests[name]
		if !s.HasDigests() {
			lh, err := checkedDigest(ctx, left, name, l)
			if err != nil {
				return nil, nil, nil, s, fmt.Errorf("%s: %w", name, err)
			}
			rh, err := checkedDigest(ctx, right, name, r)
			if err != nil {
				return nil, nil, nil, s, fmt.Errorf("%s: %w", name, err)
			}
			pair = [2]string{lh, rh}
			digests[name] = pair
		}
		lh, rh := pair[0], pair[1]
		if lh == rh {
			common[name] = lh
			continue
		}
		change := Change{Path: name, Action: "conflict", Left: fileVersion(l), Right: fileVersion(r),
			source: l, target: r, sourceHash: lh, targetHash: rh, Review: true}
		base, seen := baseline[name]
		if seen {
			common[name] = base
		}
		switch {
		case seen && lh == base || !seen && !l.Exists:
			change = change.takeSide("right")
		case seen && rh == base || !seen && !r.Exists:
			change = change.takeSide("left")
		}
		changes = append(changes, change)
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	directories, err := summarizeDirectories(ctx, changes, rules, result.from, result.to)
	s.digests = digests
	return changes, common, directories, s, err
}

func (f filter) inScope(name string) bool {
	if !f.allowed(name) {
		return false
	}
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		if matches(f.exclude, parent) || matches(f.exclude, parent+"/") {
			return false
		}
	}
	return true
}

func (c Change) takeSide(side string) Change {
	if side == "right" {
		c.source, c.target = c.target, c.source
		c.sourceHash, c.targetHash = c.targetHash, c.sourceHash
	}
	c.Direction = side
	c.Review = false
	switch {
	case !c.source.Exists:
		c.Action = "delete"
	case c.target.Exists:
		c.Action, c.Bytes = "replace", c.source.Size
	default:
		c.Action, c.Bytes = "copy", c.source.Size
	}
	return c
}

// Resolve translates a user choice into a filesystem operation.
func (c Change) Resolve(choice string) (Change, error) {
	if c.Action != "conflict" {
		if choice == "" && !c.Review || choice == "overwrite" && c.Action == "replace" {
			return c, nil
		}
		return Change{}, errors.New("请确认要覆盖的文件")
	}
	switch choice {
	case "left", "right":
		return c.takeSide(choice), nil
	}
	return Change{}, errors.New("请选择冲突文件的处理方式")
}

// ApplyResolved reports the content that both sides share after a successful operation.
func ApplyResolved(ctx context.Context, source, target Tree, change Change, onBytes func(int64), transfer ...StagedTransfer) (map[string]string, error) {
	if err := Apply(ctx, source, target, change, onBytes, transfer...); err != nil {
		return nil, err
	}
	return map[string]string{change.Path: change.sourceHash}, nil
}
