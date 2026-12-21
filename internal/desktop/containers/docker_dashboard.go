package containers

import (
	"context"
	"fmt"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/service"
)

func (a *Containers) ListDockerContainers(workspaceID string) ([]service.DockerContainer, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.ListDockerContainers(ctx, workspaceID)
}

func (a *Containers) GetLiveContainerSamples(workspaceID string) ([]service.ContainerSample, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.GetLiveContainerSamples(ctx, workspaceID)
}

func (a *Containers) GetDockerContainerLogs(workspaceID, containerID string) (service.DockerLogSnapshot, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.GetDockerContainerLogs(ctx, workspaceID, containerID)
}

func (a *Containers) GetContainerWorkspaceID(serverID string) string {
	return a.svc.GetContainerWorkspaceID(serverID)
}

func (a *Containers) ConfigureRemoteCollector(workspaceID string, interval, days int, diskIO bool, requestID string) error {
	// Allow all three 60-second pull attempts plus setup and verification.
	ctx, cancel := context.WithTimeout(a.ctx(), 4*time.Minute)
	defer cancel()
	return a.svc.ConfigureRemoteCollector(ctx, workspaceID, interval, days, diskIO, func(stage, image string) {
		wailsruntime.EventsEmit(a.ctx(), "collector:progress:"+requestID, stage, image)
	})
}

func (a *Containers) QueryRemoteCollector(workspaceID, containerID string, minutes int) (service.RemoteCollectorState, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	return a.svc.QueryRemoteCollector(ctx, workspaceID, containerID, minutes)
}

// Each request owns its SSH command session, never the workspace connection.
type containerQuery struct{ cancel context.CancelFunc }

func (a *Containers) QueryRemoteCollectorRequest(workspaceID, containerID string, minutes int, requestID string) (service.RemoteCollectorState, error) {
	if len(requestID) < 1 || len(requestID) > 100 {
		return service.RemoteCollectorState{}, fmt.Errorf("invalid request ID")
	}
	ctx, cancel := context.WithTimeout(a.ctx(), 12*time.Second)
	defer cancel()
	query := &containerQuery{cancel: cancel}
	if _, loaded := a.dockerQueries.LoadOrStore(requestID, query); loaded {
		a.dockerQueries.Delete(requestID)
		return service.RemoteCollectorState{}, context.Canceled
	}
	defer a.dockerQueries.Delete(requestID)
	return a.svc.QueryRemoteCollector(ctx, workspaceID, containerID, minutes)
}

func (a *Containers) CancelContainerQuery(requestID string) {
	if len(requestID) < 1 || len(requestID) > 100 {
		return
	}
	tombstone := &containerQuery{}
	if value, loaded := a.dockerQueries.LoadOrStore(requestID, tombstone); loaded {
		if cancel := value.(*containerQuery).cancel; cancel != nil {
			cancel()
		}
	} else {
		time.AfterFunc(15*time.Second, func() { a.dockerQueries.CompareAndDelete(requestID, tombstone) })
	}
}
