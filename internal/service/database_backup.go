package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type DatabaseBackupInput struct {
	CompressionLevel int `json:"compressionLevel,omitempty"`
	// Only supplied by the interactive encrypted backup binding. Never serialize in presets.
	Passphrase            string `json:"-"`
	Note                  string `json:"note,omitempty"`
	preset                *databaseBackupPresetRecord
	scheduledJob          *DatabaseBackupJob
	scheduledSession      *[32]byte
	Path                  string   `json:"path"`
	Database              string   `json:"database"`
	Schema                string   `json:"schema"`
	ToolPath              string   `json:"toolPath"`
	Tables                []string `json:"tables"`
	StructureOnly         bool     `json:"structureOnly"`
	Overwrite             bool     `json:"overwrite"`
	AllowNonTransactional bool     `json:"allowNonTransactional"`
}

type DatabaseBackupProgress struct {
	Stage string `json:"stage"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

type DatabaseBackupResult struct {
	Path        string                 `json:"path"`
	PartialPath string                 `json:"partialPath"`
	Manifest    DatabaseBackupManifest `json:"manifest"`
}

type DatabaseRestoreSelection struct {
	SHA256 string                 `json:"sha256"`
	Tables []DatabaseBackupObject `json:"tables"`
}

type DatabaseRestoreInput struct {
	Selection    *DatabaseRestoreSelection `json:"selection,omitempty"`
	Passphrase   string                    `json:"passphrase,omitempty"`
	PreviewToken string                    `json:"previewToken,omitempty"`
	Path         string                    `json:"path"`
	Database     string                    `json:"database"`
	ToolPath     string                    `json:"toolPath"`
}

// Wails decodes the passphrase from the request. Keep it out of any
// subsequent JSON serialization, including preview signatures and logs.
func (input DatabaseRestoreInput) MarshalJSON() ([]byte, error) {
	type restoreInput DatabaseRestoreInput
	input.Passphrase = ""
	return json.Marshal(restoreInput(input))
}

type DatabaseRestorePreview struct {
	PreviewToken  string                 `json:"previewToken"`
	Manifest      DatabaseBackupManifest `json:"manifest"`
	Database      string                 `json:"database"`
	ServerVersion string                 `json:"serverVersion"`
	ToolVersion   string                 `json:"toolVersion"`
	Ready         bool                   `json:"ready"`
	Warnings      []string               `json:"warnings"`
	Objects       []DatabaseBackupObject `json:"objects"`
}

type DatabaseRestoreResult struct {
	ApplyStatus string                 `json:"applyStatus,omitempty"`
	Recovery    string                 `json:"recovery,omitempty"`
	Manifest    DatabaseBackupManifest `json:"manifest"`
	Database    string                 `json:"database"`
	Objects     []DatabaseBackupObject `json:"objects"`
	Verified    bool                   `json:"verified"`
	Warnings    []string               `json:"warnings"`
}

type databaseBackupWriter struct {
	io.Writer
	ctx      context.Context
	progress func(int64)
	bytes    int64
	writeErr error
}

func (writer *databaseBackupWriter) Write(data []byte) (int, error) {
	if err := writer.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := writer.Writer.Write(data)
	if err != nil && writer.writeErr == nil {
		writer.writeErr = err
	}
	writer.bytes += int64(n)
	writer.progress(writer.bytes)
	return n, err
}

func withDatabaseLifetime(ctx, lifetime context.Context) (context.Context, func()) {
	next, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		cancel()
	}
	return next, func() {
		stop()
		cancel()
	}
}

func backupDiskFull(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return errors.Is(err, syscall.ENOSPC) || strings.Contains(msg, "database or disk is full") ||
		strings.Contains(msg, "sqlite_full") || strings.Contains(msg, "not enough space on the disk")
}

func (s *Service) completeDatabaseBackupJob(job *DatabaseBackupJob, ctx context.Context, operationErr *error) {
	job.FinishedAt = time.Now().UTC()
	switch {
	case *operationErr == nil && job.Kind == "restore":
		job.Status = "restore-verified"
		job.Stage = "done"
	case *operationErr == nil:
		job.Status = "succeeded"
		job.Stage = "done"
	case errors.Is(*operationErr, context.Canceled) || ctx.Err() != nil:
		job.Status = "canceled"
		job.Error = (*operationErr).Error()
	default:
		job.Status = "failed"
		job.Error = (*operationErr).Error()
	}
	if job.ScheduledAt != "" && job.Status == "failed" {
		if backupDiskFull(*operationErr) {
			job.Error = "本机备份磁盘空间不足，请释放空间或更换备份目录后重试。" + job.Error
		}
	}
	// Hold the path until the final report is durable, so another sweep
	// cannot retire this job between the two writes.
	clean := job.Status == "succeeded" && job.preset != nil && job.preset.RetentionMode != ""
	if clean {
		unlock, err := lockDatabaseBackupPath(job.Path)
		if err != nil {
			clean = false
			job.Retention = &DatabaseRetentionReport{Mode: job.preset.RetentionMode, Value: job.preset.RetentionValue, Error: err.Error()}
		} else {
			defer unlock()
		}
	}
	if err := s.saveDatabaseBackupJob(*job); err != nil {
		*operationErr = errors.Join(*operationErr, fmt.Errorf("无法保存数据库备份任务记录: %w", err))
		return
	}
	if clean {
		// Retention is a separate outcome. Never mark a valid backup as failed
		// when a stale policy, a cancelled sweep or a filesystem error stops it.
		report, err := s.sweepDatabaseBackups(ctx, *job.preset, job, time.Now())
		job.Retention = &report
		if err != nil {
			report.Error = err.Error()
		}
		if err := s.saveDatabaseBackupJob(*job); err != nil {
			*operationErr = fmt.Errorf("无法保存清理记录: %w", err)
		}
	}
}

func (input DatabaseBackupInput) backupJob(profileID, engine, database string) DatabaseBackupJob {
	var job DatabaseBackupJob
	if input.scheduledJob != nil {
		job = *input.scheduledJob
	} else {
		job = DatabaseBackupJob{
			ID: uuid.NewString(), Kind: "backup", Status: "running", Stage: "preflight",
			Path: input.Path, Note: input.Note, Engine: engine, ProfileID: profileID, StartedAt: time.Now().UTC(),
		}
	}
	if input.Passphrase != "" {
		job.Note = ""
	}
	job.Database = database
	if p := input.preset; p != nil {
		job.preset = p
		job.PresetID, job.PresetName, job.ArchiveScope = p.ID, p.Name, p.archiveScope()
	}
	return job
}

func (s *Service) CreateDatabaseBackup(ctx context.Context, workspaceID, profileID string, input DatabaseBackupInput, progress func(DatabaseBackupProgress)) (result DatabaseBackupResult, operationErr error) {
	if err := input.validateArchiveOptions(); err != nil {
		return result, err
	}
	path, err := checkDatabaseBackupPath(input.Path)
	if err != nil {
		return result, err
	}
	result.Path = path
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return result, err
	}
	if input.scheduledSession != nil && *input.scheduledSession != target.restoreKey {
		return result, errors.New("数据库会话已经切换，请重新运行备份")
	}
	if input.preset != nil && !input.preset.matchesBackupTarget(target) {
		return result, errors.New("备份连接或 SSH 主机已变化，请核对备份配置")
	}
	if len(input.Note) > 4096 {
		return result, fmt.Errorf("备份备注不能超过 4096 字节")
	}
	if target.profile.Engine == DatabaseDoris {
		return s.createDorisLocalBackup(ctx, workspaceID, profileID, target, input, progress)
	}
	if target.profile.Engine == DatabaseSQLite {
		return s.createSQLiteLocalBackup(ctx, workspaceID, profileID, target, input, progress)
	}
	if target.profile.Engine != DatabaseMySQL && target.profile.Engine != DatabasePostgres {
		return result, fmt.Errorf("此数据库引擎未开放备份")
	}
	if input.Database != "" {
		target.profile.Database = input.Database
	}
	if target.profile.Database == "" || strings.ContainsRune(target.profile.Database, 0) {
		return result, fmt.Errorf("请选择要备份的数据库")
	}
	ctx, cancel := withDatabaseLifetime(ctx, target.lifetime)
	defer cancel()
	job := input.backupJob(profileID, target.profile.Engine, target.profile.Database)
	job.Path = path
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	defer s.completeDatabaseBackupJob(&job, ctx, &operationErr)

	emit := func(stage string, bytes int64) {
		job.Stage, job.Bytes = stage, bytes
		if progress != nil {
			progress(DatabaseBackupProgress{Stage: stage, Path: result.Path, Bytes: bytes})
		}
	}
	emit("preflight", 0)
	lock, err := lockDatabaseBackupPath(path)
	if err != nil {
		return result, err
	}
	defer lock()
	existing, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if existing != nil {
		if !input.Overwrite {
			return result, fmt.Errorf("同名备份已存在")
		}
		if _, err := verifyLockedDatabaseBackup(ctx, path, input.Passphrase); err != nil {
			return result, fmt.Errorf("同名目录不是可验证的 TermFerry 备份: %w", err)
		}
	}
	pool, err := s.newDatabasePool(target.lifetime, workspaceID, target.workspace, target.profile, target.password)
	if err != nil {
		return result, err
	}
	defer pool.Close()
	info, err := queryDatabaseConnectionInfo(ctx, pool, target.profile)
	if err != nil {
		return result, err
	}
	manifest := DatabaseBackupManifest{
		Note:    input.Note,
		Version: 1, Database: info.Database, Engine: info.Engine, ServerVersion: info.Version, StartedAt: job.StartedAt,
		Schema: input.Schema, Tables: slices.Clone(input.Tables), StructureOnly: input.StructureOnly,
	}
	toolName := "pg_dump"
	if manifest.Engine == DatabaseMySQL {
		toolName = "mysqldump"
	}
	tool, err := resolveDatabaseNativeTool(ctx, manifest.Engine, toolName, input.ToolPath)
	if err != nil {
		return result, err
	}
	if err := validateBackupToolVersion(manifest.Engine, manifest.ServerVersion, tool); err != nil {
		return result, err
	}
	manifest.ToolVersion = tool.version
	if err := readDatabaseBackupMetadata(ctx, pool, &manifest, input.AllowNonTransactional); err != nil {
		return result, err
	}
	args := databaseDumpArgs(manifest, input.AllowNonTransactional)
	if manifest.Engine == DatabasePostgres && input.CompressionLevel != 0 {
		// Avoid double compression of custom-format dumps.
		args = append(args, "--compress=0")
	}
	draft, err := makeDatabaseBackupDirectory(filepath.Dir(path), "."+filepath.Base(path)+".partial-"+job.ID+"-")
	if err != nil {
		return result, err
	}
	result.PartialPath, job.PartialPath = draft, draft
	emit("dumping", 0)
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	archive, err := newBackupArchiveWriter(draft, input, &manifest)
	if err != nil {
		return result, err
	}
	lastUpdate := time.Time{}
	output := databaseBackupWriter{Writer: archive, ctx: ctx, progress: func(bytes int64) {
		job.Bytes = bytes
		if time.Since(lastUpdate) >= 200*time.Millisecond {
			emit("dumping", bytes)
			lastUpdate = time.Now()
		}
	}}
	dumpErr := s.runDatabaseNativeTool(ctx, workspaceID, target, tool, args, nil, &output)
	// A failed local write can stop the subprocess with SIGPIPE. Prefer the
	// filesystem error when exec reports the resulting child exit instead.
	if output.writeErr != nil {
		dumpErr = output.writeErr
	}
	manifest.FinishedAt = time.Now().UTC()
	if err := archive.finish(&manifest, output.bytes, dumpErr); err != nil {
		return result, fmt.Errorf("备份写入失败，部分产物位于 %s: %w", draft, err)
	}
	emit("validating", output.bytes)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := job.validateDatabaseBackupDraft(ctx, draft, manifest, input.Passphrase); err != nil {
		return result, err
	}
	emit("publishing", manifest.Files[0].Size)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	recoveryPath, err := publishDatabaseBackup(path, draft, existing)
	if err != nil {
		if recoveryPath != "" {
			job.PartialPath = recoveryPath
		}
		return result, err
	}
	job.PartialPath, result.PartialPath = recoveryPath, recoveryPath
	result.Manifest = manifest
	emit("done", manifest.Files[0].Size)
	return result, nil
}

var databaseBackupPaths sync.Map

func lockDatabaseBackupPath(path string) (func(), error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	path = filepath.Join(parent, filepath.Base(path))
	if _, used := databaseBackupPaths.LoadOrStore(path, true); used {
		return nil, fmt.Errorf("备份路径已有运行中的任务")
	}
	// Lock the manifest too so a second instance or a case alias cannot
	// retire a package being verified, restored, opened or replaced.
	name := filepath.Join(path, databaseBackupManifestName)
	info, err := os.Lstat(name)
	var file *os.File
	if err == nil {
		if !info.Mode().IsRegular() {
			err = errors.New("备份清单不是常规文件")
		} else {
			file, err = os.Open(name)
		}
	}
	if err == nil {
		err = lockBackupManifest(file)
		if err != nil {
			file.Close()
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		databaseBackupPaths.Delete(path)
		return nil, fmt.Errorf("无法独占备份包: %w", err)
	}
	return sync.OnceFunc(func() {
		if file != nil {
			file.Close()
		}
		databaseBackupPaths.Delete(path)
	}), nil
}

func publishDatabaseBackup(path, draft string, existing os.FileInfo) (string, error) {
	actual, err := os.Lstat(path)
	if existing == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("同名备份已存在")
		}
		return "", os.Rename(draft, path)
	}
	if err != nil || !os.SameFile(existing, actual) {
		return "", fmt.Errorf("目标备份在处理时已更改")
	}
	old := draft + ".previous"
	if err := os.Rename(path, old); err != nil {
		return "", err
	}
	if err := os.Rename(draft, path); err != nil {
		restore := os.Rename(old, path)
		if restore != nil {
			return old, errors.Join(err, fmt.Errorf("原备份可在 %s 恢复: %w", old, restore))
		}
		return "", err
	}
	if err := os.RemoveAll(old); err != nil {
		// The replacement is complete, and the older copy is still recoverable.
		return old, nil
	}
	return "", nil
}

func databaseDumpArgs(manifest DatabaseBackupManifest, allowNonTransactional bool) []string {
	if manifest.Engine == DatabaseMySQL {
		args := []string{"--quick", "--hex-blob", "--set-gtid-purged=OFF", "--no-tablespaces", "--column-statistics=0", "--skip-add-drop-table"}
		if allowNonTransactional && manifest.Snapshot == "global-read-lock" {
			args = append(args, "--lock-all-tables")
		} else {
			args = append(args, "--single-transaction", "--skip-lock-tables")
		}
		if manifest.StructureOnly {
			args = append(args, "--no-data")
		}
		if len(manifest.Tables) == 0 {
			args = append(args, "--routines", "--events")
		}
		args = append(args, "--", manifest.Database)
		return append(args, manifest.Tables...)
	}
	args := []string{"--format=custom", "--no-password", "--lock-wait-timeout=10000"}
	if manifest.StructureOnly {
		args = append(args, "--schema-only")
	}
	if len(manifest.Tables) == 0 && manifest.Schema != "" && manifest.Schema != "*" {
		args = append(args, "--strict-names", "--schema="+databasePGPattern(manifest.Schema))
	}
	if len(manifest.Tables) != 0 {
		args = append(args, "--strict-names")
		for _, table := range manifest.Tables {
			args = append(args, "--table="+databasePGPattern(manifest.Schema)+"."+databasePGPattern(table))
		}
	}
	return args
}

func databasePGPattern(value string) string {
	return "\"" + strings.ReplaceAll(value, "\"", "\"\"") + "\""
}

func readDatabaseBackupMetadata(ctx context.Context, pool *sql.DB, manifest *DatabaseBackupManifest, allowNonTransactional bool) error {
	if strings.ContainsRune(manifest.Schema, 0) {
		return fmt.Errorf("备份 Schema 名称无效")
	}
	seen := map[string]bool{}
	for _, table := range manifest.Tables {
		if table == "" || strings.ContainsRune(table, 0) || seen[table] {
			return fmt.Errorf("备份表名无效或重复")
		}
		seen[table] = true
	}
	if manifest.Engine == DatabasePostgres {
		if len(manifest.Tables) != 0 && (manifest.Schema == "" || manifest.Schema == "*") {
			manifest.Schema = "public"
		}
		if err := pool.QueryRowContext(ctx, "SELECT current_setting('server_encoding'), datcollate, current_setting('TimeZone') FROM pg_database WHERE datname=current_database()").Scan(&manifest.Charset, &manifest.Collation, &manifest.Timezone); err != nil {
			return err
		}
		manifest.Snapshot = "transaction"
		rows, err := pool.QueryContext(ctx, "SELECT extname FROM pg_extension WHERE extname <> 'plpgsql' ORDER BY extname")
		if err != nil {
			return err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return err
			}
			manifest.Extensions = append(manifest.Extensions, name)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		manifest.Warnings = append(manifest.Warnings, "恢复采用目标账号所有权和授权，目标实例须具备归档对象依赖的扩展。")
	} else {
		if manifest.Schema != "" && manifest.Schema != manifest.Database {
			return fmt.Errorf("请使用 MySQL 数据库名作为 Schema")
		}
		manifest.Schema = manifest.Database
		if err := pool.QueryRowContext(ctx, "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, @@session.time_zone FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=DATABASE()").Scan(&manifest.Charset, &manifest.Collation, &manifest.Timezone); err != nil {
			return err
		}
		manifest.Snapshot = "single-transaction"
		manifest.Warnings = append(manifest.Warnings, "备份期间应避免结构变更。恢复视图、触发器、过程或事件可能需要原定义者权限。")
	}
	objects, err := readDatabaseBackupObjects(ctx, pool, manifest.Engine, manifest.Schema)
	if err != nil {
		return err
	}
	manifest.Objects = make([]DatabaseBackupObject, 0, len(objects))
	for _, object := range objects {
		if len(seen) != 0 && !seen[object.Name] {
			continue
		}
		if object.Kind == "TABLE" && manifest.Engine == DatabaseMySQL && object.Engine != "InnoDB" && !manifest.StructureOnly {
			if !allowNonTransactional {
				return fmt.Errorf("表 %s 使用非事务引擎 %s，请明确允许使用全局读锁后再备份", object.Name, object.Engine)
			}
			manifest.Snapshot = "global-read-lock"
		}
		manifest.Objects = append(manifest.Objects, object)
	}
	for _, table := range manifest.Tables {
		if !slices.ContainsFunc(manifest.Objects, func(object DatabaseBackupObject) bool { return object.Name == table }) {
			return fmt.Errorf("找不到可备份的对象 %s", table)
		}
	}
	if manifest.StructureOnly {
		manifest.Snapshot = "schema-only"
	}
	if manifest.Snapshot == "global-read-lock" {
		manifest.Warnings = append(manifest.Warnings, "一致性模式需要全局读锁和 RELOAD 权限，可能阻塞并发写入。")
	}
	if len(manifest.Tables) != 0 || manifest.Engine == DatabasePostgres && manifest.Schema != "" && manifest.Schema != "*" {
		manifest.Warnings = append(manifest.Warnings, "部分备份需要目标具备所选对象依赖的 Schema、扩展及其他对象。")
	}
	return nil
}

func readDatabaseBackupObjects(ctx context.Context, pool *sql.DB, engine, schema string) ([]DatabaseBackupObject, error) {
	query := "SELECT table_schema, table_name, CASE WHEN table_type='BASE TABLE' THEN 'TABLE' ELSE table_type END, COALESCE(engine,'') FROM information_schema.tables WHERE table_schema=DATABASE() ORDER BY table_name"
	var args []any
	if engine == DatabasePostgres {
		query = `SELECT n.nspname,c.relname,CASE c.relkind WHEN 'r' THEN 'TABLE' WHEN 'p' THEN 'TABLE' WHEN 'S' THEN 'SEQUENCE' WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'f' THEN 'FOREIGN TABLE' END,''
			FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
			WHERE c.relkind IN ('r','p','S','v','m','f') AND n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema'
			AND ($1='' OR $1='*' OR n.nspname=$1) ORDER BY n.nspname,c.relname`
		args = []any{schema}
	}
	rows, err := pool.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DatabaseBackupObject{}
	for rows.Next() {
		var object DatabaseBackupObject
		if err := rows.Scan(&object.Schema, &object.Name, &object.Kind, &object.Engine); err != nil {
			return nil, err
		}
		result = append(result, object)
	}
	return result, rows.Err()
}
