package main

import (
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/filesync"
)

// ListFileSyncTasks 读取已保存的同步任务。
func (a *App) ListFileSyncTasks() ([]filesync.Task, error) { return a.svc.ListFileSyncTasks() }

// SaveFileSyncTask 保存同步任务。
func (a *App) SaveFileSyncTask(task filesync.Task) (filesync.Task, error) {
	return a.svc.SaveFileSyncTask(task)
}

// DeleteFileSyncTask 删除同步任务。
func (a *App) DeleteFileSyncTask(id string) error { return a.svc.DeleteFileSyncTask(id) }

// LastFileSyncComparison 读取任务最近一次成功的比较结果。
func (a *App) LastFileSyncComparison(id string) (filesync.Comparison, error) {
	return a.svc.LastFileSyncComparison(id)
}

// PreviewFileSync 比较同步目录。
func (a *App) PreviewFileSync(task filesync.Task, flow string) (filesync.Preview, error) {
	return a.svc.PreviewFileSync(task, a.authPrompt(flow, 60*time.Second), func(progress filesync.ScanProgress) {
		if a.ctx != nil && flow != "" {
			wailsruntime.EventsEmit(a.ctx, "filesync:scan:"+flow, progress)
		}
	})
}

// StartFileSync 执行选中的文件变更。
func (a *App) StartFileSync(id string, paths []string, flow string) (filesync.Progress, error) {
	return a.svc.StartFileSync(id, paths, a.authPrompt(flow, 60*time.Second))
}

// FileSyncProgress 查询同步进度。
func (a *App) FileSyncProgress() filesync.Progress { return a.svc.FileSyncProgress() }

// CancelFileSync 取消正在执行的同步。
func (a *App) CancelFileSync() { a.svc.CancelFileSync() }
