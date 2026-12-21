package database

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"termferry/internal/service"
)

type databaseTransferExportResult struct {
	Count       int    `json:"count"`
	Path        string `json:"path"`
	PartialPath string `json:"partialPath"`
	Error       string `json:"error"`
}

func (a *Database) ExportDatabaseData(workspaceID string, input service.DatabaseExportInput, requestID string) (databaseTransferExportResult, error) {
	switch input.Format {
	case "csv", "xlsx", "json", "sql":
	default:
		return databaseTransferExportResult{}, errors.New("不支持的导出格式")
	}
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Minute, func(ctx context.Context) (databaseTransferExportResult, error) {
		path, err := a.dialogs.PickSavePath("results."+input.Format, "导出数据库数据")
		if err != nil || path == "" {
			return databaseTransferExportResult{}, err
		}
		return a.saveDatabaseTransfer(ctx, workspaceID, input, path)
	})
}

func (a *Database) saveDatabaseTransfer(ctx context.Context, workspaceID string, input service.DatabaseExportInput, path string) (databaseTransferExportResult, error) {
	if err := ctx.Err(); err != nil {
		return databaseTransferExportResult{}, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return databaseTransferExportResult{}, err
	}
	writer := bufio.NewWriterSize(file, 64<<10)
	count, exportErr := a.svc.ExportDatabaseData(ctx, workspaceID, input, writer)
	err = errors.Join(exportErr, writer.Flush(), file.Close(), ctx.Err())
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return databaseTransferExportResult{Count: count, PartialPath: file.Name(), Error: err.Error()}, nil
	}
	return databaseTransferExportResult{Count: count, Path: path}, nil
}

func (a *Database) ImportDatabaseData(workspaceID, path string, input service.DatabaseImportInput, action, requestID string) (service.DatabaseImportResult, error) {
	return withDatabaseRequest(a, workspaceID, requestID, 30*time.Minute, func(ctx context.Context) (service.DatabaseImportResult, error) {
		return a.svc.ImportDatabaseData(ctx, workspaceID, path, input, action)
	})
}
