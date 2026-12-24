//go:build !darwin && !windows

package paste

import "errors"

func installMenu(bool) error            { return errors.New("此平台暂不支持文件管理器菜单") }
func menuInstalled() bool               { return false }
func InstallDefault(string) error       { return nil }
func clipboardPaths() ([]string, error) { return nil, errors.New("此平台暂不支持文件粘贴") }
