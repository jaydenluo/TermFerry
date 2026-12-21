package database

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"termferry/internal/service"
)

func (a *Database) ExportDatabasePreview(workspaceID string, input service.DatabasePreviewInput, requestID string) (int, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 5*time.Minute, func(ctx context.Context) (int, error) {
		path, err := a.dialogs.PickSavePath("results.jsonl", "导出筛选结果 (JSON Lines)")
		if err != nil || path == "" {
			return -1, err
		}
		return a.saveDatabasePreview(ctx, workspaceID, input, path)
	})
}

func (a *Database) saveDatabasePreview(ctx context.Context, workspaceID string, input service.DatabasePreviewInput, path string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".termferry-*.jsonl")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	n, err := a.svc.ExportDatabasePreview(ctx, workspaceID, input, f)
	closeErr := f.Close()
	if err != nil {
		return 0, err
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return n, os.Rename(f.Name(), path)
}
