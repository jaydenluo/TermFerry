// Interactive smoke fixture. Build with frontend/tests/inspection-desktop.cjs.
// No production service, system settings writes or permission requests.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/inspectionnotify"
	"termferry/internal/service"
)

type App struct {
	center  *inspectionnotify.Center
	history service.InspectionState
}

func (a *App) GetInspections() service.InspectionState                  { return a.history }
func (a *App) ListSavedDatabaseProfiles() []string                      { return []string{} }
func (a *App) GetInspectionNotificationStatus() inspectionnotify.Status { return a.center.Status() }

func main() {
	if len(os.Args) != 2 {
		panic("expected fixture assets directory")
	}
	app := &App{center: inspectionnotify.New()}
	defer app.center.Close()
	app.history.Checks = []service.InspectionCheck{}
	for _, kind := range []string{"alarm", "recovered", "repair_failed"} {
		app.history.Events = append(app.history.Events, service.InspectionEvent{
			ID: uuid.NewString(), Kind: kind,
			Rule:   service.InspectionRule{Kind: "disk", Target: "fixture-only-" + kind},
			Sample: service.InspectionSample{At: time.Now(), Detail: "fixture-private-detail"},
		})
	}
	err := wails.Run(&options.App{
		Title: "F06 · Isolated notification test", Bind: []interface{}{app},
		AssetServer: &assetserver.Options{Assets: os.DirFS(os.Args[1])},
		Windows:     &windows.Options{WebviewUserDataPath: filepath.Join(filepath.Dir(os.Args[1]), "webview")},
		OnDomReady: func(ctx context.Context) {
			changed := func() { runtime.EventsEmit(ctx, "inspection:changed") }
			app.center.Bind(changed, func() {
				runtime.WindowShow(ctx)
				changed()
			})
			permission := app.center.Status().Permission
			fmt.Println("Native permission:", permission)
			if permission != "allowed" {
				fmt.Println("Delivery blocked. Inspect the in-app notice. No permission request made.")
				return
			}
			fmt.Println("Expect one notification per kind with no fixture strings. Click each in turn.")
			for _, event := range app.history.Events {
				app.center.Post(event.ID, event.Kind)
				app.center.Post(event.ID, event.Kind)
			}
		},
	})
	if err != nil {
		panic(err)
	}
}
