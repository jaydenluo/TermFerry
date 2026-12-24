package filesync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"
)

// Paste uses only selected local paths. It never creates a sync task or
// infers deletions from files found in the destination.
type Paste struct {
	Paths     []string
	Directory string
	Verify    bool
	Decide    func(PasteConflict) string
	Update    func(PasteProgress)
	completed map[string]bool
}

type PasteConflict struct {
	Name                   string
	SourceSize, TargetSize int64
	SourceTime, TargetTime time.Time
}

type PasteProgress struct {
	Current                      string
	Scanning                     bool
	Files, Done, Skipped, Failed int
	Total, Bytes                 int64
	Errors                       []string
}

type pasteItem struct {
	name   string
	source stamp
}

type pasteGroup struct {
	parent string
	items  []pasteItem
}

func insideDirectory(dir, name string) bool {
	rel, err := filepath.Rel(dir, name)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Check actual ancestors too, for case-insensitive volumes and aliased paths.
func containsDestination(source fs.FileInfo, dir string) bool {
	for {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, source) {
			return true
		}
		next := filepath.Dir(dir)
		if next == dir {
			return false
		}
		dir = next
	}
}

// Conservatively account for volumes that fold case or normalize Unicode.
func pasteName(name string) string {
	return strings.ToLower(norm.NFC.String(name))
}

func (p *Paste) Run(ctx context.Context) error {
	if len(p.Paths) == 0 || !filepath.IsAbs(p.Directory) {
		return errors.New("请先复制文件或文件夹，再选择目标目录")
	}
	dst, root, err := OpenLocal(p.Directory)
	if err != nil {
		return err
	}
	defer dst.Close()
	if p.completed == nil {
		p.completed = map[string]bool{}
	}
	var mu sync.Mutex
	state := PasteProgress{Scanning: true}
	last := time.Time{}
	notify := func(force bool) {
		if p.Update != nil && (force || time.Since(last) >= 80*time.Millisecond) {
			last = time.Now()
			p.Update(state)
		}
	}
	fail := func(name string, err error) {
		state.Failed++
		if len(state.Errors) < 20 {
			state.Errors = append(state.Errors, fmt.Sprintf("%s · %v", name, err))
		}
	}
	notify(true)
	var groups []*pasteGroup
	byParent := map[string]*pasteGroup{}
	seen := map[string]bool{}
	var selected []string
	targets := map[string]bool{}
	for _, raw := range p.Paths {
		if err := Checkpoint(ctx); err != nil {
			return err
		}
		if !filepath.IsAbs(raw) {
			return errors.New("剪贴板中包含无效路径")
		}
		raw = filepath.Clean(raw)
		if filepath.Dir(raw) == raw {
			return errors.New("不能直接复制整个卷")
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(raw))
		if err != nil {
			fail(raw, err)
			continue
		}
		full := filepath.Join(parent, filepath.Base(raw))
		if seen[full] {
			continue
		}
		seen[full] = true
		info, err := os.Lstat(full)
		if err != nil {
			fail(full, err)
			continue
		}
		if info.IsDir() && (insideDirectory(full, root) || containsDestination(info, root)) {
			return fmt.Errorf("不能将文件夹粘贴到自身或其子目录中：%s", full)
		}
		if existing, err := os.Lstat(filepath.Join(root, info.Name())); err == nil && os.SameFile(info, existing) {
			return fmt.Errorf("源和目标是同一项：%s", full)
		}
		selected = append(selected, full)
		targets[pasteName(info.Name())] = true
	}
	// A merge from one selection must not write into another selected source.
	// Also avoid copying children twice when Finder includes their parent.
	for _, full := range selected {
		if rel, err := filepath.Rel(root, full); err == nil && insideDirectory(root, full) {
			first, _, _ := strings.Cut(rel, string(filepath.Separator))
			if targets[pasteName(first)] {
				return fmt.Errorf("目标文件夹内包含待复制的源文件：%s", full)
			}
		}
		parent := filepath.Dir(full)
		nested := false
		for dir := parent; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if seen[dir] {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		group := byParent[parent]
		if group == nil {
			group = &pasteGroup{parent: parent}
			groups = append(groups, group)
			byParent[parent] = group
		}
		err = filepath.WalkDir(full, func(file string, d fs.DirEntry, walkErr error) error {
			if err := Checkpoint(ctx); err != nil {
				return err
			}
			if walkErr != nil {
				fail(file, walkErr)
				return nil
			}
			rel, err := filepath.Rel(parent, file)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(rel)
			if !validSyncPath(name) || isSyncTemporary(d.Name()) {
				if !validSyncPath(name) {
					fail(file, errors.New("文件名包含不支持的字符"))
				} else {
					state.Skipped++
				}
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if p.completed[file] {
				return nil
			}
			item, err := d.Info()
			if err != nil {
				fail(file, err)
				return nil
			}
			if !item.IsDir() && !item.Mode().IsRegular() {
				fail(file, errors.New("已跳过符号链接或特殊文件"))
				return nil
			}
			group.items = append(group.items, pasteItem{name, fingerprint(item)})
			if !item.IsDir() {
				state.Files++
				state.Total += item.Size()
			}
			state.Current = name
			notify(false)
			return nil
		})
		if err != nil {
			return err
		}
	}
	state.Scanning = false
	state.Current = ""
	notify(true)
	for _, g := range groups {
		if err := Checkpoint(ctx); err != nil {
			return err
		}
		src, _, err := OpenLocal(g.parent)
		if err != nil {
			fail(g.parent, err)
			continue
		}
		var changes []Change
		// The source may be case-sensitive while the destination is not.
		// Serialize colliding names so the normal target recheck catches aliases.
		projected := map[string]bool{}
		serialize := false
		for _, item := range g.items {
			if err := Checkpoint(ctx); err != nil {
				src.Close()
				return err
			}
			name := item.name
			origin := filepath.Join(g.parent, filepath.FromSlash(name))
			state.Current = name
			notify(false)
			old, err := checkedPath(dst, name, true)
			if err != nil {
				fail(name, err)
				continue
			}
			if item.source.Mode.IsDir() {
				if old.Exists && !old.Mode.IsDir() {
					fail(name, errors.New("目标位置存在同名文件"))
					continue
				}
				if !old.Exists {
					if err := dst.Mkdir(name); err != nil {
						fail(name, err)
					}
				}
				continue
			}
			if old.Exists {
				if !old.Mode.IsRegular() {
					fail(name, errors.New("目标不是普通文件"))
					continue
				}
				a, e1 := src.Lstat(name)
				b, e2 := dst.Lstat(name)
				if e1 != nil || e2 != nil || os.SameFile(a, b) {
					fail(name, errors.New("源和目标相同或已变更"))
					continue
				}
				choice := "skip"
				if p.Decide != nil {
					choice = p.Decide(PasteConflict{name, item.source.Size, old.Size, item.source.Time, old.Time})
				}
				if choice == "cancel" {
					src.Close()
					return context.Canceled
				}
				if choice != "replace" && !(choice == "newer" && item.source.Time.After(old.Time)) {
					state.Skipped++
					state.Total -= item.source.Size
					p.completed[origin] = true
					continue
				}
			}
			key := pasteName(name)
			if projected[key] {
				serialize = true
			}
			projected[key] = true
			changes = append(changes, Change{Path: name, Action: "copy", Bytes: item.source.Size, source: item.source, target: old, verifyPaste: p.Verify})
		}
		transfer, workers := WithLocalCopy(ctx, g.parent, root, changes)
		if serialize {
			workers = 1
		}
		jobs := make(chan Change)
		var pool sync.WaitGroup
		for range min(workers, len(changes)) {
			pool.Go(func() {
				for change := range jobs {
					if Checkpoint(transfer) != nil {
						continue
					}
					mu.Lock()
					state.Current = change.Path
					notify(false)
					mu.Unlock()
					err := Apply(transfer, src, dst, change, func(n int64) { mu.Lock(); state.Bytes += n; notify(false); mu.Unlock() })
					mu.Lock()
					if err == nil {
						state.Done++
						p.completed[filepath.Join(g.parent, filepath.FromSlash(change.Path))] = true
					} else if ctx.Err() == nil {
						fail(change.Path, err)
					}
					mu.Unlock()
				}
			})
		}
	send:
		for _, change := range changes {
			select {
			case jobs <- change:
			case <-ctx.Done():
				break send
			}
		}
		close(jobs)
		pool.Wait()
		src.Close()
	}
	notify(true)
	if err := ctx.Err(); err != nil {
		return err
	}
	if state.Failed > 0 {
		return fmt.Errorf("%d 项未能复制", state.Failed)
	}
	return nil
}
