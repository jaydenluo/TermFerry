//go:build !darwin

package main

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
