package main

import (
	"os"
	"strconv"
	"syscall"
)

func groupIdentity(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	stat := info.Sys().(*syscall.Stat_t)
	return strconv.FormatUint(stat.Ino, 10)
}
