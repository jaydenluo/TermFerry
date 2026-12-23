package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"termferry/internal/desktop/native"
	"termferry/internal/desktop/team"
	"termferry/internal/inspectionhost"
	"termferry/internal/inspectionnotify"
	"termferry/internal/localmcp"
	"termferry/internal/service"
)

// main 应用入口。
func main() {
	if len(os.Args) > 1 && os.Args[1] == inspectionhost.Flag {
		if len(os.Args) != 3 || !filepath.IsAbs(os.Args[2]) {
			os.Exit(2)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		alerts := inspectionnotify.New()
		err := service.RunInspectionBackground(ctx, os.Args[2], func(notices []service.InspectionNotice) {
			for _, notice := range notices {
				alerts.Post(notice.ID, notice.Kind)
			}
		})
		alerts.Close()
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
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
	svc, err := service.NewDesktop(dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化服务失败: %v\n", err)
		os.Exit(1)
	}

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
			if err := app.ConfigureInspectionBackground("resume"); err != nil {
				fmt.Fprintf(os.Stderr, "恢复后台巡检失败: %v\n", err)
			}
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
