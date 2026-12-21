package service

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"termferry/internal/filesync"
)

func uploadSource(task filesync.Task) (filesync.Endpoint, error) {
	if err := filesync.Validate(task); err != nil {
		return filesync.Endpoint{}, err
	}
	source, target := task.Left, task.Right
	if task.Direction == "left" {
		source, target = target, source
	}
	if task.Policy == "two-way" || source.ServerID != "" || target.ServerID == "" {
		return filesync.Endpoint{}, errors.New("同步更新适用于本机到远程的单向同步任务")
	}
	return source, nil
}

func (s *Service) validateSavedUploadTask(task filesync.Task) error {
	tasks, err := s.ListFileSyncTasks()
	if err != nil {
		return err
	}
	if task.ID == "" || !slices.ContainsFunc(tasks, func(saved filesync.Task) bool {
		return saved.ID == task.ID && sameSyncConfig(saved, task)
	}) {
		return errors.New("同步任务已修改或删除，请重新打开任务")
	}
	return nil
}

func (s *Service) openFileSyncUploadSource(task filesync.Task) (*filesync.LocalTree, string, error) {
	source, err := uploadSource(task)
	if err != nil {
		return nil, "", err
	}
	if err := s.validateSavedUploadTask(task); err != nil {
		return nil, "", err
	}
	tree, root, err := filesync.OpenLocal(source.Path)
	if err != nil {
		return nil, "", syncDirectoryError(source.Path, err)
	}
	return tree, root, nil
}

func (s *Service) ListFileSyncUploadEntries(task filesync.Task, directory string) ([]filesync.UploadEntry, error) {
	tree, _, err := s.openFileSyncUploadSource(task)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	return filesync.ListUploadEntries(task, tree, directory)
}

func (s *Service) ListFileSyncUploadDirectories(task filesync.Task, directory string) ([]string, error) {
	tree, _, err := s.openFileSyncUploadSource(task)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	return filesync.ListUploadDirectories(task, tree, directory)
}

func (s *Service) ListFileSyncGitChanges(task filesync.Task) ([]filesync.GitUploadFile, error) {
	tree, root, err := s.openFileSyncUploadSource(task)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return filesync.ListGitUploadFiles(ctx, task, tree, root)
}

// StartFileSyncUpload uploads the selected local directory without a comparison.
func (s *Service) StartFileSyncUpload(task filesync.Task, directory string, prompt AuthPrompt) (filesync.Progress, error) {
	if directory == "" {
		return filesync.Progress{}, errors.New("请先选择本机目录")
	}
	return s.startUpload(task, directory, nil, prompt)
}

func (s *Service) StartFileSyncFiles(task filesync.Task, paths []string, prompt AuthPrompt) (filesync.Progress, error) {
	if len(paths) == 0 {
		return filesync.Progress{}, errors.New("请先选择要上传的文件")
	}
	return s.startUpload(task, "", slices.Clone(paths), prompt)
}

func (s *Service) startUpload(task filesync.Task, directory string, paths []string, prompt AuthPrompt) (filesync.Progress, error) {
	if _, err := uploadSource(task); err != nil {
		return filesync.Progress{}, err
	}
	state := &s.fileSync
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cancel != nil {
		return filesync.Progress{}, errors.New("已有文件同步正在运行")
	}
	if state.comparison != nil {
		return filesync.Progress{}, errors.New("已有目录比较正在运行")
	}
	if err := s.validateSavedUploadTask(task); err != nil {
		return filesync.Progress{}, err
	}
	retry := &syncRetry{task: task, directory: directory, paths: paths}
	return s.startUploadRun(retry, prompt), nil
}

// startUploadRun is called with the file sync state locked.
func (s *Service) startUploadRun(retry *syncRetry, prompt AuthPrompt) filesync.Progress {
	progress := filesync.Progress{
		ID: uuid.NewString(), TaskID: retry.task.ID, UploadDirectory: retry.directory,
		UploadFiles: len(retry.paths), State: "running", Errors: []string{},
	}
	s.startFileSyncRun(&syncPreview{task: retry.task}, nil, prompt, retry, progress)
	return progress
}

func (r *syncRetry) isUpload() bool {
	return r.directory != "" || len(r.paths) > 0
}

func (r *syncRetry) planUpload(ctx context.Context, source filesync.Tree) ([]filesync.Change, error) {
	if r.directory != "" {
		return filesync.PlanDirectoryUpload(ctx, r.task, source, r.directory, r.remaining)
	}
	paths := r.paths
	if r.remaining != nil {
		paths = slices.DeleteFunc(slices.Clone(paths), func(name string) bool { return r.remaining[name] == "" })
	}
	return filesync.PlanFileUpload(ctx, r.task, source, paths)
}
