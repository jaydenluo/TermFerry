package native

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/sshx"
)

type LocalUploadItem struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Folder bool   `json:"folder"`
}

// InspectLocalUploadItems determines the type of each dropped local path.
func (a *Native) InspectLocalUploadItems(paths []string) ([]LocalUploadItem, error) {
	items := make([]LocalUploadItem, 0, len(paths))
	seen := make(map[string]bool)
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("invalid local path: %q", path)
		}
		path = filepath.Clean(path)
		if seen[path] {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("unsupported upload source: %s", path)
		}
		seen[path] = true
		items = append(items, LocalUploadItem{Path: path, Name: filepath.Base(path), Folder: info.IsDir()})
	}
	return items, nil
}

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

type LocalUploadListing struct {
	Path   string            `json:"path"`
	Parent string            `json:"parent"`
	Items  []LocalUploadItem `json:"items"`
}

// ListLocalUploadItems supplies the upload chooser with one directory level.
func (a *Native) ListLocalUploadItems(directory string) (LocalUploadListing, error) {
	if directory == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return LocalUploadListing{}, err
		}
		directory = home
	}
	path, err := filepath.Abs(directory)
	if err != nil {
		return LocalUploadListing{}, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return LocalUploadListing{}, err
	}
	result := LocalUploadListing{Path: path, Parent: filepath.Dir(path), Items: []LocalUploadItem{}}
	for _, entry := range entries {
		if !entry.IsDir() && !entry.Type().IsRegular() {
			continue
		}
		result.Items = append(result.Items, LocalUploadItem{
			Path: filepath.Join(path, entry.Name()), Name: entry.Name(), Folder: entry.IsDir(),
		})
	}
	return result, nil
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
