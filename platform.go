package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/model"
)

// emitLog 把日志推送给前端。
func emitLog(ctx context.Context, entry model.LogEntry) {
	wailsruntime.EventsEmit(ctx, "log:entry", entry)
}

// defaultDataDir 返回默认数据目录。TermFerry 沿用旧目录，以继续读取现有服务器和密钥。
//
// macOS: ~/Library/Application Support/ServerKeyManager
// 其他:  $XDG_DATA_HOME 或 ~/.local/share/ServerKeyManager
func defaultDataDir() (string, error) {
	if env := os.Getenv("SKM_DATA_DIR"); env != "" {
		return env, nil
	}
	if goruntime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "Application Support", "ServerKeyManager"), nil
	}
	if env := os.Getenv("XDG_DATA_HOME"); env != "" {
		return filepath.Join(env, "ServerKeyManager"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "ServerKeyManager"), nil
}

// openPath 在系统文件管理器中打开路径。
func openPath(path string) error {
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("explorer", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开目录失败: %w", err)
	}
	return nil
}

// revealInFolder 在系统文件管理器中打开某个文件所在的文件夹，并尽量选中该文件。
//
// 各平台做法不同：
//   - macOS:   open -R <file>            在 Finder 中定位并选中文件
//   - Windows: explorer /select,"<file>"  在资源管理器中定位并选中文件
//   - Linux:   xdg-open <dir>            打开所在目录（多数桌面环境不支持选中文件）
//
// 文件不存在时只打开所在目录。
func revealInFolder(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("路径为空")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	dir := filepath.Dir(abs)

	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		if _, err := os.Stat(abs); err == nil {
			// open -R 会在 Finder 中打开所在目录并选中该文件
			cmd = exec.Command("open", "-R", abs)
		} else {
			cmd = exec.Command("open", dir)
		}
	case "windows":
		if _, err := os.Stat(abs); err == nil {
			cmd = exec.Command("explorer", "/select,"+abs)
		} else {
			cmd = exec.Command("explorer", dir)
		}
	default:
		cmd = exec.Command("xdg-open", dir)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开文件夹失败: %w", err)
	}
	// Windows 的 explorer 即使成功也会返回非 0 退出码，这里不作为错误处理
	return nil
}
