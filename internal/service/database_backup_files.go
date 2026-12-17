package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func makeDatabaseBackupDirectory(parent, pattern string) (string, error) {
	dir, err := os.MkdirTemp(parent, pattern)
	if err != nil {
		return "", err
	}
	if err := makeDatabaseBackupDirectoryPrivate(dir); err != nil {
		_ = os.Remove(dir)
		return "", fmt.Errorf("无法设置本地备份目录的私有权限: %w", err)
	}
	return dir, nil
}

const (
	databaseBackupManifestName = "manifest.json"
	databaseBackupManifestMax  = 8 << 20
)

type DatabaseBackupFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type DatabaseBackupObject struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Engine string `json:"engine,omitempty"`
}

type DatabaseBackupManifest struct {
	CompressionLevel int                    `json:"compressionLevel,omitempty"`
	Salt             string                 `json:"salt,omitempty"`
	PlainSize        int64                  `json:"plainSize,omitempty"`
	Seal             string                 `json:"seal,omitempty"`
	Note             string                 `json:"note,omitempty"`
	Version          int                    `json:"version"`
	Engine           string                 `json:"engine"`
	ServerVersion    string                 `json:"serverVersion"`
	ToolVersion      string                 `json:"toolVersion"`
	Database         string                 `json:"database"`
	Schema           string                 `json:"schema"`
	Tables           []string               `json:"tables"`
	StructureOnly    bool                   `json:"structureOnly"`
	Snapshot         string                 `json:"snapshot"`
	Charset          string                 `json:"charset"`
	Collation        string                 `json:"collation"`
	Timezone         string                 `json:"timezone"`
	StartedAt        time.Time              `json:"startedAt"`
	FinishedAt       time.Time              `json:"finishedAt"`
	Objects          []DatabaseBackupObject `json:"objects"`
	Warnings         []string               `json:"warnings"`
	Extensions       []string               `json:"extensions"`
	DorisTable       *DorisTable            `json:"dorisTable,omitempty"`
	DorisRows        int64                  `json:"dorisRows,omitempty"`
	DorisRowDigest   string                 `json:"dorisRowDigest,omitempty"`
	Files            []DatabaseBackupFile   `json:"files"`
}

type DatabaseBackupJob struct {
	preset         *databaseBackupPresetRecord
	PresetID       string                   `json:"presetId,omitempty"`
	ArchiveScope   string                   `json:"archiveScope,omitempty"`
	Archive        *DatabaseArchiveIdentity `json:"archive,omitempty"`
	Retention      *DatabaseRetentionReport `json:"retention,omitempty"`
	CleanupState   string                   `json:"cleanupState,omitempty"`
	CleanupBy      string                   `json:"cleanupBy,omitempty"`
	CleanupAt      string                   `json:"cleanupAt,omitempty"`
	PresetName     string                   `json:"presetName,omitempty"`
	ScheduledAt    string                   `json:"scheduledAt,omitempty"`
	ScheduleReason string                   `json:"scheduleReason,omitempty"`
	SessionMode    string                   `json:"sessionMode,omitempty"`
	Note           string                   `json:"note,omitempty"`
	ID             string                   `json:"id"`
	Kind           string                   `json:"kind"`
	Status         string                   `json:"status"`
	Stage          string                   `json:"stage"`
	Path           string                   `json:"path"`
	PartialPath    string                   `json:"partialPath"`
	Database       string                   `json:"database"`
	Engine         string                   `json:"engine"`
	ProfileID      string                   `json:"profileId"`
	StartedAt      time.Time                `json:"startedAt"`
	FinishedAt     time.Time                `json:"finishedAt"`
	Bytes          int64                    `json:"bytes"`
	Error          string                   `json:"error"`
}

func databaseBackupPayloadName(engine string) string {
	if engine == DatabaseMySQL {
		return "database.sql"
	}
	if engine == DatabaseDoris {
		return "table.ndjson"
	}
	if engine == DatabaseSQLite {
		return "database.sqlite3"
	}
	return "database.dump"
}

func checkDatabaseBackupPath(path string) (string, error) {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".tfbackup") {
		return "", fmt.Errorf("请选择本机 .tfbackup 目录的绝对路径")
	}
	return filepath.Clean(path), nil
}

func readDatabaseBackupFile(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("备份缺少常规文件 %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	current, err := file.Stat()
	if err != nil || !os.SameFile(info, current) {
		file.Close()
		return nil, fmt.Errorf("备份文件读取时发生变化")
	}
	return file, nil
}

func openDatabaseBackup(ctx context.Context, path string, copyTo io.Writer) (DatabaseBackupManifest, *os.File, error) {
	var manifest DatabaseBackupManifest
	path, err := checkDatabaseBackupPath(path)
	if err != nil {
		return manifest, nil, err
	}
	return openDatabaseBackupDirectory(ctx, path, copyTo, "")
}

func openDatabaseBackupDirectory(ctx context.Context, path string, copyTo io.Writer, passphrase string) (DatabaseBackupManifest, *os.File, error) {
	var manifest DatabaseBackupManifest
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return manifest, nil, fmt.Errorf("找不到 .tfbackup 备份目录")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return manifest, nil, err
	}
	defer root.Close()
	return openDatabaseBackupRoot(ctx, root, copyTo, passphrase)
}

func openDatabaseBackupRoot(ctx context.Context, root *os.Root, copyTo io.Writer, passphrase string) (DatabaseBackupManifest, *os.File, error) {
	var manifest DatabaseBackupManifest
	manifestFile, err := readDatabaseBackupFile(root, databaseBackupManifestName)
	if err != nil {
		return manifest, nil, err
	}
	// Allow for the base64 GCM envelope while retaining the decoded size cap.
	const maxEnvelope = (databaseBackupManifestMax+16+2)/3*4 + 256
	raw, err := io.ReadAll(io.LimitReader(manifestFile, maxEnvelope+1))
	_ = manifestFile.Close()
	if err != nil || len(raw) > maxEnvelope {
		return manifest, nil, errors.New("备份清单无效或版本不兼容")
	}
	manifest, aead, err := readBackupManifest(ctx, raw, passphrase)
	if err != nil {
		return DatabaseBackupManifest{}, nil, err
	}
	if (manifest.Engine != DatabaseMySQL && manifest.Engine != DatabasePostgres && manifest.Engine != DatabaseDoris && manifest.Engine != DatabaseSQLite) || len(manifest.Files) != 1 ||
		manifest.Files[0].Name != databaseBackupPayloadName(manifest.Engine) {
		return DatabaseBackupManifest{}, nil, fmt.Errorf("备份清单无效或版本不兼容")
	}
	record := manifest.Files[0]
	payload, err := readDatabaseBackupFile(root, record.Name)
	if err != nil {
		return manifest, nil, err
	}
	defer func() {
		if payload != nil {
			_ = payload.Close()
		}
	}()
	stat, err := payload.Stat()
	if err != nil || stat.Size() != record.Size {
		return manifest, nil, errors.New("备份文件大小不符")
	}
	if err := ctx.Err(); err != nil {
		return manifest, nil, err
	}
	hash := sha256.New()
	stream, err := manifest.decodeArchive(io.TeeReader(databaseBackupReader{ctx, payload}, hash), aead)
	if err != nil {
		return manifest, nil, err
	}
	if closer, ok := stream.(io.Closer); ok {
		defer closer.Close()
	}
	size := record.Size
	if manifest.Version >= 2 {
		size = manifest.PlainSize
	}
	decoded := bufio.NewReader(databaseBackupReader{ctx, stream})
	magic, err := decoded.Peek(128)
	if err != nil && !errors.Is(err, io.EOF) {
		return manifest, nil, err
	}
	if manifest.Engine == DatabasePostgres && !bytes.HasPrefix(magic, []byte("PGDMP")) ||
		manifest.Engine == DatabaseMySQL && !bytes.HasPrefix(magic, []byte("-- MySQL dump")) ||
		manifest.Engine == DatabaseSQLite && !bytes.HasPrefix(magic, []byte("SQLite format 3\x00")) {
		return manifest, nil, fmt.Errorf("备份文件格式与清单不一致")
	}
	if manifest.Engine == DatabaseDoris && (manifest.DorisTable == nil || manifest.DorisRows < 0 ||
		manifest.DorisRows > 0 && !bytes.HasPrefix(magic, []byte("{"))) {
		return manifest, nil, fmt.Errorf("Doris 备份缺少有效的表定义或数据")
	}
	if copyTo == nil {
		copyTo = io.Discard
	}
	// A corrupt length must not cause unbounded expansion to a restore snapshot.
	nread, err := io.Copy(copyTo, io.LimitReader(decoded, size))
	if err != nil {
		return manifest, nil, err
	}
	_, err = decoded.ReadByte()
	if err != nil && err != io.EOF {
		return manifest, nil, err
	}
	if err != io.EOF || nread != size || hex.EncodeToString(hash.Sum(nil)) != record.SHA256 {
		return manifest, nil, errors.New("备份大小或 SHA-256 摘要校验失败")
	}
	if _, err := payload.Seek(0, io.SeekStart); err != nil {
		return manifest, nil, err
	}
	verified := payload
	payload = nil
	return manifest, verified, nil
}

func (job *DatabaseBackupJob) validateDatabaseBackupDraft(ctx context.Context, path string, expected DatabaseBackupManifest, passphrase string) error {
	manifest, payload, err := openDatabaseBackupDirectory(ctx, path, nil, passphrase)
	if payload != nil {
		_ = payload.Close()
	}
	if err != nil {
		return err
	}
	if manifest.Files[0] != expected.Files[0] || manifest.Engine != expected.Engine || manifest.Version != expected.Version || manifest.Seal != expected.Seal {
		return fmt.Errorf("备份清单在发布前发生变化")
	}
	if job.preset != nil {
		if databaseSyncFingerprint(manifest) != databaseSyncFingerprint(expected) {
			return errors.New("备份清单在发布前发生变化")
		}
		job.Archive, err = identifyBackupDraft(path, expected)
		if err != nil {
			return err
		}
	}
	return nil
}

type databaseBackupReader struct {
	ctx context.Context
	io.Reader
}

func (reader databaseBackupReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.Reader.Read(buffer)
}

func (s *Service) VerifyDatabaseBackup(ctx context.Context, path string) (DatabaseBackupManifest, error) {
	return s.VerifyDatabaseBackupWithPassphrase(ctx, path, "")
}

func (s *Service) VerifyDatabaseBackupWithPassphrase(ctx context.Context, path, passphrase string) (DatabaseBackupManifest, error) {
	unlock, err := lockDatabaseBackupPath(path)
	if err != nil {
		return DatabaseBackupManifest{}, err
	}
	defer unlock()
	manifest, err := verifyLockedDatabaseBackup(ctx, path, passphrase)
	if err != nil {
		return DatabaseBackupManifest{}, err
	}
	if passphrase != "" && manifest.Salt == "" {
		return DatabaseBackupManifest{}, errBackupAuthentication
	}
	return manifest, nil
}

func verifyLockedDatabaseBackup(ctx context.Context, path, passphrase string) (DatabaseBackupManifest, error) {
	path, err := checkDatabaseBackupPath(path)
	if err != nil {
		return DatabaseBackupManifest{}, err
	}
	manifest, file, err := openDatabaseBackupDirectory(ctx, path, nil, passphrase)
	if file != nil {
		_ = file.Close()
	}
	return manifest, err
}

func writeDatabaseBackupJSON(path string, value any) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".termferry-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		_ = file.Close()
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Keep enough allocated blocks for an atomic history replacement when the
// archive and the application data share a volume. Truncate alone is sparse.
func (s *Service) backupHistoryReserve() string {
	return filepath.Join(s.dataDir, "database-backup-jobs", ".schedule-reserve")
}

func (s *Service) reserveBackupHistory() {
	path := s.backupHistoryReserve()
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	_, err = file.Write(make([]byte, 128<<10))
	if errors.Join(err, file.Sync(), file.Close()) != nil {
		_ = os.Remove(path)
	}
}

func (s *Service) saveDatabaseBackupJob(job DatabaseBackupJob) error {
	dir := filepath.Join(s.dataDir, "database-backup-jobs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, job.ID+".json")
	err := writeDatabaseBackupJSON(path, job)
	if job.ScheduledAt != "" && job.Status != "running" && backupDiskFull(err) {
		_ = os.Remove(s.backupHistoryReserve())
		err = writeDatabaseBackupJSON(path, job)
	}
	return err
}

func (s *Service) ListDatabaseBackupJobs() ([]DatabaseBackupJob, error) {
	dir := filepath.Join(s.dataDir, "database-backup-jobs")
	jobs := []DatabaseBackupJob{}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return jobs, nil
	}
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if !file.Type().IsRegular() || strings.HasPrefix(file.Name(), ".") || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		if info.Size() > 64<<10 {
			return nil, fmt.Errorf("备份记录超出大小限制")
		}
		raw, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		var job DatabaseBackupJob
		if err := json.Unmarshal(raw, &job); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].StartedAt.After(jobs[j].StartedAt) })
	return jobs, nil
}
