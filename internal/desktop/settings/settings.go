package settings

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"

	"termferry/internal/desktop/native"
	"termferry/internal/service"
	"termferry/internal/update"
)

type Settings struct {
	ctx              func() context.Context
	svc              *service.Service
	version          string
	updateMu         sync.Mutex
	updateCtx        context.Context
	cancelUpdate     context.CancelFunc
	checkedUpdate    update.Release
	preparedUpdate   *update.Prepared
	updateRestarting bool
}

func New(svc *service.Service, ctx func() context.Context, version string) *Settings {
	return &Settings{svc: svc, ctx: ctx, version: version}
}

func Start(a *Settings, ctx context.Context) {
	a.updateCtx, a.cancelUpdate = context.WithCancel(ctx)
}

func Close(a *Settings) {
	a.closeUpdate()
}

// AppInfo 返回应用信息，供前端展示。
type AppInfo struct {
	Version   string `json:"version"`
	DataDir   string `json:"dataDir"`
	KeyDir    string `json:"keyDir"`
	VaultOK   bool   `json:"vaultOk"`
	Platform  string `json:"platform"`
	BuildTime string `json:"buildTime"`
}

// GetAppInfo 返回应用信息。
func (a *Settings) GetAppInfo() AppInfo {
	return AppInfo{
		Version:   a.version,
		DataDir:   a.svc.DataDir(),
		KeyDir:    filepath.Join(a.svc.DataDir(), "keys"),
		VaultOK:   a.svc.VaultAvailable(),
		Platform:  fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		BuildTime: "2026-12-07",
	}
}

// OpenDataDir 在文件管理器中打开数据目录。
func (a *Settings) OpenDataDir() error {
	return native.OpenPath(a.svc.DataDir())
}

// OpenKeyDir 在文件管理器中打开密钥目录。
func (a *Settings) OpenKeyDir() error {
	return native.OpenPath(filepath.Join(a.svc.DataDir(), "keys"))
}

// RevealInFolder 在文件管理器中打开指定文件所在的文件夹，并尽量选中该文件。
//
// 用于「浏览」按钮：把用户带到私钥所在目录，方便直接取用或备份。
func (a *Settings) RevealInFolder(path string) error {
	return native.RevealPath(path)
}
