package filesync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

// Endpoint 表示已保存主机或本机上的同步根目录。
type Endpoint struct {
	ServerID       string `json:"serverId"`
	Path           string `json:"path"`
	NeedsLocalPath bool   `json:"needsLocalPath,omitempty"`
}

// Task 保存目录、方向、策略及最近一次执行结果。
type Task struct {
	ID                    string   `json:"id"`
	Name                  string   `json:"name"`
	Left                  Endpoint `json:"left"`
	Right                 Endpoint `json:"right"`
	Direction             string   `json:"direction"`
	Policy                string   `json:"policy"`
	SyncEmptyDirectories  bool     `json:"syncEmptyDirectories"`
	BackupBeforeOverwrite bool     `json:"backupBeforeOverwrite,omitempty"`
	DeleteTargetOnly      bool     `json:"deleteTargetOnly,omitempty"`
	Workers               int      `json:"workers,omitempty"`
	Transport             string   `json:"transport"`
	Include               string   `json:"include"`
	Exclude               string   `json:"exclude"`
	LastRun               string   `json:"lastRun"`
	LastResult            string   `json:"lastResult"`
}

// Change 是预览清单中的一项文件变更。
type Change struct {
	Path        string       `json:"path"`
	Action      string       `json:"action"`
	Bytes       int64        `json:"bytes"`
	Left        *FileVersion `json:"left,omitempty"`
	Right       *FileVersion `json:"right,omitempty"`
	Direction   string       `json:"direction,omitempty"`
	Review      bool         `json:"review,omitempty"`
	verifyPaste bool
	source      stamp
	target      stamp
	sourceHash  string
	targetHash  string
	credited    int64
	staged      string
	upload      bool
}

// DirectorySize reports the bytes in scope on each side. Nil means the directory is absent.
type DirectorySize struct {
	Left  *int64 `json:"left,omitempty"`
	Right *int64 `json:"right,omitempty"`
}

// Preview 将可执行的变更与当前目录绑定。
type Preview struct {
	ID          string                   `json:"id"`
	Changes     []Change                 `json:"changes"`
	Directories map[string]DirectorySize `json:"directories,omitempty"`
	LeftRoot    string                   `json:"leftRoot"`
	RightRoot   string                   `json:"rightRoot"`
}

// Comparison 保存最近一次比较的只读结果。
type Comparison struct {
	ComparedAt  string                   `json:"comparedAt"`
	Direction   string                   `json:"direction"`
	Changes     []Change                 `json:"changes"`
	Directories map[string]DirectorySize `json:"directories,omitempty"`
	LeftRoot    string                   `json:"leftRoot"`
	RightRoot   string                   `json:"rightRoot"`
}

// Progress 汇总文件级进度和失败项。
type Progress struct {
	TaskID          string   `json:"taskId"`
	UploadDirectory string   `json:"uploadDirectory,omitempty"`
	UploadFiles     int      `json:"uploadFiles,omitempty"`
	Retryable       bool     `json:"retryable"`
	ID              string   `json:"id"`
	State           string   `json:"state"`
	Total           int      `json:"total"`
	Completed       int      `json:"completed"`
	Bytes           int64    `json:"bytes"`
	TotalBytes      int64    `json:"totalBytes"`
	Current         string   `json:"current"`
	Errors          []string `json:"errors"`
	Paused          bool     `json:"paused"`
	Method          string   `json:"method,omitempty"`
	Speed           int64    `json:"speed,omitempty"`
	Average         int64    `json:"average,omitempty"`
	ETA             int64    `json:"eta,omitempty"`
	Resumed         int64    `json:"resumed,omitempty"`
}

// Tree 在同步根目录内操作，以斜杠表示相对路径。
type Tree interface {
	Lstat(string) (fs.FileInfo, error)
	ReadDir(string) ([]fs.FileInfo, error)
	Open(string) (io.ReadCloser, error)
	Create(string, fs.FileMode) (io.WriteCloser, error)
	Mkdir(string) error
	Replace(string, string, bool) error
	Remove(string) error
	SetTime(string, time.Time) error
}

type stamp struct {
	Mode   fs.FileMode
	Size   int64
	Time   time.Time
	Exists bool
}

func fingerprint(info fs.FileInfo) stamp {
	return stamp{Mode: info.Mode(), Size: info.Size(), Time: info.ModTime().UTC(), Exists: true}
}

// Validate 校验任务设置和过滤表达式。
func Validate(task Task) error {
	if task.Left.NeedsLocalPath || task.Right.NeedsLocalPath {
		return errors.New("请编辑同步任务并重新指定本机目录")
	}
	return ValidateImportedTask(task)
}

// ValidateImportedTask allows unresolved local directories while checking the rest of the task.
func ValidateImportedTask(task Task) error {
	if strings.TrimSpace(task.Left.Path) == "" || strings.TrimSpace(task.Right.Path) == "" {
		return errors.New("请填写两侧目录")
	}
	if task.Direction != "right" && task.Direction != "left" {
		return errors.New("请选择同步方向")
	}
	if task.Policy != "update" && task.Policy != "mirror" && task.Policy != "two-way" {
		return errors.New("请选择同步策略")
	}
	if task.Workers < 0 || task.Workers > 16 {
		return errors.New("并行复制数需要在 1 到 16 之间，或选择自动设置")
	}
	switch task.Transport {
	case "", "auto", "sftp":
	case "rsync":
		if task.Left.ServerID != "" && task.Right.ServerID != "" {
			return errors.New("两台远程主机请选择服务器直传")
		}
	case "direct":
		if task.Left.ServerID == "" || task.Right.ServerID == "" {
			return errors.New("服务器直传需要两侧都是远程主机")
		}
	default:
		return errors.New("请选择有效的传输方式")
	}
	for _, endpoint := range []Endpoint{task.Left, task.Right} {
		if strings.ContainsRune(endpoint.Path, 0) ||
			endpoint.ServerID == "" && !endpoint.NeedsLocalPath && !filepath.IsAbs(endpoint.Path) ||
			endpoint.ServerID != "" && !path.IsAbs(endpoint.Path) {
			return errors.New("两侧目录都需要使用绝对路径")
		}
	}
	_, err := makeFilter(task)
	return err
}

// globRules 支持常用的 glob 语法。每行都是相对同步根目录的路径。
// * 匹配单层字符，** 可跨目录，? 匹配单个字符，[abc]/[!0-9] 是字符组，
// {jpg,png} 是可选分支，所有规则都不区分大小写。
func globRules(lines string) ([]*regexp.Regexp, error) {
	var rules []*regexp.Regexp
	for _, line := range strings.Split(lines, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "/") || strings.Contains(line, "\\") {
			return nil, fmt.Errorf("过滤规则 %q 请使用相对路径和 /", line)
		}
		var rule strings.Builder
		rule.WriteString("^")
		for len(line) > 0 {
			switch {
			case line[0] == '{':
				end := strings.IndexByte(line, '}')
				if end <= 1 || !strings.Contains(line[1:end], ",") {
					rule.WriteString("\\{")
					break
				}
				parts := strings.Split(line[1:end], ",")
				rule.WriteString("(?:")
				for i, part := range parts {
					if i > 0 {
						rule.WriteString("|")
					}
					rule.WriteString(regexp.QuoteMeta(part))
				}
				rule.WriteString(")")
				line = line[end:]
			case line[0] == '[':
				end := strings.IndexByte(line, ']')
				if end <= 1 {
					rule.WriteString("\\[")
					break
				}
				class := line[1:end]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				rule.WriteString("[" + class + "]")
				line = line[end:]
			case strings.HasPrefix(line, "**/"):
				rule.WriteString("(?:.*/)?")
				line = line[2:]
			case strings.HasPrefix(line, "**"):
				rule.WriteString(".*")
				line = line[1:]
			case line[0] == '*':
				rule.WriteString("[^/]*")
			case line[0] == '?':
				rule.WriteString("[^/]")
			default:
				_, width := utf8.DecodeRuneInString(line)
				rule.WriteString(regexp.QuoteMeta(line[:width]))
				line = line[width-1:]
			}
			line = line[1:]
		}
		compiled, err := regexp.Compile("(?si)" + rule.String() + "$")
		if err != nil {
			return nil, fmt.Errorf("过滤规则无效: %w", err)
		}
		rules = append(rules, compiled)
	}
	return rules, nil
}

type filter struct{ include, exclude []*regexp.Regexp }

func makeFilter(task Task) (filter, error) {
	include, err := globRules(task.Include)
	if err != nil {
		return filter{}, err
	}
	exclude, err := globRules(task.Exclude)
	return filter{include, exclude}, err
}

func matches(rules []*regexp.Regexp, name string) bool {
	return slices.ContainsFunc(rules, func(rule *regexp.Regexp) bool { return rule.MatchString(name) })
}

func (f filter) allowed(name string) bool {
	if matches(f.exclude, name) {
		return false
	}
	if len(f.include) == 0 || matches(f.include, name) {
		return true
	}
	// A directory include also includes everything below that directory,
	// matching the way users expect a trailing-slash folder rule to work.
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		if matches(f.include, parent) || matches(f.include, parent+"/") {
			return true
		}
	}
	return false
}

func (f filter) excludesDirectory(name string) bool {
	return matches(f.exclude, name) || matches(f.exclude, name+"/")
}

func (f filter) allowsEmptyDirectory(name string) bool {
	return !f.excludesDirectory(name) &&
		(len(f.include) == 0 || matches(f.include, name) || matches(f.include, name+"/"))
}

// ScanProgress 是一次同步预览的目录扫描快照。
type ScanProgress struct {
	Side        string   `json:"side"`
	Phase       string   `json:"phase"`
	Current     string   `json:"current"`
	Recent      []string `json:"recent"`
	Directories int      `json:"directories"`
	Files       int      `json:"files"`
}

type scanReporter struct {
	progress ScanProgress
	notify   func(ScanProgress)
	mu       sync.Mutex
	queued   ScanProgress
	timer    *time.Timer
	last     time.Time
}

func isSyncTemporary(name string) bool {
	id, ok := strings.CutPrefix(name, ".termferry-sync-")
	if !ok {
		return false
	}
	_, err := uuid.Parse(id)
	return err == nil
}

func (r *scanReporter) emit(force bool) {
	if r.notify == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queued = r.progress
	r.queued.Recent = slices.Clone(r.progress.Recent)
	delay := 120*time.Millisecond - time.Since(r.last)
	if force || delay <= 0 {
		if r.timer != nil {
			r.timer.Stop()
			r.timer = nil
		}
		r.send()
		return
	}
	if r.timer == nil {
		var timer *time.Timer
		timer = time.AfterFunc(delay, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.timer == timer {
				r.timer = nil
				r.send()
			}
		})
		r.timer = timer
	}
}

func (r *scanReporter) send() {
	r.last = time.Now()
	r.notify(r.queued)
}

// scanDirectory 只进入实际目录，符号链接和其他特殊文件在清单中用于检测冲突。
func scanDirectory(ctx context.Context, tree Tree, dir string, rules filter, entries map[string]stamp, emptyDirs map[string]bool, report *scanReporter) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	var group sync.WaitGroup
	// Only directory reads run concurrently. Protect the inventory and reporter together.
	slots := make(chan struct{}, 3)
	var walk func(string) error
	walk = func(dir string) error {
		if err := Checkpoint(ctx); err != nil {
			return err
		}
		mu.Lock()
		report.progress.Current = dir
		report.emit(dir == ".")
		mu.Unlock()
		children, err := tree.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("读取 %s: %w", dir, err)
		}
		var subdirs []string
		mu.Lock()
		if emptyDirs != nil && dir != "." && len(children) == 0 {
			emptyDirs[dir] = true
		}
		report.progress.Directories++
		for _, child := range children {
			if err := Checkpoint(ctx); err != nil {
				mu.Unlock()
				return err
			}
			name := child.Name()
			if name == "." || !validSyncPath(name) || strings.Contains(name, "/") {
				mu.Unlock()
				return fmt.Errorf("无法同步文件名 %q", name)
			}
			if isSyncTemporary(name) {
				continue
			}
			relative := path.Join(dir, name)
			entries[relative] = fingerprint(child)
			if child.Mode().IsRegular() {
				report.progress.Files++
			}
			if child.IsDir() && !rules.excludesDirectory(relative) {
				subdirs = append(subdirs, relative)
				report.progress.Recent = append(report.progress.Recent, relative)
				if len(report.progress.Recent) > 8 {
					report.progress.Recent = report.progress.Recent[1:]
				}
			}
		}
		report.emit(false)
		mu.Unlock()
		for _, subdir := range subdirs {
			select {
			case slots <- struct{}{}:
				group.Go(func() {
					defer func() { <-slots }()
					if err := walk(subdir); err != nil {
						cancel(err)
					}
				})
			default:
				if err := walk(subdir); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(dir); err != nil {
		cancel(err)
	}
	group.Wait()
	return context.Cause(ctx)
}

type scanResult struct {
	from, to           map[string]stamp
	fromEmpty, toEmpty map[string]bool
}

func scanTrees(ctx context.Context, rules filter, source, target Tree, sourceSide, targetSide string, empty bool, updates ...func(ScanProgress)) (scanResult, error) {
	from, to := map[string]stamp{}, map[string]stamp{}
	var leftEmpty, rightEmpty map[string]bool
	if empty {
		leftEmpty = make(map[string]bool)
		rightEmpty = make(map[string]bool)
	}
	var notify func(ScanProgress)
	if len(updates) > 0 {
		var callbacks sync.Mutex
		if updates[0] != nil {
			notify = func(progress ScanProgress) { callbacks.Lock(); defer callbacks.Unlock(); updates[0](progress) }
		}
	}
	scanCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var group sync.WaitGroup
	for _, side := range []struct {
		name, label string
		tree        Tree
		entries     map[string]stamp
		emptyDirs   map[string]bool
	}{
		{sourceSide, "源", source, from, leftEmpty},
		{targetSide, "目标", target, to, rightEmpty},
	} {
		group.Go(func() {
			report := scanReporter{progress: ScanProgress{Side: side.name, Phase: "scanning"}, notify: notify}
			if err := scanDirectory(scanCtx, side.tree, ".", rules, side.entries, side.emptyDirs, &report); err != nil {
				report.progress.Phase = "failed"
				report.emit(true)
				cancel(fmt.Errorf("读取%s目录: %w", side.label, err))
				return
			}
			report.progress.Phase = "complete"
			report.progress.Current = ""
			report.emit(true)
		})
	}
	group.Wait()
	if err := context.Cause(scanCtx); err != nil {
		return scanResult{}, err
	}
	if notify != nil {
		notify(ScanProgress{Phase: "comparing"})
	}
	// 使用保守的大小写检测，避免大小写不敏感的目标把两个路径当作同一个文件。
	names := map[string]string{}
	for _, entries := range []map[string]stamp{from, to} {
		for name := range entries {
			key := strings.ToLower(name)
			if other, ok := names[key]; ok && other != name {
				return scanResult{}, fmt.Errorf("路径大小写冲突: %s 与 %s", other, name)
			}
			names[key] = name
		}
	}
	return scanResult{from, to, leftEmpty, rightEmpty}, nil
}

// summarizeDirectories uses all scanned files in scope, including files without changes.
func summarizeDirectories(ctx context.Context, changes []Change, rules filter, left, right map[string]stamp) (map[string]DirectorySize, error) {
	directories := make(map[string]DirectorySize)
	for _, change := range changes {
		if change.Action == "mkdir" {
			directories[change.Path] = DirectorySize{}
		}
		for parent := path.Dir(change.Path); parent != "."; parent = path.Dir(parent) {
			directories[parent] = DirectorySize{}
		}
	}
	if len(directories) == 0 {
		return directories, nil
	}

	for name := range directories {
		size := DirectorySize{}
		if left[name].Mode.IsDir() {
			size.Left = new(int64)
		}
		if right[name].Mode.IsDir() {
			size.Right = new(int64)
		}
		directories[name] = size
	}
	for index, entries := range []map[string]stamp{left, right} {
		for name, item := range entries {
			if err := Checkpoint(ctx); err != nil {
				return nil, err
			}
			if !item.Mode.IsRegular() || !rules.allowed(name) {
				continue
			}
			for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
				size := directories[parent]
				total := size.Left
				if index == 1 {
					total = size.Right
				}
				if total != nil {
					*total += item.Size
				}
			}
		}
	}
	return directories, nil
}

// DirectorySnapshot holds the scanned entries in left/right order.
type DirectorySnapshot struct {
	entries scanResult
	rules   filter
	digests map[string][2]string
}

// ScanForPreview reads both directories once for planning in either direction.
func ScanForPreview(ctx context.Context, task Task, left, right Tree, updates ...func(ScanProgress)) (DirectorySnapshot, error) {
	rules, err := makeFilter(task)
	if err != nil {
		return DirectorySnapshot{}, err
	}
	if task.Policy != "two-way" && task.Direction == "left" {
		entries, err := scanTrees(ctx, rules, right, left, "right", "left", task.SyncEmptyDirectories, updates...)
		return DirectorySnapshot{entries: entries.reversed(), rules: rules}, err
	}
	entries, err := scanTrees(ctx, rules, left, right, "left", "right", task.SyncEmptyDirectories, updates...)
	return DirectorySnapshot{entries: entries, rules: rules}, err
}

func (result scanResult) reversed() scanResult {
	return scanResult{from: result.to, to: result.from, fromEmpty: result.toEmpty, toEmpty: result.fromEmpty}
}

// Compare computes a one-way plan with the original incremental defaults.
func Compare(ctx context.Context, task Task, source, target Tree, updates ...func(ScanProgress)) ([]Change, error) {
	left, right := source, target
	if task.Direction == "left" {
		left, right = target, source
	}
	snapshot, err := ScanForPreview(ctx, task, left, right, updates...)
	if err != nil {
		return nil, err
	}
	return snapshot.compareOneWay(ctx, task, false)
}

// CompareOneWay generates changes and directory totals without accessing either filesystem.
func (s DirectorySnapshot) CompareOneWay(ctx context.Context, task Task) ([]Change, map[string]DirectorySize, error) {
	changes, err := s.compareOneWay(ctx, task, true)
	if err != nil {
		return nil, nil, err
	}
	directories, err := summarizeDirectories(ctx, changes, s.rules, s.entries.from, s.entries.to)
	return changes, directories, err
}

func (s DirectorySnapshot) compareOneWay(ctx context.Context, task Task, review bool) ([]Change, error) {
	result, rules := s.entries, s.rules
	sourceSide := "left"
	if task.Direction == "left" {
		sourceSide = "right"
		result = result.reversed()
	}
	from, to, emptyDirs := result.from, result.to, result.fromEmpty
	changes := []Change{}
	for name, item := range from {
		if err := Checkpoint(ctx); err != nil {
			return nil, err
		}
		emptyDir := emptyDirs[name]
		if emptyDir {
			if !rules.allowsEmptyDirectory(name) {
				continue
			}
		} else if !item.Mode.IsRegular() || !rules.allowed(name) {
			continue
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if existing := to[parent]; existing.Exists && !existing.Mode.IsDir() {
				return nil, fmt.Errorf("目标目录路径冲突: %s", parent)
			}
		}
		existing := to[name]
		if emptyDir {
			if existing.Exists && !existing.Mode.IsDir() {
				return nil, fmt.Errorf("目标目录路径冲突: %s", name)
			}
			if !existing.Exists {
				change := Change{Path: name, Action: "mkdir", source: item}
				if review {
					change.Left, change.Right = previewVersions(sourceSide, item, existing)
				}
				changes = append(changes, change)
			}
			continue
		}
		action := "copy"
		protected := false
		if existing.Exists {
			if !existing.Mode.IsRegular() {
				return nil, fmt.Errorf("目标文件类型冲突: %s", name)
			}
			srcTime := item.Time.Truncate(time.Second)
			dstTime := existing.Time.Truncate(time.Second)
			if srcTime.Equal(dstTime) && item.Size == existing.Size || !review && task.Policy == "update" && srcTime.Before(dstTime) {
				continue
			}
			protected = !srcTime.After(dstTime)
			action = "replace"
		}
		change := Change{Path: name, Action: action, Bytes: item.Size, source: item, target: existing, Review: review && protected}
		if review {
			change.Direction = sourceSide
			change.Left, change.Right = previewVersions(sourceSide, item, existing)
		}
		changes = append(changes, change)
	}
	if task.Policy == "mirror" {
		for name, item := range to {
			if from[name].Exists || !item.Mode.IsRegular() || !rules.allowed(name) {
				continue
			}
			blocked := false
			for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
				if entry := from[parent]; entry.Exists && !entry.Mode.IsDir() {
					blocked = true
					break
				}
			}
			if !blocked {
				change := Change{Path: name, Action: "delete", target: item}
				if review {
					change.Left, change.Right = previewVersions(sourceSide, from[name], item)
				}
				changes = append(changes, change)
			}
		}
	}
	slices.SortFunc(changes, func(a, b Change) int {
		if (a.Action == "delete") != (b.Action == "delete") {
			if a.Action == "delete" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Path, b.Path)
	})
	return changes, nil
}

func previewVersions(sourceSide string, source, target stamp) (*FileVersion, *FileVersion) {
	if sourceSide == "right" {
		return fileVersion(target), fileVersion(source)
	}
	return fileVersion(source), fileVersion(target)
}

// checkedPath 确认相对路径的父级仍是实际目录，并可按需创建缺失父级。
func checkedPath(tree Tree, name string, makeParents bool) (stamp, error) {
	parts := strings.Split(name, "/")
	for i := 1; i < len(parts); i++ {
		parent := strings.Join(parts[:i], "/")
		info, err := tree.Lstat(parent)
		if errors.Is(err, fs.ErrNotExist) {
			if !makeParents {
				return stamp{}, nil
			}
			createErr := tree.Mkdir(parent)
			info, err = tree.Lstat(parent)
			// 并行操作可能已创建这个父目录，部分 SFTP 服务端只返回通用错误。
			if createErr != nil && err != nil {
				return stamp{}, createErr
			}
		}
		if err != nil {
			return stamp{}, err
		}
		if !info.IsDir() {
			return stamp{}, fmt.Errorf("目录类型已变更: %s", parent)
		}
	}
	info, err := tree.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return stamp{}, nil
	}
	if err != nil {
		return stamp{}, err
	}
	return fingerprint(info), nil
}

// StagedTransfer 将单个文件写到目标侧的临时路径，可读取旧文件作为差量基准。
type StagedTransfer func(ctx context.Context, name, temporary string, exists bool) error

// BeforeOverwrite saves the existing target and identifies the staged version before replacement.
type BeforeOverwrite func(ctx context.Context, target Tree, name, staged string) error

// Apply 校验预览快照，先写临时文件，再将完整文件提交到目标路径。
func Apply(ctx context.Context, source, target Tree, change Change, onBytes func(int64), transfer ...StagedTransfer) error {
	return apply(ctx, source, target, change, onBytes, nil, transfer...)
}

func ApplyWithBackup(ctx context.Context, source, target Tree, change Change, onBytes func(int64), backup BeforeOverwrite, transfer ...StagedTransfer) error {
	return apply(ctx, source, target, change, onBytes, backup, transfer...)
}

func apply(ctx context.Context, source, target Tree, change Change, onBytes func(int64), backup BeforeOverwrite, transfer ...StagedTransfer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	destination := change.Path
	src, err := checkedPath(source, change.Path, false)
	if err != nil {
		return err
	}
	dst, err := checkedPath(target, destination, false)
	if err != nil {
		return err
	}
	changedSincePlan := "预览后文件已变更，请重新比较"
	changedDuringTransfer := "传输期间文件已变更，请重新比较"
	if change.upload {
		changedSincePlan = "扫描后本机文件已变更，请重试同步更新"
		changedDuringTransfer = "传输期间文件已变更，请重试同步更新"
	}
	if src != change.source || ((!change.upload || change.staged != "") && dst != change.target) {
		return errors.New(changedSincePlan)
	}
	if change.upload && dst.Exists {
		if change.Action == "mkdir" && dst.Mode.IsDir() {
			return nil
		}
		if change.Action == "mkdir" || !dst.Mode.IsRegular() {
			return errors.New("目标路径类型冲突")
		}
	}
	if change.sourceHash != "" || change.targetHash != "" {
		if err := verifyPair(ctx, source, target, change); err != nil {
			return err
		}
	}
	if change.Action == "delete" {
		return target.Remove(destination)
	}
	if current, err := checkedPath(target, destination, true); err != nil {
		return err
	} else if current != dst {
		if change.upload {
			return errors.New(changedDuringTransfer)
		}
		return errors.New("预览后目标文件已变更，请重新比较")
	}
	if change.Action == "mkdir" {
		children, err := source.ReadDir(change.Path)
		if err != nil {
			return err
		}
		if len(children) != 0 {
			if change.upload {
				return errors.New(changedSincePlan)
			}
			return errors.New("预览后源目录已变更，请重新比较")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return target.Mkdir(destination)
	}
	temporary := path.Join(path.Dir(destination), ".termferry-sync-"+uuid.NewString())
	temp := temporary
	network, _ := ctx.Value(networkKey{}).(*NetworkPlan)
	if change.staged != "" {
		temp = change.staged
	} else if len(transfer) != 0 {
		// 保留原文件名，让 rsync 能在 --copy-dest 中查找同名基准。
		if err := target.Mkdir(temporary); err != nil {
			return err
		}
		defer target.Remove(temporary)
		temp = path.Join(temporary, path.Base(change.Path))
		defer target.Remove(temp)
		if err := transfer[0](ctx, change.Path, temp, dst.Exists); err != nil {
			return err
		}
	} else if network != nil && src.Size >= 128<<10 {
		temp, err = network.stream(ctx, source, target, change.Path, temp, src, onBytes)
		if err != nil {
			return err
		}
		defer target.Remove(temp)
	} else {
		if err := streamFile(ctx, source, target, change.Path, temp, src, onBytes); err != nil {
			return err
		}
		defer target.Remove(temp)
	}
	if change.staged != "" || len(transfer) > 0 || network != nil && src.Size >= 128<<10 {
		info, err := checkedPath(target, temp, false)
		if err != nil {
			return err
		}
		if !info.Exists || !info.Mode.IsRegular() || info.Size != src.Size {
			return errors.New("传输后的文件类型或大小与预览不一致")
		}
	}
	if change.sourceHash != "" {
		digest, err := digestFile(ctx, target, temp, src.Size)
		if err != nil {
			return err
		}
		if digest != change.sourceHash {
			return errors.New("传输后的文件内容与预览不一致")
		}
		if err := verifyPair(ctx, source, target, change); err != nil {
			return err
		}
	}
	if change.verifyPaste {
		expected, err := checkedDigest(ctx, source, change.Path, src)
		if err != nil {
			return err
		}
		got, err := digestFile(ctx, target, temp, src.Size)
		if err != nil {
			return err
		}
		if expected != got {
			return errors.New("复制校验失败，已保留原文件")
		}
	}
	if err := target.SetTime(temp, src.Time); err != nil {
		return err
	}
	if backup != nil && dst.Exists {
		if err := backup(ctx, target, destination, temp); err != nil {
			return fmt.Errorf("保存覆盖前备份: %w", err)
		}
	}
	stillSrc, err := checkedPath(source, change.Path, false)
	if err != nil {
		return err
	}
	stillDst, err := checkedPath(target, destination, false)
	if err != nil {
		return err
	}
	if stillSrc != src || stillDst != dst {
		return errors.New(changedDuringTransfer)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := target.Replace(temp, destination, dst.Exists); err != nil {
		return err
	}
	if len(transfer) != 0 || change.staged != "" {
		onBytes(src.Size - change.credited)
	}
	return nil
}

// streamFile 保留下载的并发读路径，并向远程临时文件流水写入数据。
func streamFile(ctx context.Context, source, target Tree, name, temp string, src stamp, report func(int64)) (err error) {
	input, err := source.Open(name)
	if err != nil {
		return err
	}
	defer input.Close()
	if plan, ok := ctx.Value(localPlanKey{}).(localCopyPlan); ok {
		in, localInput := input.(*os.File)
		out, localTarget := target.(*LocalTree)
		if localInput && localTarget {
			return streamLocal(ctx, in, out, temp, src, report, plan)
		}
	}
	output, err := target.Create(temp, src.Mode.Perm())
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = target.Remove(temp)
		}
	}()

	var written int64
	if remote, ok := output.(*sftp.File); ok && src.Size >= 128*1024 {
		reader, writer := io.Pipe()
		copyResult := make(chan error, 1)
		go func() {
			_, copyErr := io.Copy(progressWriter{ctx, writer, func(int64) {}}, input)
			_ = writer.CloseWithError(copyErr)
			copyResult <- copyErr
		}()
		written, err = remote.ReadFromWithConcurrency(reader, 16)
		_ = reader.CloseWithError(err)
		err = errors.Join(err, <-copyResult)
		report(written)
	} else {
		written, err = io.CopyBuffer(progressWriter{ctx, output, report}, input, make([]byte, 128*1024))
	}
	if err := errors.Join(err, output.Close()); err != nil {
		return err
	}
	if written != src.Size {
		return errors.New("传输字节数与预览不一致")
	}
	return nil
}

type progressWriter struct {
	ctx    context.Context
	writer io.Writer
	report func(int64)
}

func (w progressWriter) Write(data []byte) (int, error) {
	if err := Checkpoint(w.ctx); err != nil {
		return 0, err
	}
	n, err := w.writer.Write(data)
	w.report(int64(n))
	return n, err
}

// OpenLocal 打开受根目录约束的本地文件树。
func OpenLocal(dir string) (*LocalTree, string, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, "", err
	}
	return &LocalTree{root}, real, nil
}

type LocalTree struct{ root *os.Root }

func (t *LocalTree) Close() error                        { return t.root.Close() }
func (t *LocalTree) Lstat(p string) (fs.FileInfo, error) { return t.root.Lstat(filepath.FromSlash(p)) }
func (t *LocalTree) ReadDir(p string) ([]fs.FileInfo, error) {
	entries, err := fs.ReadDir(t.root.FS(), p)
	if err != nil {
		return nil, err
	}
	result := make([]fs.FileInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	return result, nil
}
func (t *LocalTree) Open(p string) (io.ReadCloser, error) { return t.root.Open(filepath.FromSlash(p)) }
func (t *LocalTree) Create(p string, mode fs.FileMode) (io.WriteCloser, error) {
	return t.root.OpenFile(filepath.FromSlash(p), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
}
func (t *LocalTree) Mkdir(p string) error { return t.root.Mkdir(filepath.FromSlash(p), 0755) }
func (t *LocalTree) Replace(old, new string, _ bool) error {
	return t.root.Rename(filepath.FromSlash(old), filepath.FromSlash(new))
}
func (t *LocalTree) Remove(p string) error { return t.root.Remove(filepath.FromSlash(p)) }
func (t *LocalTree) SetTime(p string, m time.Time) error {
	return t.root.Chtimes(filepath.FromSlash(p), m, m)
}
