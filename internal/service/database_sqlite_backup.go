package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite"
)

func (s *Service) createSQLiteLocalBackup(ctx context.Context, workspaceID, profileID string, target databaseBackupTarget, input DatabaseBackupInput, progress func(DatabaseBackupProgress)) (result DatabaseBackupResult, operationErr error) {
	if input.StructureOnly || len(input.Tables) != 0 || input.Schema != "" && input.Schema != "main" {
		return result, fmt.Errorf("SQLite 在线备份需要选择整个数据库")
	}
	path, err := checkDatabaseBackupPath(input.Path)
	if err != nil {
		return result, err
	}
	result.Path = path
	ctx, finish := withDatabaseLifetime(ctx, target.lifetime)
	defer finish()
	job := input.backupJob(profileID, DatabaseSQLite, "main")
	job.Path = path
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	defer s.completeDatabaseBackupJob(&job, ctx, &operationErr)
	emit := func(stage string, size int64) {
		job.Stage, job.Bytes = stage, size
		if progress != nil {
			progress(DatabaseBackupProgress{Stage: stage, Path: path, Bytes: size})
		}
	}
	emit("preflight", 0)
	unlock, err := lockDatabaseBackupPath(path)
	if err != nil {
		return result, err
	}
	defer unlock()
	existing, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if existing != nil {
		if !input.Overwrite {
			return result, fmt.Errorf("同名备份已存在")
		}
		if _, err := verifyLockedDatabaseBackup(ctx, path, input.Passphrase); err != nil {
			return result, err
		}
	}
	pool, lifetime, _, err := s.DatabaseSession(workspaceID, profileID, "main")
	if err != nil {
		return result, err
	}
	if lifetime != target.lifetime {
		return result, errors.New("数据库会话已经切换，请重新运行备份")
	}
	var version string
	if err := pool.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		return result, err
	}
	draft, err := makeDatabaseBackupDirectory(filepath.Dir(path), "."+filepath.Base(path)+".partial-"+job.ID+"-")
	if err != nil {
		return result, err
	}
	result.PartialPath, job.PartialPath = draft, draft
	name := databaseBackupPayloadName(DatabaseSQLite)
	// SQLite's online backup API requires a seekable database. Keep its
	// plaintext snapshot outside packed drafts, even on cancellation.
	snapshotDir := draft
	if input.packed() {
		snapshotDir, err = makeDatabaseBackupDirectory("", "termferry-sqlite-")
		if err != nil {
			return result, err
		}
		defer os.RemoveAll(snapshotDir)
	}
	filename := filepath.Join(snapshotDir, name)
	file, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return result, err
	}
	if err := file.Close(); err != nil {
		return result, err
	}
	emit("dumping", 0)
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	if err := copySQLiteOnline(ctx, pool, filename, emit); err != nil {
		return result, err
	}
	objects, err := listSQLiteBackupObjects(ctx, filename)
	if err != nil {
		return result, err
	}
	file, err = os.OpenFile(filename, os.O_RDWR, 0)
	if err != nil {
		return result, err
	}
	manifest := DatabaseBackupManifest{
		Note:    input.Note,
		Version: 1, Engine: DatabaseSQLite, ServerVersion: version, ToolVersion: "SQLite Online Backup API",
		Database: "main", Schema: "main", Snapshot: "sqlite-online", StartedAt: job.StartedAt,
		FinishedAt: time.Now().UTC(), Objects: objects,
	}
	var size int64
	if input.packed() {
		archive, err := newBackupArchiveWriter(draft, input, &manifest)
		if err != nil {
			file.Close()
			return result, err
		}
		emit("packing", 0)
		var copyErr error
		size, copyErr = io.Copy(archive, databaseBackupReader{ctx, file})
		if err := archive.finish(&manifest, size, errors.Join(copyErr, file.Close())); err != nil {
			return result, err
		}
	} else {
		hash := sha256.New()
		var copyErr error
		size, copyErr = io.Copy(hash, databaseBackupReader{ctx, file})
		if err := errors.Join(copyErr, file.Sync(), file.Close()); err != nil {
			return result, err
		}
		manifest.Files = []DatabaseBackupFile{{Name: name, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}}
		if err := writeDatabaseBackupJSON(filepath.Join(draft, databaseBackupManifestName), manifest); err != nil {
			return result, err
		}
	}
	emit("validating", size)
	if err := job.validateDatabaseBackupDraft(ctx, draft, manifest, input.Passphrase); err != nil {
		return result, err
	}
	emit("publishing", manifest.Files[0].Size)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	oldPath, err := publishDatabaseBackup(path, draft, existing)
	if oldPath != "" || err == nil {
		result.PartialPath, job.PartialPath = oldPath, oldPath
	}
	if err != nil {
		return result, err
	}
	result.Manifest = manifest
	emit("done", manifest.Files[0].Size)
	return result, nil
}

func copySQLiteOnline(ctx context.Context, pool *sql.DB, filename string, emit func(string, int64)) error {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var pageSize int64
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	return conn.Raw(func(raw any) (operationErr error) {
		driver, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return fmt.Errorf("SQLite 驱动不支持在线备份")
		}
		backup, err := driver.NewBackup(sqliteDatabaseURI(filename, "rw"))
		if err != nil {
			return err
		}
		defer func() { operationErr = errors.Join(operationErr, backup.Finish()) }()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			more, err := backup.Step(128)
			if err != nil {
				var sqliteErr *sqlite.Error
				if errors.As(err, &sqliteErr) && (sqliteErr.Code()&255 == 5 || sqliteErr.Code()&255 == 6) {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(50 * time.Millisecond):
						continue
					}
				}
				return err
			}
			if emit != nil {
				emit("dumping", int64(backup.PageCount()-backup.Remaining())*pageSize)
			}
			if !more {
				return nil
			}
		}
	})
}

func listSQLiteBackupObjects(ctx context.Context, filename string) ([]DatabaseBackupObject, error) {
	db, err := openSQLiteDatabase(filename)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&integrity); err != nil {
		return nil, err
	}
	if integrity != "ok" {
		return nil, fmt.Errorf("SQLite 备份完整性校验失败")
	}
	rows, err := db.QueryContext(ctx, "SELECT name, upper(type) FROM sqlite_schema WHERE substr(name,1,7)<>'sqlite_' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := []DatabaseBackupObject{}
	for rows.Next() {
		object := DatabaseBackupObject{Schema: "main"}
		if err := rows.Scan(&object.Name, &object.Kind); err != nil {
			return nil, err
		}
		objects = append(objects, object)
	}
	return objects, rows.Err()
}

func sqliteDatabaseSpace(ctx context.Context, pool *sql.DB, path string, result *DatabaseSpaceResult) error {
	main, err := os.Stat(path)
	if err != nil {
		return err
	}
	mainBytes, walBytes := main.Size(), int64(0)
	if wal, err := os.Stat(path + "-wal"); err == nil {
		walBytes = wal.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var pageSize, freePages int64
	if err := pool.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	if err := pool.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&freePages); err != nil {
		return err
	}
	freeBytes, total := pageSize*freePages, mainBytes+walBytes
	result.Database, result.Source, result.Basis = "main", "SQLite 文件大小与空闲页", "sqlite-files-v1"
	result.DatabaseBytes, result.VisibleTotalBytes = &total, &total
	result.FreeBytes, result.LogBytes = &freeBytes, &walBytes
	result.Objects = []DatabaseSpaceObject{
		{Schema: "main", Name: filepath.Base(path), Kind: "database", TotalBytes: &mainBytes, FreeBytes: &freeBytes},
		{Schema: "main", Name: filepath.Base(path) + "-wal", Kind: "wal", TotalBytes: &walBytes},
	}
	result.ObjectCount, result.VisibleCount = 2, 2
	return nil
}

// RestoreSQLiteBackup publishes a new file only after authenticating and
// checking the entire database. Never replace an open database or its WAL.
func (s *Service) RestoreSQLiteBackup(ctx context.Context, path, passphrase, expectedDigest, destination string) error {
	path, err := checkDatabaseBackupPath(path)
	if err != nil {
		return err
	}
	unlock, err := lockDatabaseBackupPath(path)
	if err != nil {
		return err
	}
	defer unlock()
	if !filepath.IsAbs(destination) || filepath.Ext(destination) != ".sqlite3" {
		return errors.New("请选择新的 .sqlite3 文件")
	}
	parent := filepath.Dir(destination)
	sourceInfo, err := os.Stat(path)
	if err != nil {
		return err
	}
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return err
	}
	if os.SameFile(sourceInfo, parentInfo) {
		return errors.New("请将数据库恢复到备份包之外")
	}
	dir, err := makeDatabaseBackupDirectory(parent, ".termferry-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	snapshot, err := os.CreateTemp(dir, "sqlite-")
	if err != nil {
		return err
	}
	manifest, stored, err := openDatabaseBackupDirectory(ctx, path, snapshot, passphrase)
	if stored != nil {
		stored.Close()
	}
	if err := errors.Join(err, snapshot.Sync(), snapshot.Close()); err != nil {
		return err
	}
	if manifest.Engine != DatabaseSQLite || manifest.Files[0].SHA256 != expectedDigest || passphrase != "" && manifest.Salt == "" {
		return errors.New("备份包已变化，请重新校验")
	}
	if _, err := listSQLiteBackupObjects(ctx, snapshot.Name()); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(destination + suffix); !errors.Is(err, os.ErrNotExist) {
			return errors.New("目标文件或日志已存在，请选择新文件")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(snapshot.Name(), destination)
}
