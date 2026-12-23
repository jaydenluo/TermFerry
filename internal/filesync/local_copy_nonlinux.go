//go:build !linux

package filesync

import "os"

func cloneToFile(*os.File, *os.File) bool { return false }
