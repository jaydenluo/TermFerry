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
)

const syncTasksKey = "file_sync_tasks"
const syncComparisonPrefix = "file_sync_comparison:"

type syncPreview struct {
	filesync.Preview
	task      filesync.Task
	expires   time.Time
	leftHost  string
	rightHost string
}

type fileSyncState struct {
	mu       sync.Mutex
	preview  *syncPreview
	progress filesync.Progress
	cancel   context.CancelFunc
	retry    *syncRetry
}

type syncRetry struct {
	task      filesync.Task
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
	if err := s.settings.Delete(syncComparisonPrefix + id); err != nil {
		return err
	}
	return s.writeFileSyncTasks(tasks)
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
	conn, _, fingerprint, err := s.dialWorkspace(server, "", prompt, func(key ssh.PublicKey) { publicKey = key })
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

func syncDirection(task filesync.Task, left, right *syncTree) (*syncTree, *syncTree) {
	if task.Direction == "left" {
		return right, left
	}
	return left, right
}

// PreviewFileSync 扫描两侧目录并生成需要确认的文件变更。
func (s *Service) PreviewFileSync(task filesync.Task, prompt AuthPrompt, updates ...func(filesync.ScanProgress)) (filesync.Preview, error) {
	if err := filesync.Validate(task); err != nil {
		return filesync.Preview{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	plan := syncPreview{task: task}
	err := s.withSyncTrees(ctx, task, prompt, func(left, right *syncTree) error {
		plan.LeftRoot, plan.RightRoot = left.root, right.root
		plan.leftHost, plan.rightHost = left.host, right.host
		source, target := syncDirection(task, left, right)
		var err error
		plan.Changes, err = filesync.Compare(ctx, task, source.Tree, target.Tree, updates...)
		return err
	})
	if err != nil {
		return filesync.Preview{}, err
	}
	now := time.Now()
	plan.ID = uuid.NewString()
	plan.expires = now.Add(15 * time.Minute)
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if task.ID != "" {
		tasks, err := s.ListFileSyncTasks()
		if err != nil {
			return filesync.Preview{}, err
		}
		if !slices.ContainsFunc(tasks, func(item filesync.Task) bool { return item.ID == task.ID }) {
			return filesync.Preview{}, errors.New("同步任务已删除")
		}
		data, err := json.Marshal(filesync.Comparison{
			ComparedAt: now.Format(time.RFC3339),
			Direction:  task.Direction,
			Changes:    plan.Changes,
			LeftRoot:   plan.LeftRoot,
			RightRoot:  plan.RightRoot,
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

// StartFileSync 执行预览中明确选中的文件变更。
func (s *Service) StartFileSync(id string, selected []string, prompt AuthPrompt) (filesync.Progress, error) {
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel != nil {
		return filesync.Progress{}, errors.New("已有文件同步正在运行")
	}
	plan := state.preview
	if plan == nil || plan.ID != id || time.Now().After(plan.expires) {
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
		changes = append(changes, change)
		progress.TotalBytes += change.Bytes
	}
	if len(changes) == 0 || len(changes) != len(chosen) {
		return filesync.Progress{}, errors.New("请选择预览中的文件变更")
	}
	ctx, cancel := context.WithCancel(context.Background())
	state.cancel = cancel
	state.retry = &syncRetry{task: plan.task, remaining: map[string]string{}}
	for _, change := range changes {
		state.retry.remaining[change.Path] = change.Action
	}
	state.preview = nil
	progress.Total = len(changes)
	state.progress = progress
	go s.runFileSync(ctx, cancel, plan, changes, prompt)
	return progress, nil
}

func (s *Service) runFileSync(ctx context.Context, cancel context.CancelFunc, plan *syncPreview, changes []filesync.Change, prompt AuthPrompt) {
	defer cancel()
	state := &s.fileSync
	err := s.withSyncTrees(ctx, plan.task, prompt, func(left, right *syncTree) error {
		if left.root != plan.LeftRoot || right.root != plan.RightRoot || left.host != plan.leftHost || right.host != plan.rightHost {
			return errors.New("连接或目录已变更，请重新比较")
		}
		source, target := syncDirection(plan.task, left, right)
		var transfer []filesync.StagedTransfer
		workers := 4
		switch plan.task.Transport {
		case "rsync", "direct":
			if !slices.ContainsFunc(changes, func(change filesync.Change) bool {
				return change.Action == "copy" || change.Action == "replace"
			}) {
				break
			}
			copyFile, cleanup, err := filesync.NewRsyncTransfer(ctx, source.endpoint, target.endpoint, plan.task.Transport == "direct")
			if err != nil {
				return err
			}
			defer cleanup()
			transfer = append(transfer, copyFile)
			workers = 2
		}

		apply := func(change filesync.Change) {
			state.mu.Lock()
			state.progress.Current = change.Path
			state.mu.Unlock()
			err := filesync.Apply(ctx, source.Tree, target.Tree, change, func(n int64) {
				state.mu.Lock()
				state.progress.Bytes += n
				state.mu.Unlock()
			}, transfer...)
			state.mu.Lock()
			defer state.mu.Unlock()
			if err == nil {
				state.progress.Completed++
				delete(state.retry.remaining, change.Path)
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
	state.progress.State = "success"
	if ctx.Err() != nil {
		state.progress.State = "cancelled"
	} else if len(state.progress.Errors) > 0 {
		state.progress.State = "failed"
	}
	state.progress.Current = ""
	state.progress.Retryable = state.progress.State != "success" && len(state.retry.remaining) > 0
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

// RetryFileSync rebuilds a fresh comparison and retries only unfinished selected paths.
func (s *Service) RetryFileSync(id string, prompt AuthPrompt, scan func(filesync.ScanProgress)) (filesync.Progress, error) {
	state := &s.fileSync
	state.mu.Lock()
	if state.cancel != nil || state.progress.ID != id || !state.progress.Retryable || state.retry == nil {
		state.mu.Unlock()
		return filesync.Progress{}, errors.New("没有可重试的同步任务")
	}
	task := state.retry.task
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
		if saved.Left != task.Left || saved.Right != task.Right || saved.Direction != task.Direction || saved.Policy != task.Policy || saved.Transport != task.Transport || saved.Include != task.Include || saved.Exclude != task.Exclude || saved.SyncEmptyDirectories != task.SyncEmptyDirectories {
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
