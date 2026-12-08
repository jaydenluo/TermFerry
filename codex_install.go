package main

import (
	"context"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) CodexVersion(workspaceID string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	return a.svc.CodexVersion(ctx, workspaceID)
}

func (a *App) InstallCodex(workspaceID, method, baseURL, apiKey, model string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 8*time.Minute)
	defer cancel()
	return a.svc.InstallCodex(ctx, workspaceID, method, baseURL, apiKey, model, func(stage string) {
		wailsruntime.EventsEmit(a.ctx, "codex:install:"+workspaceID, stage)
	})
}

func (a *App) RemoveCodex(workspaceID string) error {
	ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
	defer cancel()
	return a.svc.RemoveCodex(ctx, workspaceID)
}
