package workspace

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/service"
)

type WorkspaceTransfer struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Direction   string `json:"direction"`
	LocalPath   string `json:"localPath"`
	RemotePath  string `json:"remotePath"`
	Folder      bool   `json:"folder"`
	Status      string `json:"status"`
	UpdatedAt   string `json:"updatedAt"`
	Error       string `json:"error"`
	Bytes       int64  `json:"bytes"`
	Total       int64  `json:"total"`
	Rate        int64  `json:"rate"`
	Server      string `json:"server"`
	Retryable   bool   `json:"retryable"`
	target      service.WorkspaceTransferTarget
}

type workspaceTransferQueue struct {
	mu      sync.Mutex
	tasks   []*WorkspaceTransfer
	running bool
	cancel  context.CancelFunc
}

func (a *Workspace) ListWorkspaceTransfers() []WorkspaceTransfer {
	q := &a.transfers
	q.mu.Lock()
	defer q.mu.Unlock()
	result := make([]WorkspaceTransfer, 0, len(q.tasks))
	for i := len(q.tasks) - 1; i >= 0; i-- {
		job := *q.tasks[i]
		if job.Status == "failed" || job.Status == "cancelled" {
			job.Retryable = a.svc.FindTransferWorkspace(job.WorkspaceID, job.target) != ""
		}
		result = append(result, job)
	}
	return result
}

func (a *Workspace) EnqueueWorkspaceTransfer(workspaceID, direction, localPath, remotePath string, folder bool) (WorkspaceTransfer, error) {
	if direction != "upload" && direction != "download" {
		return WorkspaceTransfer{}, fmt.Errorf("无效的文件传输任务")
	}
	target, err := a.svc.WorkspaceTransferTarget(workspaceID)
	if err != nil {
		return WorkspaceTransfer{}, err
	}
	server := target.Alias
	if server == "" {
		server = target.Host
	}
	q := &a.transfers
	q.mu.Lock()
	job := WorkspaceTransfer{
		ID: uuid.NewString(), WorkspaceID: workspaceID, Direction: direction,
		LocalPath: localPath, RemotePath: remotePath, Folder: folder, Status: "queued",
		Server: server, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), target: target,
	}
	q.tasks = append(q.tasks, &job)
	result := job
	a.startWorkspaceTransfersLocked()
	q.mu.Unlock()
	return result, nil
}

func (a *Workspace) CancelWorkspaceTransfer(id string) {
	q := &a.transfers
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.tasks {
		if job.ID != id {
			continue
		}
		if job.Status == "queued" {
			job.Status = "cancelled"
		} else if job.Status == "running" {
			job.Status = "cancelling"
			q.cancel()
		} else {
			return
		}
		job.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		return
	}
}

func (a *Workspace) RetryWorkspaceTransfer(id string) error {
	q := &a.transfers
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, job := range q.tasks {
		if job.ID != id || (job.Status != "failed" && job.Status != "cancelled") {
			continue
		}
		workspaceID := a.svc.FindTransferWorkspace(job.WorkspaceID, job.target)
		if workspaceID == "" {
			return errors.New("请连接原服务器后重试传输")
		}
		job.WorkspaceID = workspaceID
		job.Status, job.Error = "queued", ""
		job.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		job.Bytes, job.Total, job.Rate = 0, 0, 0
		// Preserve FIFO order for tasks already waiting in the queue.
		copy(q.tasks[i:], q.tasks[i+1:])
		q.tasks[len(q.tasks)-1] = job
		a.startWorkspaceTransfersLocked()
		return nil
	}
	return nil
}

func (a *Workspace) ClearWorkspaceTransfers() {
	q := &a.transfers
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.tasks[:0]
	for _, job := range q.tasks {
		if job.Status == "queued" || job.Status == "running" || job.Status == "cancelling" {
			kept = append(kept, job)
		}
	}
	clear(q.tasks[len(kept):])
	q.tasks = kept
}

func (a *Workspace) startWorkspaceTransfersLocked() {
	if !a.transfers.running {
		a.transfers.running = true
		go a.runWorkspaceTransfers()
	}
}

func (a *Workspace) runWorkspaceTransfers() {
	q := &a.transfers
	for {
		q.mu.Lock()
		var next *WorkspaceTransfer
		for _, job := range q.tasks {
			if job.Status == "queued" {
				next = job
				break
			}
		}
		if next == nil {
			q.running = false
			q.mu.Unlock()
			return
		}
		ctx, cancel := context.WithCancel(a.ctx())
		q.cancel = cancel
		next.Status = "running"
		next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		job := *next
		q.mu.Unlock()

		since := time.Now()
		err := a.svc.TransferWorkspaceFile(ctx, job.WorkspaceID, job.Direction, job.LocalPath, job.RemotePath, job.Folder, func(bytes, total int64) {
			q.mu.Lock()
			defer q.mu.Unlock()
			if bytes == 0 {
				since = time.Now()
			}
			next.Bytes, next.Total = bytes, total
			if seconds := time.Since(since).Seconds(); seconds >= 0.25 {
				next.Rate = int64(float64(bytes) / seconds)
			}
		})
		cancel()
		q.mu.Lock()
		next.Status = "completed"
		if errors.Is(err, context.Canceled) {
			next.Status = "cancelled"
		} else if err != nil {
			next.Status, next.Error = "failed", err.Error()
		}
		next.Rate = 0
		next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		q.cancel = nil
		job = *next
		q.mu.Unlock()
		a.emitWorkspaceTransfer(job)
	}
}

func (a *Workspace) emitWorkspaceTransfer(job WorkspaceTransfer) {
	wailsruntime.EventsEmit(a.ctx(), "workspace:transfer", job)
}
