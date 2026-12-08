package main

import (
	"fmt"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"termferry/internal/service"
)

// main 应用入口。
func main() {
	// 数据目录：macOS 放在 Application Support，其余平台遵循 XDG 约定
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "确定数据目录失败: %v\n", err)
		os.Exit(1)
	}
	svc, err := service.New(dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化服务失败: %v\n", err)
		os.Exit(1)
	}

	app := NewApp(svc)

	err = wails.Run(&options.App{
		Title:     "TermFerry",
		Width:     1360,
		Height:    880,
		MinWidth:  1080,
		MinHeight: 640,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 16, G: 16, B: 16, A: 255},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []interface{}{
			app,
		},
		Mac: &mac.Options{
			TitleBar:             mac.TitleBarHidden(),
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			About: &mac.AboutInfo{
				Title:   "TermFerry",
				Message: "SSH 连接与 SFTP 文件传输",
			},
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "运行失败: %v\n", err)
	}
}
