package workspace

import (
	"context"
	"fmt"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/filesync"
	"termferry/internal/service"
)

// OpenFileSyncBrowser opens an SFTP connection for selecting a remote folder.
func (a *Workspace) OpenFileSyncBrowser(serverID, flow string) (*service.WorkspaceInfo, error) {
	return a.svc.OpenFileSyncBrowser(serverID, a.authPrompt(flow, 60*time.Second))
}

// ListFileSyncTasks 读取已保存的同步任务。
func (a *Workspace) ListFileSyncTasks() ([]filesync.Task, error) { return a.svc.ListFileSyncTasks() }

// SaveFileSyncTask 保存同步任务。
func (a *Workspace) SaveFileSyncTask(task filesync.Task) (filesync.Task, error) {
	return a.svc.SaveFileSyncTask(task)
}

// DeleteFileSyncTask 删除同步任务。
func (a *Workspace) DeleteFileSyncTask(id string) error { return a.svc.DeleteFileSyncTask(id) }

// LastFileSyncComparison 读取任务最近一次成功的比较结果。
func (a *Workspace) LastFileSyncComparison(id string) (filesync.Comparison, error) {
	return a.svc.LastFileSyncComparison(id)
}

// PreviewFileSync 比较同步目录。
func (a *Workspace) PreviewFileSync(task filesync.Task, flow string) (filesync.Preview, error) {
	return a.svc.PreviewFileSync(task, a.authPrompt(flow, 60*time.Second), func(progress filesync.ScanProgress) {
		if a.ctx() != nil && flow != "" {
			wailsruntime.EventsEmit(a.ctx(), "filesync:scan:"+flow, progress)
		}
	})
}

// ReplanFileSync switches direction using the existing preview's directory listing.
func (a *Workspace) ReplanFileSync(task filesync.Task, previewID, flow string) (filesync.Preview, error) {
	return a.svc.ReplanFileSync(task, previewID, a.authPrompt(flow, 60*time.Second))
}

// StartFileSync 执行选中的文件变更。
func (a *Workspace) StartFileSync(id string, paths []string, decisions map[string]string, flow string) (filesync.Progress, error) {
	return a.svc.StartFileSync(id, paths, a.authPrompt(flow, 60*time.Second), decisions)
}

func (a *Workspace) ListFileSyncUploadDirectories(task filesync.Task, directory string) ([]string, error) {
	return a.svc.ListFileSyncUploadDirectories(task, directory)
}

func (a *Workspace) StartFileSyncUpload(task filesync.Task, directory, flow string) (filesync.Progress, error) {
	return a.svc.StartFileSyncUpload(task, directory, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) ListFileSyncUploadEntries(task filesync.Task, directory string) ([]filesync.UploadEntry, error) {
	return a.svc.ListFileSyncUploadEntries(task, directory)
}

func (a *Workspace) ListFileSyncGitChanges(task filesync.Task) ([]filesync.GitUploadFile, error) {
	return a.svc.ListFileSyncGitChanges(task)
}

func (a *Workspace) StartFileSyncFiles(task filesync.Task, paths []string, flow string) (filesync.Progress, error) {
	return a.svc.StartFileSyncFiles(task, paths, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) ListFileSyncBackups(taskID string) ([]service.FileSyncBackup, error) {
	return a.svc.ListFileSyncBackups(taskID)
}

func (a *Workspace) RestoreFileSyncBackup(task filesync.Task, backupID, flow string) error {
	return a.svc.RestoreFileSyncBackup(task, backupID, a.authPrompt(flow, 60*time.Second))
}

// FileSyncProgress 查询同步进度。
func (a *Workspace) FileSyncProgress() filesync.Progress { return a.svc.FileSyncProgress() }

// CancelFileSync 取消正在执行的同步。
func (a *Workspace) CancelFileSync() { a.svc.CancelFileSync() }

func (a *Workspace) SetFileSyncPaused(comparison, paused bool) bool {
	return a.svc.SetFileSyncPaused(comparison, paused)
}

func (a *Workspace) StopFileSyncComparison() bool {
	return a.svc.StopFileSyncComparison()
}

func (a *Workspace) CheckFileSyncRsync(task filesync.Task, flow string) ([]service.RsyncDependency, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return a.svc.CheckFileSyncRsync(ctx, task, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) InstallFileSyncRsync(serverID, flow string) (service.RsyncDependency, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, loaded := a.rsyncInstalls.LoadOrStore(flow, context.CancelFunc(cancel)); loaded {
		return service.RsyncDependency{}, fmt.Errorf("正在安装 rsync，请稍后重试")
	}
	defer a.rsyncInstalls.Delete(flow)
	return a.svc.InstallFileSyncRsync(ctx, serverID, a.authPrompt(flow, 60*time.Second))
}

func (a *Workspace) CancelRsyncInstallation(flow string) bool {
	if cancel, ok := a.rsyncInstalls.Load(flow); ok {
		cancel.(context.CancelFunc)()
		return true
	}
	return false
}

func (a *Workspace) RetryFileSync(id, flow string) (filesync.Progress, error) {
	return a.svc.RetryFileSync(id, a.authPrompt(flow, 60*time.Second), func(progress filesync.ScanProgress) {
		if a.ctx() != nil && flow != "" {
			wailsruntime.EventsEmit(a.ctx(), "filesync:scan:"+flow, progress)
		}
	})
}
