package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

type dorisBackupDigest struct {
	sum   [sha256.Size]byte
	count int64
}

func (d *dorisBackupDigest) add(data []byte) {
	row := sha256.Sum256(data)
	var carry uint
	for i := len(row) - 1; i >= 0; i-- {
		value := uint(row[i]) + uint(d.sum[i]) + carry
		d.sum[i], carry = byte(value), value>>8
	}
	d.count++
}

func (d *dorisBackupDigest) hex() string { return hex.EncodeToString(d.sum[:]) }

func (s *Service) createDorisLocalBackup(ctx context.Context, workspaceID, profileID string, target databaseBackupTarget, input DatabaseBackupInput, progress func(DatabaseBackupProgress)) (result DatabaseBackupResult, operationErr error) {
	path, err := checkDatabaseBackupPath(input.Path)
	if err != nil {
		return result, err
	}
	database := input.Database
	if database == "" {
		database = target.profile.Database
	}
	if len(input.Tables) != 1 || !dorisObjectName(database) || input.Schema != "" && input.Schema != database {
		return result, fmt.Errorf("Doris 本地备份需要指定数据库和一张表")
	}
	result.Path = path
	ctx, cancel := withDatabaseLifetime(ctx, target.lifetime)
	defer cancel()
	job := input.backupJob(profileID, DatabaseDoris, database)
	job.Path = path
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	defer s.completeDatabaseBackupJob(&job, ctx, &operationErr)
	emit := func(stage string, n int64) {
		job.Stage, job.Bytes = stage, n
		if progress != nil {
			progress(DatabaseBackupProgress{Stage: stage, Path: path, Bytes: n})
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
			return result, fmt.Errorf("同名目录不是可验证的 TermFerry 备份: %w", err)
		}
	}
	tableName := input.Tables[0]
	meta, err := s.GetDorisTable(ctx, workspaceID, profileID, database, tableName)
	if err != nil {
		return result, err
	}
	pool, lifetime, _, err := s.DatabaseSession(workspaceID, profileID, database)
	if err != nil {
		return result, err
	}
	if lifetime != target.lifetime {
		return result, errors.New("数据库会话已经切换，请重新运行备份")
	}
	manifest := DatabaseBackupManifest{
		Note:    input.Note,
		Version: 1, Engine: DatabaseDoris, ServerVersion: meta.Version, ToolVersion: "TermFerry Doris SQL",
		Database: database, Schema: database, Tables: []string{tableName}, StructureOnly: input.StructureOnly,
		Snapshot: "single-select", Charset: "UTF-8", StartedAt: job.StartedAt, DorisTable: &meta,
		Objects:  []DatabaseBackupObject{{Schema: database, Name: tableName, Kind: "TABLE", Engine: "OLAP"}},
		Warnings: []string{"Doris 数据通过单表查询读取。备份期间应避免改动表结构及分区。"},
	}
	if input.StructureOnly {
		manifest.Snapshot = "schema-only"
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
	out := databaseBackupWriter{Writer: archive, ctx: ctx, progress: func(n int64) {
		job.Bytes = n
		if time.Since(lastUpdate) > 200*time.Millisecond {
			emit("dumping", n)
			lastUpdate = time.Now()
		}
	}}
	var digest dorisBackupDigest
	var readErr error
	if !input.StructureOnly {
		readErr = streamDorisBackupRows(ctx, pool, meta, func(row []byte) error {
			digest.add(row)
			_, err := out.Write(append(row, '\n'))
			return err
		})
	}
	manifest.FinishedAt, manifest.DorisRows, manifest.DorisRowDigest = time.Now().UTC(), digest.count, digest.hex()
	if err := archive.finish(&manifest, out.bytes, readErr); err != nil {
		return result, fmt.Errorf("Doris 备份未完成，部分产物位于 %s: %w", draft, err)
	}
	latest, err := s.GetDorisTable(ctx, workspaceID, profileID, database, tableName)
	if err != nil {
		return result, err
	}
	if latest.DDL != meta.DDL {
		return result, fmt.Errorf("Doris 表结构在备份期间发生变化")
	}
	emit("validating", out.bytes)
	if err := job.validateDatabaseBackupDraft(ctx, draft, manifest, input.Passphrase); err != nil {
		return result, err
	}
	emit("publishing", manifest.Files[0].Size)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	recoverPath, err := publishDatabaseBackup(path, draft, existing)
	if recoverPath != "" {
		result.PartialPath, job.PartialPath = recoverPath, recoverPath
	}
	if err != nil {
		return result, err
	}
	result.PartialPath, job.PartialPath, result.Manifest = recoverPath, recoverPath, manifest
	emit("done", manifest.Files[0].Size)
	return result, nil
}

func streamDorisBackupRows(ctx context.Context, pool *sql.DB, table DorisTable, visit func([]byte) error) error {
	names := make([]string, len(table.Columns))
	dest := make([]any, len(table.Columns))
	values := make([]any, len(table.Columns))
	for i := range table.Columns {
		names[i] = quoteDatabaseIdentifier(DatabaseMySQL, table.Columns[i].Name)
		dest[i] = &values[i]
	}
	if len(names) == 0 {
		return fmt.Errorf("Doris 表没有可导出的列")
	}
	target := quoteDatabaseIdentifier(DatabaseMySQL, table.Database) + "." + quoteDatabaseIdentifier(DatabaseMySQL, table.Name)
	rows, err := pool.QueryContext(ctx, "SELECT "+strings.Join(names, ",")+" FROM "+target)
	if err != nil {
		return err
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		line := make(map[string]any, len(names))
		for i, value := range values {
			converted, err := dorisTransferValue(value, types[i].DatabaseTypeName(), table.Columns[i].Type)
			if err != nil {
				return fmt.Errorf("Doris 列 %s 无法无损备份: %w", table.Columns[i].Name, err)
			}
			line[table.Columns[i].Name] = converted
		}
		data, err := json.Marshal(line)
		if err != nil {
			return err
		}
		if len(data)+2 > dorisMaxBatchBytes {
			return fmt.Errorf("Doris 单行数据超过备份的 16 MiB 限制")
		}
		if err := visit(data); err != nil {
			return err
		}
	}
	return rows.Err()
}

var (
	dorisCreateTable = regexp.MustCompile("(?i)^CREATE TABLE [^\\r\\n(]+ ?\\(")
	dorisOLAPEngine  = regexp.MustCompile(`(?mi)^\s*\)\s*ENGINE\s*=\s*OLAP\s*$`)
)

func dorisRestoreDDL(meta DorisTable, database string) (string, error) {
	prefix := dorisCreateTable.FindStringIndex(meta.DDL)
	if prefix == nil || !dorisObjectName(meta.Name) || !dorisObjectName(database) ||
		!dorisModelPattern.MatchString(meta.DDL) || !dorisOLAPEngine.MatchString(meta.DDL) {
		return "", fmt.Errorf("Doris 归档包含无法识别的建表定义")
	}
	body := meta.DDL[prefix[1]:]
	target := quoteDatabaseIdentifier(DatabaseMySQL, database) + "." + quoteDatabaseIdentifier(DatabaseMySQL, meta.Name)
	return "CREATE TABLE " + target + " (" + body, nil
}

func (s *Service) prepareDorisRestore(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput, plan databaseRestorePlan) (databaseRestorePlan, error) {
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return plan, err
	}
	if target.profile.Engine != DatabaseDoris || !dorisObjectName(input.Database) {
		return plan, fmt.Errorf("请选择 Doris 连接和目标数据库")
	}
	manifest := plan.preview.Manifest
	if manifest.Database == input.Database {
		return plan, fmt.Errorf("Doris 试恢复需要与备份源名称不同的隔离数据库")
	}
	if _, err := dorisRestoreDDL(*manifest.DorisTable, input.Database); err != nil {
		return plan, err
	}
	pool, lifetime, _, err := s.DatabaseSession(workspaceID, profileID, input.Database)
	if err != nil {
		return plan, err
	}
	if lifetime != target.lifetime {
		return plan, fmt.Errorf("备份包、连接、目标库或恢复工具已变化，请重新预览")
	}
	if err := pool.QueryRowContext(ctx, "SELECT @@version_comment").Scan(&plan.preview.ServerVersion); err != nil {
		return plan, err
	}
	if err := s.checkDorisRestoreTarget(ctx, pool, target, input.Database, manifest); err != nil {
		return plan, err
	}
	if !manifest.StructureOnly && manifest.DorisRows > 0 {
		if _, err := newDorisHTTPClient(target); err != nil {
			return plan, err
		}
	}
	plan.target, plan.preview.Database, plan.preview.Ready = target, input.Database, true
	plan.preview.Objects, plan.preview.Warnings = slices.Clone(manifest.Objects), slices.Clone(manifest.Warnings)
	plan.preview.ToolVersion = "TermFerry Doris Stream Load"
	return plan, nil
}

func dorisRestoreID(target databaseBackupTarget, database string, manifest DatabaseBackupManifest) string {
	meta := manifest.DorisTable
	identity, _ := json.Marshal([]string{dorisServerIdentity(target), target.profile.DorisHTTPURL, database, meta.Name, manifest.Files[0].SHA256, meta.DDL})
	return dorisDigest(identity)
}

func (s *Service) checkDorisRestoreTarget(ctx context.Context, pool *sql.DB, target databaseBackupTarget, database string, manifest DatabaseBackupManifest) error {
	var exists bool
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) > 0 FROM information_schema.tables WHERE table_schema=? AND table_name=?", database, manifest.DorisTable.Name).Scan(&exists); err != nil {
		return err
	}
	if exists && s.settings.Get("database-doris-restore:"+dorisRestoreID(target, database, manifest), "") == "" {
		return fmt.Errorf("Doris 隔离恢复目标已存在同名表")
	}
	return nil
}

func dorisRestorePartitionSignature(table DorisTable) (string, error) {
	entries := make([]string, 0, len(table.Partitions))
	for _, partition := range table.Partitions {
		id := dorisRowText(partition, "PartitionId")
		if id == "" {
			return "", fmt.Errorf("Doris 未返回目标分区标识")
		}
		entries = append(entries, id)
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("Doris 未返回目标分区")
	}
	sort.Strings(entries)
	return dorisDigest([]byte(strings.Join(entries, ","))), nil
}

func (s *Service) restoreDorisLocalBackup(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput, plan *databaseRestorePlan, job *DatabaseBackupJob) (DatabaseRestoreResult, error) {
	result := DatabaseRestoreResult{Manifest: plan.preview.Manifest, Database: input.Database, Warnings: plan.preview.Warnings}
	ctx, cancel := withDatabaseLifetime(ctx, plan.target.lifetime)
	defer cancel()
	meta := *result.Manifest.DorisTable
	pool, lifetime, _, err := s.databaseTargetSession(workspaceID, profileID, input.Database, true)
	if err != nil {
		return result, err
	}
	if lifetime != plan.target.lifetime {
		return result, fmt.Errorf("备份包、连接、目标库或恢复工具已变化，请重新预览")
	}
	originIdentity := plan.target.profile.DorisHTTPURL
	restoreID := dorisRestoreID(plan.target, input.Database, result.Manifest)
	stateKey := "database-doris-restore:" + restoreID
	lockKey := s.dataDir + "\x00" + dorisServerIdentity(plan.target) + "\x00" + originIdentity + "\x00" + input.Database + "\x00" + meta.Name
	if _, running := dorisBatches.LoadOrStore(lockKey, true); running {
		return result, fmt.Errorf("Doris 目标表已有恢复任务")
	}
	defer dorisBatches.Delete(lockKey)
	var exists bool
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) > 0 FROM information_schema.tables WHERE table_schema=? AND table_name=?", input.Database, meta.Name).Scan(&exists); err != nil {
		return result, err
	}
	previousSignature := s.settings.Get(stateKey, "")
	if exists && previousSignature == "" {
		return result, fmt.Errorf("Doris 隔离恢复目标已存在同名表")
	}
	if !exists {
		if previousSignature != "" {
			return result, fmt.Errorf("原 Doris 恢复表已移除，请选择新的隔离数据库")
		}
		ddl, err := dorisRestoreDDL(meta, input.Database)
		if err != nil {
			return result, err
		}
		if _, err := pool.ExecContext(ctx, ddl); err != nil {
			return result, err
		}
	}
	job.Engine, job.Bytes, job.Stage = DatabaseDoris, result.Manifest.Files[0].Size, "restoring"
	if err := s.saveDatabaseBackupJob(*job); err != nil {
		return result, err
	}
	actual, err := s.GetDorisTable(ctx, workspaceID, profileID, input.Database, meta.Name)
	if err != nil {
		return result, err
	}
	if actual.Model != meta.Model || !slices.Equal(actual.Columns, meta.Columns) || !slices.Equal(actual.Keys, meta.Keys) || actual.Distribution != meta.Distribution {
		return result, fmt.Errorf("Doris 恢复目标表定义与备份不一致")
	}
	signature, err := dorisRestorePartitionSignature(actual)
	if err != nil {
		return result, err
	}
	if exists && previousSignature != signature {
		return result, fmt.Errorf("Doris 恢复目标分区标识已变化，请选择新的隔离数据库")
	}
	if !exists {
		if err := s.settings.Set(stateKey, signature); err != nil {
			return result, err
		}
	}
	columns := make([]string, len(meta.Columns))
	for i, column := range meta.Columns {
		columns[i] = column.Name
	}
	if !result.Manifest.StructureOnly {
		if err := readDorisBackupBatches(ctx, plan.payload, func(number int, rows []map[string]any) error {
			applied, err := s.ApplyDorisStreamLoad(ctx, workspaceID, profileID, DorisStreamLoadInput{
				Database: input.Database, Table: meta.Name, BatchID: restoreID[:35] + "-" + fmt.Sprint(number), Columns: columns, Rows: rows,
			})
			if err != nil {
				return err
			}
			if applied.State != "VISIBLE" || applied.Disposition == "visible-with-row-discrepancy" {
				return fmt.Errorf("Doris 恢复批次 %d 尚未通过核对，标签 %s，状态 %s", number, applied.Label, applied.State)
			}
			return nil
		}); err != nil {
			return result, err
		}
	}
	job.Stage = "validating"
	var digest dorisBackupDigest
	if err := streamDorisBackupRows(ctx, pool, actual, func(row []byte) error {
		digest.add(row)
		return nil
	}); err != nil {
		return result, err
	}
	if digest.count != result.Manifest.DorisRows || digest.hex() != result.Manifest.DorisRowDigest {
		return result, fmt.Errorf("Doris 恢复后行数或数据摘要与备份不一致")
	}
	result.Objects = []DatabaseBackupObject{{Schema: input.Database, Name: actual.Name, Kind: "TABLE", Engine: "OLAP"}}
	result.Verified = true
	return result, nil
}

func readDorisBackupBatches(ctx context.Context, file io.Reader, visit func(int, []map[string]any) error) error {
	scanner := bufio.NewScanner(databaseBackupReader{ctx, file})
	scanner.Buffer(make([]byte, 4096), dorisMaxBatchBytes+1)
	rows := make([]map[string]any, 0, 512)
	bytesUsed, number := 2, 1
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line)+2 > dorisMaxBatchBytes {
			return fmt.Errorf("Doris 备份存在超出批次限制的行")
		}
		if len(rows) >= 512 || bytesUsed+len(line)+1 > dorisMaxBatchBytes {
			if err := visit(number, rows); err != nil {
				return err
			}
			rows = rows[:0]
			number++
			bytesUsed = 2
		}
		var row map[string]any
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()
		if err := decoder.Decode(&row); err != nil || !json.Valid(line) || row == nil {
			return fmt.Errorf("Doris 备份中包含无法解析的数据行，批次 %d", number)
		}
		rows = append(rows, row)
		bytesUsed += len(line) + 1
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	return visit(number, rows)
}
