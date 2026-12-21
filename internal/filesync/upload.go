package filesync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

func validSyncPath(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00")
}

func uploadDirectory(tree Tree, dir string, rules filter) error {
	if !validSyncPath(dir) {
		return errors.New("请选择同步根目录内的本机目录")
	}
	for parent := dir; parent != "."; parent = path.Dir(parent) {
		if rules.excludesDirectory(parent) {
			return fmt.Errorf("目录已被同步规则排除: %s", parent)
		}
	}
	info, err := checkedPath(tree, dir, false)
	if err != nil {
		return err
	}
	if !info.Exists || !info.Mode.IsDir() {
		return fmt.Errorf("本机目录不存在或不是普通目录: %s", dir)
	}
	return nil
}

type UploadEntry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
}

// ListUploadDirectories returns immediate child directories allowed by the task's exclusions.
func ListUploadDirectories(task Task, source Tree, dir string) ([]string, error) {
	children, err := ListUploadEntries(task, source, dir)
	directories := []string{}
	for _, child := range children {
		if child.Directory {
			directories = append(directories, child.Name)
		}
	}
	return directories, err
}

// ListUploadEntries returns the browsable directories and uploadable files at one level.
func ListUploadEntries(task Task, source Tree, dir string) ([]UploadEntry, error) {
	rules, err := makeFilter(task)
	if err != nil {
		return nil, err
	}
	if err := uploadDirectory(source, dir, rules); err != nil {
		return nil, err
	}
	children, err := source.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries := []UploadEntry{}
	for _, child := range children {
		name := child.Name()
		if name == "." || strings.Contains(name, "/") || !validSyncPath(name) || isSyncTemporary(name) {
			continue
		}
		relative := path.Join(dir, name)
		if child.IsDir() && !rules.excludesDirectory(relative) || child.Mode().IsRegular() && rules.allowed(relative) {
			entries = append(entries, UploadEntry{Name: name, Directory: child.IsDir()})
		}
	}
	slices.SortFunc(entries, func(a, b UploadEntry) int {
		if a.Directory != b.Directory {
			if a.Directory {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return entries, nil
}

func uploadFileStamp(source Tree, name string, rules filter) (stamp, error) {
	if !validSyncPath(name) || name == "." || isSyncTemporary(path.Base(name)) || !rules.allowed(name) {
		return stamp{}, fmt.Errorf("文件不在同步范围内: %s", name)
	}
	if err := uploadDirectory(source, path.Dir(name), rules); err != nil {
		return stamp{}, err
	}
	item, err := checkedPath(source, name, false)
	if err != nil {
		return stamp{}, err
	}
	if item.Exists && !item.Mode.IsRegular() {
		return stamp{}, fmt.Errorf("本机路径不是普通文件: %s", name)
	}
	return item, nil
}

// PlanFileUpload plans only explicit regular files, relative to the task root.
func PlanFileUpload(ctx context.Context, task Task, source Tree, paths []string) ([]Change, error) {
	rules, err := makeFilter(task)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	var changes []Change
	seen := map[string]bool{}
	for _, name := range paths {
		if err := Checkpoint(ctx); err != nil {
			return nil, err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		item, err := uploadFileStamp(source, name, rules)
		if err != nil {
			return nil, err
		}
		if !item.Exists {
			return nil, fmt.Errorf("本机文件不存在: %s", name)
		}
		if err := checkUploadCase(names, name); err != nil {
			return nil, err
		}
		changes = append(changes, Change{Path: name, Action: "copy", Bytes: item.Size, source: item, upload: true})
	}
	return changes, nil
}

func checkUploadCase(names map[string]string, name string) error {
	for current := name; current != "."; current = path.Dir(current) {
		key := strings.ToLower(current)
		if previous, ok := names[key]; ok {
			if previous != current {
				return fmt.Errorf("路径大小写冲突: %s 与 %s", previous, current)
			}
			break
		}
		names[key] = current
	}
	return nil
}

// PlanDirectoryUpload inventories one local subtree using paths relative to the task root.
func PlanDirectoryUpload(ctx context.Context, task Task, source Tree, dir string, remaining map[string]string) ([]Change, error) {
	rules, err := makeFilter(task)
	if err != nil {
		return nil, err
	}
	if err := uploadDirectory(source, dir, rules); err != nil {
		return nil, err
	}
	entries := map[string]stamp{}
	var empty map[string]bool
	if task.SyncEmptyDirectories {
		empty = map[string]bool{}
	}
	if err := scanDirectory(ctx, source, dir, rules, entries, empty, &scanReporter{}); err != nil {
		return nil, err
	}
	if empty[dir] {
		info, err := source.Lstat(dir)
		if err != nil {
			return nil, err
		}
		entries[dir] = fingerprint(info)
	}
	names := map[string]string{}
	changes := []Change{}
	for name, info := range entries {
		if err := Checkpoint(ctx); err != nil {
			return nil, err
		}
		action := "copy"
		if empty[name] && info.Mode.IsDir() && rules.allowsEmptyDirectory(name) {
			action = "mkdir"
		} else if !info.Mode.IsRegular() || !rules.allowed(name) {
			continue
		}
		if err := checkUploadCase(names, name); err != nil {
			return nil, err
		}
		if remaining != nil && remaining[name] != action {
			continue
		}
		var size int64
		if action == "copy" {
			size = info.Size
		}
		changes = append(changes, Change{Path: name, Action: action, Bytes: size, source: info, upload: true})
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return changes, nil
}
