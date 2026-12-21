package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/desktop/automation"
	"termferry/internal/desktop/codex"
	"termferry/internal/desktop/containers"
	"termferry/internal/desktop/database"
	"termferry/internal/desktop/inspection"
	"termferry/internal/desktop/native"
	"termferry/internal/desktop/settings"
	"termferry/internal/desktop/team"
	"termferry/internal/desktop/workspace"
	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
)

// App aggregates the Wails bindings under their existing main.App namespace.
type App struct {
	*automation.Automation
	*codex.Codex
	*containers.Containers
	*database.Database
	*inspection.Inspection
	*native.Native
	*settings.Settings
	*team.Team
	*workspace.Workspace

	ctx context.Context
	svc *service.Service
}

func NewApp(svc *service.Service) *App {
	a := &App{svc: svc}
	ctx := func() context.Context { return a.ctx }
	a.Native = native.New(ctx)
	a.Codex = codex.New(svc, ctx)
	a.Automation = automation.New(svc, ctx, a.Native)
	a.Containers = containers.New(svc, ctx)
	a.Database = database.New(svc, ctx, a.Native)
	a.Inspection = inspection.New(svc, ctx)
	a.Settings = settings.New(svc, ctx, appVersion())
	a.Team = team.New(svc)
	a.Workspace = workspace.New(svc, ctx, a.Codex.CancelCodexInstallation)
	return a
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	automation.Start(a.Automation)
	settings.Start(a.Settings, ctx)
	sshx.SetHostKeyVerifier(func(address, fingerprint string) error {
		return a.svc.VerifyHostKey(address, fingerprint, func() (bool, error) {
			answer, err := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
				Type:          wailsruntime.QuestionDialog,
				Title:         "SSH host key · SSH 主机密钥",
				Message:       fmt.Sprintf("%s\n%s\n\n请通过可信渠道核对指纹，确认后继续连接。\nVerify the fingerprint through a trusted channel before connecting.", address, fingerprint),
				Buttons:       []string{"No", "Yes"},
				DefaultButton: "No",
				CancelButton:  "No",
			})
			return answer == "Yes", err
		})
	})
	// 订阅日志流：后端每产生一条日志就推给前端
	a.svc.SetLogListener(func(entry model.LogEntry) {
		if a.ctx != nil {
			wailsruntime.EventsEmit(a.ctx, "log:entry", entry)
		}
	})

	inspection.Start(a.Inspection, ctx)
	// 启动终端 WebSocket 服务（本地随机端口，供 xterm.js 连接）
	if err := a.StartTerminalServer(); err != nil {
		fmt.Fprintf(os.Stderr, "启动终端通道失败: %v\n", err)
	}
}

func (a *App) shutdown(_ context.Context) {
	automation.Close(a.Automation)
	settings.Close(a.Settings)
	a.StopTerminalServer()
	_ = a.svc.Close()
	inspection.Close(a.Inspection)
}

func appVersion() string {
	var config struct {
		Info struct {
			ProductVersion string `json:"productVersion"`
		} `json:"info"`
	}
	// Wails 和应用界面共用 wails.json 中的发行版本号。
	_ = json.Unmarshal(wailsConfig, &config)
	return config.Info.ProductVersion
}
