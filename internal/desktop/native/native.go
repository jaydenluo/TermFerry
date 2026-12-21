package native

import (
	"context"
	"os"
	"path/filepath"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/sshx"
)

type Native struct {
	ctx func() context.Context
}

func New(ctx func() context.Context) *Native {
	return &Native{ctx: ctx}
}

// SetWindowAppearance 同步原生窗口的主题。
func (a *Native) SetWindowAppearance(theme string) {
	setWindowAppearance(a.ctx(), theme == "dark")
}

// PickLocalFile 弹出系统文件选择框，让用户挑一个本机文件（用于上传）。
func (a *Native) PickLocalFile(title string) (string, error) {
	return wailsruntime.OpenFileDialog(a.ctx(), wailsruntime.OpenDialogOptions{
		Title: title,
	})
}

// PickLocalPrivateKey 选择 SSH 私钥文件并返回路径。
func (a *Native) PickLocalPrivateKey(title string) (string, error) {
	options := wailsruntime.OpenDialogOptions{
		Title: title, ShowHiddenFiles: true,
	}
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, ".ssh")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			options.DefaultDirectory = dir
		}
	}
	path, err := wailsruntime.OpenFileDialog(a.ctx(), options)
	if err != nil || path == "" {
		return path, err
	}
	if err := sshx.ValidatePrivateKeyFile(path); err != nil {
		return "", err
	}
	return path, nil
}

// PickLocalFolder 弹出系统文件夹选择框。
func (a *Native) PickLocalFolder(title string) (string, error) {
	return wailsruntime.OpenDirectoryDialog(a.ctx(), wailsruntime.OpenDialogOptions{
		Title: title,
	})
}

// PickSavePath 弹出系统保存对话框，让用户选一个本机保存位置（用于下载）。
func (a *Native) PickSavePath(defaultName, title string) (string, error) {
	return wailsruntime.SaveFileDialog(a.ctx(), wailsruntime.SaveDialogOptions{
		Title:           title,
		DefaultFilename: defaultName,
	})
}
