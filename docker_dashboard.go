package main

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *App) ListDockerContainers(workspaceID string) ([]service.DockerContainer, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.ListDockerContainers(ctx, workspaceID)
}

func (a *App) GetDockerContainerLogs(workspaceID, containerID string) (service.DockerLogSnapshot, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	return a.svc.GetDockerContainerLogs(ctx, workspaceID, containerID)
}

func (a *App) GetContainerHost(serverID string) (service.ContainerHost, error) {
	return a.svc.GetContainerHost(serverID)
}

func (a *App) SetContainerMonitoring(serverID string, enabled bool) error {
	return a.svc.SetContainerMonitoring(serverID, enabled)
}

func (a *App) GetContainerHistory(serverID, containerID string, minutes int) ([]service.ContainerSample, error) {
	return a.svc.GetContainerHistory(serverID, containerID, minutes)
}
