//go:build !darwin

package filesync

import "os"

func cloneToPath(*os.File, *LocalTree, string) bool { return false }
