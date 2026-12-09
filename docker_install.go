package main

import (
	"context"
	"time"

	"termferry/internal/service"
)

func (a *App) GetDockerInstallation(workspaceID string) (service.DockerInstallation, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	return a.svc.GetDockerInstallation(ctx, workspaceID)
}

func (a *App) InstallDocker(workspaceID string) (service.DockerInstallation, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Minute)
	defer cancel()
	return a.svc.InstallDocker(ctx, workspaceID)
}

func (a *App) GetDockerMirrors(workspaceID string) ([]string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	return a.svc.GetDockerMirrors(ctx, workspaceID)
}

func (a *App) SetDockerMirrors(workspaceID string, addresses []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
	defer cancel()
	return a.svc.SetDockerMirrors(ctx, workspaceID, addresses)
}
