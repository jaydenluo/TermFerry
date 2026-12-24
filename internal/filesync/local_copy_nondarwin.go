//go:build !darwin

package filesync

import (
	"context"
	"os"
)

func cloneToPath(*os.File, *LocalTree, string) bool { return false }

func inspectDisks(ctx context.Context, left, right string, _ int) (diskInfo, diskInfo) {
	return inspectDisk(ctx, left), inspectDisk(ctx, right)
}
