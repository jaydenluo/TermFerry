//go:build !darwin

package native

import (
	"context"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func setWindowAppearance(ctx context.Context, dark bool) {
	if dark {
		wailsruntime.WindowSetDarkTheme(ctx)
		return
	}
	wailsruntime.WindowSetLightTheme(ctx)
}

func currentWindowGeometry(ctx context.Context) (int, int, bool) {
	if wailsruntime.WindowIsMinimised(ctx) || wailsruntime.WindowIsFullscreen(ctx) {
		return 0, 0, false
	}
	if wailsruntime.WindowIsMaximised(ctx) {
		return 0, 0, true
	}
	width, height := wailsruntime.WindowGetSize(ctx)
	return width, height, false
}
