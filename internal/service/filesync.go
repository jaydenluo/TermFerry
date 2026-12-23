package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"termferry/internal/filesync"
	"termferry/internal/sshx"
)

const syncTasksKey = "file_sync_tasks"
const syncComparisonPrefix = "file_sync_comparison:"
const syncBaselinePrefix = syncComparisonPrefix + "baseline:"

type syncBaseline struct {
	Roots            [4]string
	Left, Right      filesync.Endpoint
	Include, Exclude string
	Files            map[string]string
}

type syncPreview struct {
	filesync.Preview
	task        filesync.Task
	expires     time.Time
	roots       [4]string
	snapshot    filesync.DirectorySnapshot
	invalidated bool
	baseline    *syncBaseline
}

type fileSyncState struct {
	mu         sync.Mutex
	preview    *syncPreview
	progress   filesync.Progress
	cancel     context.CancelFunc
	comparison *filesync.Operation
	transfer   *filesync.Operation
	retry      *syncRetry
}

type syncRetry struct {
	task      filesync.Task
	directory string
	paths     []string
	remaining map[string]string
}

type syncTree struct {
	filesync.Tree
	root     string
	host     string
	close    func()
	endpoint filesync.RsyncEndpoint
}

// ListFileSyncTasks 读取已保存的同步任务。
func (s *Service) ListFileSyncTasks() ([]filesync.Task, error) {
	tasks := []filesync.Task{}
	err := json.Unmarshal([]byte(s.settings.Get(syncTasksKey, "[]")), &tasks)
	return tasks, err
}

func (s *Service) writeFileSyncTasks(tasks []filesync.Task) error {
	data, err := json.Marshal(tasks)
	if err != nil {
		return err
	}
	return s.settings.Set(syncTasksKey, string(data))
}

// SaveFileSyncTask 新建或更新同步任务。
func (s *Service) SaveFileSyncTask(task filesync.Task) (filesync.Task, error) {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	return s.saveFileSyncTask(task, false)
}

// defaultFileSyncName 按实际传输方向生成可在任务列表中辨认的名称。
func (s *Service) defaultFileSyncName(task filesync.Task) string {
	label := func(endpoint filesync.Endpoint) string {
		if endpoint.ServerID == "" {
			folder := filepath.Base(endpoint.Path)
			if filepath.Dir(endpoint.Path) == filepath.Clean(endpoint.Path) {
				folder = filepath.Clean(endpoint.Path)
			}
			return "本机 · " + folder
		}
		host := "主机已移除"
		if server, err := s.servers.Get(endpoint.ServerID); err == nil {
			host = server.Alias
			if strings.TrimSpace(host) == "" {
				host = server.Host
			}
		}
		return host + " · " + path.Base(endpoint.Path)
	}
	if task.Policy == "two-way" {
		return label(task.Left) + " ↔ " + label(task.Right)
	}
	source, target := task.Left, task.Right
	if task.Direction == "left" {
		source, target = target, source
	}
	return label(source) + " → " + label(target)
}

func (s *Service) saveFileSyncTask(task filesync.Task, resultOnly bool) (filesync.Task, error) {
	task.Name = strings.TrimSpace(task.Name)
	if err := filesync.Validate(task); err != nil {
		return task, err
	}
	if task.Name == "" && !resultOnly {
		task.Name = s.defaultFileSyncName(task)
	}
	tasks, err := s.ListFileSyncTasks()
	if err != nil {
		return task, err
	}
	index := slices.IndexFunc(tasks, func(t filesync.Task) bool { return t.ID == task.ID })
	if task.ID == "" {
		task.ID = uuid.NewString()
		task.LastRun, task.LastResult = "", ""
		tasks = append(tasks, task)
	} else if index < 0 {
		return task, errors.New("同步任务已删除")
	} else if resultOnly {
		tasks[index].LastRun, tasks[index].LastResult = task.LastRun, task.LastResult
		task = tasks[index]
	} else {
		task.LastRun, task.LastResult = tasks[index].LastRun, tasks[index].LastResult
		if state := &s.fileSync; state.cancel != nil && state.progress.TaskID == task.ID {
			return task, errors.New("请等待文件同步结束")
		}
		old := tasks[index]
		if old.Policy != task.Policy {
			if err := s.settings.Delete(syncBaselinePrefix + task.ID); err != nil {
				return task, err
			}
		}
		if !sameSyncConfig(old, task) {
			if plan := s.fileSync.preview; plan != nil && plan.task.ID == task.ID {
				if sameSyncScan(plan.task, task) {
					retained := *plan
					retained.invalidated = true
					s.fileSync.preview = &retained
				} else {
					s.fileSync.preview = nil
				}
			}
		}
		tasks[index] = task
	}
	return task, s.writeFileSyncTasks(tasks)
}

// DeleteFileSyncTask 删除同步配置。
func (s *Service) DeleteFileSyncTask(id string) error {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	tasks, err := s.ListFileSyncTasks()
	if err != nil {
		return err
	}
	tasks = slices.DeleteFunc(tasks, func(task filesync.Task) bool { return task.ID == id })
	if state.cancel != nil && state.progress.TaskID == id {
		return errors.New("请等待文件同步结束")
	}
	if err := s.settings.Delete(syncBaselinePrefix + id); err != nil {
		return err
	}
	if err := s.settings.Delete(syncComparisonPrefix + id); err != nil {
		return err
	}
	if err := s.writeFileSyncTasks(tasks); err != nil {
		return err
	}
	if state.preview != nil && state.preview.task.ID == id {
		state.preview = nil
	}
	return nil
}

// LastFileSyncComparison 返回保存的比较清单，供重新打开任务时查看。
func (s *Service) LastFileSyncComparison(id string) (filesync.Comparison, error) {
	var comparison filesync.Comparison
	value := s.settings.Get(syncComparisonPrefix+id, "")
	if value == "" {
		return comparison, nil
	}
	err := json.Unmarshal([]byte(value), &comparison)
	return comparison, err
}

// OpenFileSyncBrowser uses the same saved server account as the sync task.
func (s *Service) OpenFileSyncBrowser(serverID string, prompt AuthPrompt) (*WorkspaceInfo, error) {
	server, err := s.servers.Get(serverID)
	if err != nil {
		return nil, err
	}
	return s.openWorkspaceConnection("workspace-"+uuid.NewString(), server, "", prompt)
}

func (s *Service) openSyncTree(ctx context.Context, endpoint filesync.Endpoint, prompt AuthPrompt) (*syncTree, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if endpoint.ServerID == "" {
		tree, root, err := filesync.OpenLocal(endpoint.Path)
		if err != nil {
			return nil, syncDirectoryError(endpoint.Path, err)
		}
		return &syncTree{Tree: tree, root: root, close: func() { _ = tree.Close() }, endpoint: filesync.RsyncEndpoint{Root: root}}, nil
	}
	server, err := s.servers.Get(endpoint.ServerID)
	if err != nil {
		return nil, err
	}
	var publicKey ssh.PublicKey
	conn, _, fingerprint, err := s.dialWorkspaceContext(ctx, server, "", prompt, sshx.Options{ObserveHostKey: func(key ssh.PublicKey) { publicKey = key }})
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	closeTree := func() { stop(); _ = conn.Close() }
	client, err := sftp.NewClient(conn)
	if err != nil {
		closeTree()
		return nil, err
	}
	root, err := client.RealPath(path.Clean(endpoint.Path))
	if err != nil {
		closeTree()
		return nil, syncDirectoryError(endpoint.Path, err)
	}
	info, err := client.Stat(root)
	if err != nil || !info.IsDir() {
		closeTree()
		if err != nil {
			return nil, syncDirectoryError(endpoint.Path, err)
		}
		return nil, errors.New("路径不是目录")
	}
	// 主机密钥用于识别同一主机的不同已保存连接。
	return &syncTree{
		Tree: filesync.RemoteTree{Client: client, Root: root},
		root: root, host: fingerprint, close: closeTree,
		endpoint: filesync.RsyncEndpoint{Root: root, Host: server.Host, User: server.User, Port: server.Port, PublicKey: publicKey, Conn: conn},
	}, nil
}

// syncDirectoryError 只将目录检查中的不存在错误转换为中文提示。
func syncDirectoryError(directory string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("目录「%s」不存在", directory)
	}
	return err
}

func (s *Service) withSyncTrees(ctx context.Context, task filesync.Task, prompt AuthPrompt, run func(left, right *syncTree) error) error {
	left, err := s.openSyncTree(ctx, task.Left, prompt)
	if err != nil {
		return fmt.Errorf("打开左侧目录失败，%w", err)
	}
	defer left.close()
	right, err := s.openSyncTree(ctx, task.Right, prompt)
	if err != nil {
		return fmt.Errorf("打开右侧目录失败，%w", err)
	}
	defer right.close()
	if left.host == right.host {
		l, r := left.root, right.root
		if left.host == "" {
			leftInfo, leftErr := left.Lstat(".")
			rightInfo, rightErr := right.Lstat(".")
			if leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo) {
				return errors.New("同步目录指向同一位置")
			}
			l, r = filepath.ToSlash(l), filepath.ToSlash(r)
		}
		l, r = strings.ToLower(l), strings.ToLower(r)
		if l == r || strings.HasPrefix(l, strings.TrimRight(r, "/")+"/") || strings.HasPrefix(r, strings.TrimRight(l, "/")+"/") {
			return errors.New("同步目录不能相同或互相包含")
		}
	}
	return run(left, right)
}

// PreviewFileSync 扫描两侧目录并生成需要确认的文件变更。
func (s *Service) PreviewFileSync(task filesync.Task, prompt AuthPrompt, updates ...func(filesync.ScanProgress)) (filesync.Preview, error) {
	return s.previewFileSync(task, "", prompt, updates...)
}

// ReplanFileSync builds a new plan from the specified preview's directory listing.
func (s *Service) ReplanFileSync(task filesync.Task, previewID string, prompt AuthPrompt) (filesync.Preview, error) {
	if previewID == "" {
		return filesync.Preview{}, errors.New("同步预览已失效，请重新比较")
	}
	return s.previewFileSync(task, previewID, prompt)
}

func (s *Service) previewFileSync(task filesync.Task, previewID string, prompt AuthPrompt, updates ...func(filesync.ScanProgress)) (filesync.Preview, error) {
	if err := filesync.Validate(task); err != nil {
		return filesync.Preview{}, err
	}
	plan := syncPreview{task: task}
	state := &s.fileSync
	state.mu.Lock()
	if state.cancel != nil {
		state.mu.Unlock()
		return filesync.Preview{}, errors.New("已有文件同步正在运行")
	}
	var cached *syncPreview
	if previewID != "" {
		cached = state.preview
		if cached == nil || cached.ID != previewID || time.Now().After(cached.expires) ||
			cached.task.ID != task.ID || !sameSyncScan(cached.task, task) {
			state.mu.Unlock()
			return filesync.Preview{}, errors.New("同步预览已失效，请重新比较")
		}
		plan.LeftRoot, plan.RightRoot = cached.LeftRoot, cached.RightRoot
		plan.roots, plan.snapshot, plan.expires = cached.roots, cached.snapshot, cached.expires
	}
	rawBaseline := ""
	if task.Policy == "two-way" && task.ID != "" {
		rawBaseline = s.settings.Get(syncBaselinePrefix+task.ID, "")
	}
	if state.comparison != nil {
		state.mu.Unlock()
		return filesync.Preview{}, errors.New("已有目录比较正在运行")
	}
	ctx, operation := filesync.NewOperation(5 * time.Minute)
	state.comparison = operation
	defer func() {
		operation.Stop()
		state.mu.Lock()
		state.comparison = nil
		state.mu.Unlock()
	}()
	state.mu.Unlock()
	compare := func(left, right filesync.Tree) error {
		var err error
		if task.Policy != "two-way" {
			plan.Changes, plan.Directories, err = plan.snapshot.CompareOneWay(ctx, task)
			return err
		}

		baseline := syncBaseline{Roots: plan.roots, Left: task.Left, Right: task.Right, Include: task.Include, Exclude: task.Exclude}
		var saved syncBaseline
		if rawBaseline != "" {
			if err := json.Unmarshal([]byte(rawBaseline), &saved); err != nil {
				return err
			}
		}
		previous := saved.Files
		if saved.Roots != baseline.Roots || saved.Left != baseline.Left || saved.Right != baseline.Right ||
			saved.Include != baseline.Include || saved.Exclude != baseline.Exclude {
			previous = nil
		}
		plan.Changes, baseline.Files, plan.Directories, plan.snapshot, err = plan.snapshot.CompareTwoWay(ctx, left, right, previous)
		plan.baseline = &baseline
		return err
	}

	var err error
	if cached != nil && (task.Policy != "two-way" || plan.snapshot.HasDigests()) {
		err = compare(nil, nil)
	} else {
		err = s.withSyncTrees(ctx, task, prompt, func(left, right *syncTree) error {
			roots := syncTreeRoots(left, right)
			if cached != nil {
				if roots != plan.roots {
					return errors.New("连接或目录已变更，请重新比较")
				}
			} else {
				plan.LeftRoot, plan.RightRoot, plan.roots = left.root, right.root, roots
				var scanErr error
				plan.snapshot, scanErr = filesync.ScanForPreview(ctx, task, left.Tree, right.Tree, updates...)
				if scanErr != nil {
					return scanErr
				}
			}
			return compare(left.Tree, right.Tree)
		})
	}
	if cause := context.Cause(ctx); cause != nil {
		return filesync.Preview{}, cause
	}
	if err != nil {
		return filesync.Preview{}, err
	}
	if err := filesync.Checkpoint(ctx); err != nil {
		return filesync.Preview{}, context.Cause(ctx)
	}
	now := time.Now()
	plan.ID = uuid.NewString()
	if cached == nil {
		plan.expires = now.Add(15 * time.Minute)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := context.Cause(ctx); err != nil {
		return filesync.Preview{}, err
	}
	if state.cancel != nil {
		return filesync.Preview{}, errors.New("已有文件同步正在运行")
	}
	if cached != nil && (state.preview != cached || time.Now().After(cached.expires)) {
		return filesync.Preview{}, errors.New("同步预览已失效，请重新比较")
	}
	if task.ID != "" {
		tasks, err := s.ListFileSyncTasks()
		if err != nil {
			return filesync.Preview{}, err
		}
		if !slices.ContainsFunc(tasks, func(item filesync.Task) bool { return item.ID == task.ID && sameSyncConfig(item, task) }) {
			return filesync.Preview{}, errors.New("同步任务已修改或删除，请重新比较")
		}
		if plan.baseline != nil {
			if s.settings.Get(syncBaselinePrefix+task.ID, "") != rawBaseline {
				return filesync.Preview{}, errors.New("同步状态已变更，请重新比较")
			}
			if err := s.saveSyncBaseline(task.ID, plan.baseline); err != nil {
				return filesync.Preview{}, err
			}
		}
		direction := task.Direction
		if task.Policy == "two-way" {
			direction = task.Policy
		}
		data, err := json.Marshal(filesync.Comparison{
			ComparedAt:  now.Format(time.RFC3339),
			Direction:   direction,
			Changes:     plan.Changes,
			Directories: plan.Directories,
			LeftRoot:    plan.LeftRoot,
			RightRoot:   plan.RightRoot,
		})
		if err != nil {
			return filesync.Preview{}, err
		}
		if err := s.settings.Set(syncComparisonPrefix+task.ID, string(data)); err != nil {
			return filesync.Preview{}, fmt.Errorf("保存比较结果: %w", err)
		}
	}
	state.preview = &plan
	return plan.Preview, nil
}

func syncHostIdentity(tree *syncTree) string {
	return fmt.Sprintf("%s|%s|%d|%s", tree.host, tree.endpoint.Host, tree.endpoint.Port, tree.endpoint.User)
}

func syncTreeRoots(left, right *syncTree) [4]string {
	return [4]string{left.root, right.root, syncHostIdentity(left), syncHostIdentity(right)}
}

func sameSyncScan(a, b filesync.Task) bool {
	return a.Left == b.Left && a.Right == b.Right && a.Include == b.Include && a.Exclude == b.Exclude &&
		a.SyncEmptyDirectories == b.SyncEmptyDirectories
}

func sameSyncConfig(a, b filesync.Task) bool {
	return sameSyncScan(a, b) && a.Direction == b.Direction && a.Policy == b.Policy && a.Transport == b.Transport &&
		a.BackupBeforeOverwrite == b.BackupBeforeOverwrite
}

func (s *Service) saveSyncBaseline(id string, baseline *syncBaseline) error {
	data, err := json.Marshal(baseline)
	if err != nil {
		return err
	}
	return s.settings.Set(syncBaselinePrefix+id, string(data))
}

// StartFileSync 执行预览中明确选中的文件变更。
func (s *Service) StartFileSync(id string, selected []string, prompt AuthPrompt, decisions ...map[string]string) (filesync.Progress, error) {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel != nil {
		return filesync.Progress{}, errors.New("已有文件同步正在运行")
	}
	if state.comparison != nil {
		return filesync.Progress{}, errors.New("已有目录比较正在运行")
	}
	plan := state.preview
	if plan == nil || plan.invalidated || plan.ID != id || time.Now().After(plan.expires) {
		return filesync.Progress{}, errors.New("同步预览已失效，请重新比较")
	}
	chosen := make(map[string]bool, len(selected))
	for _, name := range selected {
		chosen[name] = true
	}
	changes := []filesync.Change{}
	progress := filesync.Progress{ID: id, TaskID: plan.task.ID, State: "running", Errors: []string{}}
	for _, change := range plan.Changes {
		if !chosen[change.Path] {
			continue
		}
		choice := ""
		if len(decisions) > 0 {
			choice = decisions[0][change.Path]
		}
		resolved, err := change.Resolve(choice)
		if err != nil {
			return filesync.Progress{}, fmt.Errorf("%s: %w", change.Path, err)
		}
		changes = append(changes, resolved)
		progress.TotalBytes += resolved.Bytes
	}
	if len(changes) == 0 || len(changes) != len(chosen) {
		return filesync.Progress{}, errors.New("请选择预览中的文件变更")
	}
	// Run transfers before deletions, including deletes chosen during conflict resolution.
	slices.SortStableFunc(changes, func(a, b filesync.Change) int {
		if (a.Action == "delete") == (b.Action == "delete") {
			return 0
		}
		if a.Action == "delete" {
			return 1
		}
		return -1
	})
	retry := &syncRetry{task: plan.task, remaining: map[string]string{}}
	for _, change := range changes {
		retry.remaining[change.Path] = change.Action
	}
	progress.Total = len(changes)
	s.startFileSyncRun(plan, changes, prompt, retry, progress)
	return progress, nil
}

// startFileSyncRun is called with the file sync state locked.
func (s *Service) startFileSyncRun(plan *syncPreview, changes []filesync.Change, prompt AuthPrompt, retry *syncRetry, progress filesync.Progress) {
	state := &s.fileSync
	ctx, operation := filesync.NewOperation(0)
	state.cancel = operation.Stop
	state.transfer = operation
	state.retry = retry
	state.preview = nil
	state.progress = progress
	go s.runFileSync(ctx, operation.Stop, plan, changes, prompt)
}

func (s *Service) runFileSync(ctx context.Context, cancel context.CancelFunc, plan *syncPreview, changes []filesync.Change, prompt AuthPrompt) {
	defer cancel()
	state := &s.fileSync
	state.mu.Lock()
	retry := state.retry
	state.mu.Unlock()
	err := s.withSyncTrees(ctx, plan.task, prompt, func(left, right *syncTree) error {
		if retry.isUpload() {
			source := left
			if plan.task.Direction == "left" {
				source = right
			}
			var err error
			changes, err = retry.planUpload(ctx, source.Tree)
			if err != nil {
				return err
			}
			state.mu.Lock()
			state.progress.Total = len(changes)
			retry.remaining = make(map[string]string, len(changes))
			for _, change := range changes {
				state.progress.TotalBytes += change.Bytes
				retry.remaining[change.Path] = change.Action
			}
			state.mu.Unlock()
		} else if syncTreeRoots(left, right) != plan.roots {
			return errors.New("连接或目录已变更，请重新比较")
		}
		if plan.baseline != nil && (syncHostIdentity(left) != plan.baseline.Roots[2] || syncHostIdentity(right) != plan.baseline.Roots[3]) {
			return errors.New("连接或目录已变更，请重新比较")
		}
		directions := map[string][2]*syncTree{"left": {left, right}, "right": {right, left}}
		sideFor := func(change filesync.Change) string {
			if change.Direction != "" {
				return change.Direction
			}
			if plan.task.Direction == "left" {
				return "right"
			}
			return "left"
		}
		transfers := map[string][]filesync.StagedTransfer{}
		var backup filesync.BeforeOverwrite
		if syncBackupEnabled(plan.task) {
			destination := directions[sideFor(filesync.Change{})][1]
			backup = s.saveFileSyncBackup(plan.task, state.progress.ID, destination)
		}
		workers := 4
		transferCtx := filesync.WithoutPause(ctx)
		if plan.task.Left.ServerID == "" && plan.task.Right.ServerID == "" {
			transferCtx, workers = filesync.WithLocalCopy(ctx, left.root, right.root, changes)
		} else if plan.task.Transport == "rsync" || plan.task.Transport == "direct" {
			workers = 2
			for _, change := range changes {
				side := sideFor(change)
				if len(transfers[side]) != 0 || change.Action != "copy" && change.Action != "replace" {
					continue
				}
				pair := directions[side]
				copyFile, cleanup, err := filesync.NewRsyncTransfer(ctx, pair[0].endpoint, pair[1].endpoint, plan.task.Transport == "direct")
				if err != nil {
					return err
				}
				defer cleanup()
				transfers[side] = []filesync.StagedTransfer{copyFile}
			}
		} else if plan.task.Workers > 0 {
			workers = min(16, plan.task.Workers)
		}

		apply := func(change filesync.Change) {
			if err := filesync.Checkpoint(ctx); err != nil {
				return
			}
			state.mu.Lock()
			state.progress.Current = change.Path
			state.mu.Unlock()
			side := sideFor(change)
			pair := directions[side]
			onBytes := func(n int64) {
				state.mu.Lock()
				state.progress.Bytes += n
				state.mu.Unlock()
			}
			var synced map[string]string
			var err error
			if backup != nil && pair[1].endpoint.Conn != nil {
				err = filesync.ApplyWithBackup(transferCtx, pair[0].Tree, pair[1].Tree, change, onBytes, backup, transfers[side]...)
			} else {
				synced, err = filesync.ApplyResolved(transferCtx, pair[0].Tree, pair[1].Tree, change, onBytes, transfers[side]...)
			}
			state.mu.Lock()
			defer state.mu.Unlock()
			if plan.baseline != nil {
				for name, digest := range synced {
					if digest == "" {
						delete(plan.baseline.Files, name)
					} else {
						plan.baseline.Files[name] = digest
					}
				}
			}
			if err == nil {
				state.progress.Completed++
				delete(retry.remaining, change.Path)
			} else if ctx.Err() == nil {
				state.progress.Errors = append(state.progress.Errors, fmt.Sprintf("%s: %v", change.Path, err))
			}
		}

		deleteFrom := slices.IndexFunc(changes, func(change filesync.Change) bool { return change.Action == "delete" })
		if deleteFrom < 0 {
			deleteFrom = len(changes)
		}
		var pool sync.WaitGroup
		jobs := make(chan filesync.Change)
		pool.Go(func() {
			defer close(jobs)
			for _, change := range changes[:deleteFrom] {
				select {
				case jobs <- change:
				case <-ctx.Done():
					return
				}
			}
		})
		for range min(workers, deleteFrom) {
			pool.Go(func() {
				for change := range jobs {
					apply(change)
				}
			})
		}
		pool.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		if deleteFrom < len(changes) && len(s.FileSyncProgress().Errors) > 0 {
			return errors.New("有文件传输失败，已跳过后续删除")
		}
		for _, change := range changes[deleteFrom:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			apply(change)
		}
		return nil
	})
	state.mu.Lock()
	defer state.mu.Unlock()
	if err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		state.progress.Errors = append(state.progress.Errors, err.Error())
	}
	if errors.Is(err, io.EOF) && ctx.Err() == nil {
		state.progress.Errors = append(state.progress.Errors, "SFTP 连接已断开")
	}
	if plan.baseline != nil && plan.task.ID != "" {
		if err := s.saveSyncBaseline(plan.task.ID, plan.baseline); err != nil {
			state.progress.Errors = append(state.progress.Errors, "保存双向同步状态: "+err.Error())
		}
	}
	state.progress.State = "success"
	if ctx.Err() != nil {
		state.progress.State = "cancelled"
	} else if len(state.progress.Errors) > 0 {
		state.progress.State = "failed"
	}
	state.progress.Current = ""
	state.progress.Retryable = plan.baseline == nil && state.progress.State != "success" &&
		(len(retry.remaining) > 0 || (retry.isUpload() && retry.remaining == nil))
	if !state.progress.Retryable {
		state.retry = nil
	}
	if plan.task.ID != "" {
		task := plan.task
		task.LastRun = time.Now().Format(time.RFC3339)
		task.LastResult = state.progress.State
		if _, err := s.saveFileSyncTask(task, true); err != nil {
			state.progress.Errors = append(state.progress.Errors, "保存执行结果: "+err.Error())
		}
	}
	state.cancel = nil
	state.transfer = nil
	state.progress.Paused = false
}

// FileSyncProgress 返回当前或最近一次同步的进度。
func (s *Service) FileSyncProgress() filesync.Progress {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	snapshot := state.progress
	snapshot.Errors = slices.Clone(snapshot.Errors)
	return snapshot
}

// CancelFileSync 请求停止正在执行的同步。
func (s *Service) CancelFileSync() {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel != nil {
		state.cancel()
	}
}

// SetFileSyncPaused pauses or resumes an active file sync operation.
func (s *Service) SetFileSyncPaused(comparison, paused bool) bool {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if comparison {
		return state.comparison != nil && state.comparison.SetPaused(paused)
	}
	if state.transfer == nil || !state.transfer.SetPaused(paused) {
		return false
	}
	state.progress.Paused = paused
	return true
}

// StopFileSyncComparison cancels an in-flight comparison, including a paused one.
func (s *Service) StopFileSyncComparison() bool {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.comparison == nil {
		return false
	}
	state.comparison.Stop()
	return true
}

// RetryFileSync rebuilds a fresh comparison and retries only unfinished selected paths.
func (s *Service) RetryFileSync(id string, prompt AuthPrompt, scan func(filesync.ScanProgress)) (filesync.Progress, error) {
	state := &s.fileSync
	state.mu.Lock()
	if state.cancel != nil || state.progress.ID != id || !state.progress.Retryable || state.retry == nil {
		state.mu.Unlock()
		return filesync.Progress{}, errors.New("没有可重试的同步任务")
	}
	task := state.retry.task
	if state.retry.isUpload() {
		defer state.mu.Unlock()
		if state.comparison != nil {
			return filesync.Progress{}, errors.New("已有目录比较正在运行")
		}
		if err := s.validateSavedUploadTask(task); err != nil {
			return filesync.Progress{}, err
		}
		retry := *state.retry
		return s.startUploadRun(&retry, prompt), nil
	}
	remaining := make(map[string]string, len(state.retry.remaining))
	for name, action := range state.retry.remaining {
		remaining[name] = action
	}
	state.mu.Unlock()
	if task.ID != "" {
		tasks, err := s.ListFileSyncTasks()
		if err != nil {
			return filesync.Progress{}, err
		}
		index := slices.IndexFunc(tasks, func(saved filesync.Task) bool { return saved.ID == task.ID })
		if index < 0 {
			return filesync.Progress{}, errors.New("同步任务已删除")
		}
		saved := tasks[index]
		if !sameSyncConfig(saved, task) {
			return filesync.Progress{}, errors.New("同步任务已修改，请重新比较目录")
		}
	}
	plan, err := s.PreviewFileSync(task, prompt, scan)
	if err != nil {
		return filesync.Progress{}, err
	}
	paths := []string{}
	for _, change := range plan.Changes {
		original, selected := remaining[change.Path]
		if !selected {
			continue
		}
		if change.Review {
			// A fresh preview cannot reuse an earlier overwrite approval.
			return filesync.Progress{}, errors.New("请重新比较并确认要覆盖的文件")
		}
		if change.Action == original || ((original == "copy" || original == "replace") && (change.Action == "copy" || change.Action == "replace")) {
			paths = append(paths, change.Path)
		}
	}
	if len(paths) > 0 {
		return s.StartFileSync(plan.ID, paths, prompt)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel != nil {
		return filesync.Progress{}, errors.New("已有文件同步正在运行")
	}
	if state.preview == nil || state.preview.ID != plan.ID {
		return filesync.Progress{}, errors.New("同步预览已失效，请重新比较")
	}
	state.progress = filesync.Progress{ID: plan.ID, TaskID: task.ID, State: "success", Errors: []string{}}
	state.retry = nil
	state.preview = nil
	if task.ID != "" {
		task.LastRun = time.Now().Format(time.RFC3339)
		task.LastResult = "success"
		if _, err := s.saveFileSyncTask(task, true); err != nil {
			return filesync.Progress{}, err
		}
	}
	return state.progress, nil
}
