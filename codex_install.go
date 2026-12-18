package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"github.com/zalando/go-keyring"

	"termferry/internal/service"
)

const codexKeyringService = "termferry-codex-api"

func codexKeyringAccount(address string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(address)))
}

func (a *App) ReadCodexAPIKey(address string) (string, error) {
	key, err := keyring.Get(codexKeyringService, codexKeyringAccount(address))
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	return key, err
}

func (a *App) SaveCodexAPIKey(address, key string) error {
	return keyring.Set(codexKeyringService, codexKeyringAccount(address), key)
}

func (a *App) DeleteCodexAPIKey(address string) error {
	err := keyring.Delete(codexKeyringService, codexKeyringAccount(address))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

func (a *App) GetCodexInstallation(workspaceID string) (service.CodexInstallation, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	return a.svc.GetCodexInstallation(ctx, workspaceID)
}

func (a *App) CanDownloadCodexInstaller(workspaceID string) (bool, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
	defer cancel()
	return a.svc.CanDownloadCodexInstaller(ctx, workspaceID)
}

func (a *App) SetCodexCopyPatch(workspaceID string, enabled bool) error {
	ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	return a.svc.SetCodexCopyPatch(ctx, workspaceID, enabled)
}

func (a *App) RepairCodexCommand(workspaceID string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	return a.svc.RepairCodexCommand(ctx, workspaceID, func(stage string) {
		wailsruntime.EventsEmit(a.ctx, "codex:install:"+workspaceID, stage)
	})
}

func (a *App) InstallCodex(workspaceID, method, baseURL, apiKey, model string) (string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 8*time.Minute)
	defer cancel()
	if _, running := a.codexInstalls.LoadOrStore(workspaceID, context.CancelFunc(cancel)); running {
		return "", errors.New("此工作台已有 Codex 安装任务")
	}
	defer a.codexInstalls.Delete(workspaceID)
	version, err := a.svc.InstallCodex(ctx, workspaceID, method, baseURL, apiKey, model, func(stage string) {
		wailsruntime.EventsEmit(a.ctx, "codex:install:"+workspaceID, stage)
	})
	if err != nil {
		switch ctx.Err() {
		case context.Canceled:
			return "", errors.New("已停止 Codex 安装")
		case context.DeadlineExceeded:
			return "", errors.New("Codex 安装超时，请检查服务器下载网络后重试")
		}
	}
	return version, err
}

func (a *App) CancelCodexInstallation(workspaceID string) bool {
	cancel, running := a.codexInstalls.Load(workspaceID)
	if running {
		cancel.(context.CancelFunc)()
	}
	return running
}

func (a *App) RemoveCodex(workspaceID string) error {
	ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
	defer cancel()
	return a.svc.RemoveCodex(ctx, workspaceID)
}
