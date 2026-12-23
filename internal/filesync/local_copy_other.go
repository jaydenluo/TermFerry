//go:build !darwin && !linux && !windows

package filesync

import "context"

func inspectDisk(context.Context, string) diskInfo { return diskInfo{} }
