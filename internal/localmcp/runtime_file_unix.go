//go:build !windows

package localmcp

import (
	"errors"
	"os"
	"syscall"
)

func protectRuntimeFile(*os.File) error { return nil }

func privateRuntimeFile(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0077 != 0 {
		return errors.New("MCP runtime file must be private to the desktop user")
	}
	return nil
}
