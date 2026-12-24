package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"termferry/internal/desktop/native"
	"termferry/internal/desktop/paste"
	"termferry/internal/desktop/team"
	"termferry/internal/inspectionhost"
	"termferry/internal/localmcp"
	"termferry/internal/service"
)

// main 应用入口。
func main() {
	if len(os.Args) > 1 && os.Args[1] == inspectionhost.Flag {
		// Remove login items created by older versions without opening the app.
		if len(os.Args) == 3 && filepath.IsAbs(os.Args[2]) {
			if host, hostErr := inspectionhost.New(os.Args[2]); hostErr == nil {
				_ = host.Remove()
			}
		}
		return
	}
	if team.RunCommand(os.Args[1:]) {
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--mcp-stdio" {
		if len(os.Args) != 3 {
			fmt.Fprintln(os.Stderr, "Usage: TermFerry --mcp-stdio DATA_DIR")
			os.Exit(1)
		}
		if err := localmcp.Bridge(os.Args[2], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// 数据目录：macOS 放在 Application Support，其余平台遵循 XDG 约定
	dataDir, err := native.DefaultDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "确定数据目录失败: %v\n", err)
		os.Exit(1)
	}
	// Remove the legacy per-user inspection login item after the feature was removed.
	if host, hostErr := inspectionhost.New(dataDir); hostErr == nil {
		_ = host.Remove()
	}
	if runtime.GOOS == "windows" && len(os.Args) == 2 && (os.Args[1] == "--install-paste-menu" || os.Args[1] == "--uninstall-paste-menu") {
		if err := paste.InstallerMenu(dataDir, os.Args[1] == "--install-paste-menu"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--paste" {
		if len(os.Args) != 3 || !filepath.IsAbs(os.Args[2]) {
			os.Exit(2)
		}
		if err := paste.Run(dataDir, filepath.Clean(os.Args[2]), native.OpenPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := paste.InstallDefault(dataDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	svc, err := service.NewDesktop(dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化服务失败: %v\n", err)
		os.Exit(1)
	}

	svc.SetDatabaseComponentVersion(appVersion())
	app := NewApp(svc)
	window := native.LoadWindowPreferences(filepath.Join(dataDir, "window.json"))
	startState := options.Normal
	if window.Geometry.Maximised {
		startState = options.Maximised
	}

	err = wails.Run(&options.App{
		Title:            "TermFerry",
		Frameless:        runtime.GOOS == "windows",
		Width:            window.Geometry.Width,
		Height:           window.Geometry.Height,
		MinWidth:         native.MinWindowWidth,
		MinHeight:        native.MinWindowHeight,
		WindowStartState: startState,
		DragAndDrop:      &options.DragAndDrop{EnableFileDrop: true},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 16, G: 16, B: 16, A: 255},
		OnStartup: func(ctx context.Context) {
			go window.Track(ctx)
			app.startup(ctx)
		},
		OnBeforeClose: window.BeforeClose,
		OnShutdown:    app.shutdown,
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
