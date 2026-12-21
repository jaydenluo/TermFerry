package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type databaseRestorePlan struct {
	snapshotDir string
	preview     DatabaseRestorePreview
	target      databaseBackupTarget
	tool        databaseNativeTool
	pool        *sql.DB
	payload     *os.File
	toc         string
	selection   *restoreTables
}

func (plan *databaseRestorePlan) close() {
	if plan.pool != nil {
		_ = plan.pool.Close()
	}
	if plan.payload != nil {
		_ = plan.payload.Close()
	}
	if plan.snapshotDir != "" {
		_ = os.RemoveAll(plan.snapshotDir)
	}
}

func (s *Service) PreviewDatabaseRestore(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput) (DatabaseRestorePreview, error) {
	unlock, err := lockDatabaseBackupPath(input.Path)
	if err != nil {
		return DatabaseRestorePreview{}, err
	}
	defer unlock()
	input.PreviewToken = ""
	plan, err := s.prepareDatabaseRestore(ctx, workspaceID, profileID, input)
	defer plan.close()
	return plan.preview, err
}

func (s *Service) prepareDatabaseRestore(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput) (databaseRestorePlan, error) {
	plan, err := s.inspectDatabaseRestore(ctx, workspaceID, profileID, input)
	if err != nil {
		return plan, err
	}
	if plan.preview.Database != input.Database {
		return plan, fmt.Errorf("实际连接的数据库与恢复目标不一致，请重新预览")
	}
	// Bind the validated manifest (including the payload SHA-256) and resolved
	// executable to this live connection. Reconnecting rotates the session key.
	toolHash := sha256.New()
	if plan.tool.path != "" {
		file, err := os.Open(plan.tool.path)
		if err != nil {
			return plan, err
		}
		defer file.Close()
		if _, err := io.Copy(toolHash, databaseBackupReader{ctx, file}); err != nil {
			return plan, err
		}
	}
	input.PreviewToken = ""
	mac := hmac.New(sha256.New, plan.target.restoreKey[:])
	if err := json.NewEncoder(mac).Encode([]any{workspaceID, profileID, input, plan.preview.Manifest,
		plan.preview.Objects, plan.preview.Warnings, plan.preview.ServerVersion, plan.preview.ToolVersion, plan.tool.path, toolHash.Sum(nil)}); err != nil {
		return plan, err
	}
	if err := plan.target.lifetime.Err(); err != nil {
		return plan, err
	}
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	plan.preview.PreviewToken = hex.EncodeToString(mac.Sum(nil))
	return plan, nil
}

func (s *Service) inspectDatabaseRestore(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput) (databaseRestorePlan, error) {
	var plan databaseRestorePlan
	// Execution reads the same bytes that were hashed, even if the source
	// payload is edited in place while connection or tool checks are running.
	path, err := checkDatabaseBackupPath(input.Path)
	if err != nil {
		return plan, err
	}
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return plan, err
	}
	if input.PreviewToken != "" && target.profile.ReadOnly {
		return plan, errDatabaseProfileReadOnly
	}
	ctx, finish := withDatabaseLifetime(ctx, target.lifetime)
	defer finish()
	// Selective previews index the verified, decoded snapshot.
	var copyTo io.Writer
	if input.PreviewToken != "" || input.Selection != nil || target.profile.Engine == DatabasePostgres {
		dir, err := makeDatabaseBackupDirectory("", "termferry-restore-")
		if err != nil {
			return plan, err
		}
		plan.snapshotDir = dir
		plan.payload, err = os.CreateTemp(dir, "payload-")
		if err != nil {
			return plan, err
		}
		copyTo = plan.payload
	}
	manifest, stored, err := openDatabaseBackupDirectory(ctx, path, copyTo, input.Passphrase)
	if err != nil {
		return plan, err
	}
	stored.Close()
	if input.Passphrase != "" && manifest.Salt == "" {
		return plan, errBackupAuthentication
	}
	if plan.payload != nil {
		if _, err := plan.payload.Seek(0, io.SeekStart); err != nil {
			return plan, err
		}
	}
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	plan.preview.Manifest = manifest
	if input.Selection != nil {
		plan.selection, err = newRestoreTables(manifest, input.Selection)
		if err != nil {
			return plan, err
		}
	}
	if manifest.Engine == DatabaseDoris {
		return s.prepareDorisRestore(ctx, workspaceID, profileID, input, plan)
	}
	plan.preview.Warnings = slices.Clone(manifest.Warnings)
	if target.profile.Engine != manifest.Engine {
		return plan, fmt.Errorf("备份与目标连接的数据库引擎不同")
	}
	target.profile.Database = input.Database
	if target.profile.Database == "" || strings.ContainsAny(target.profile.Database, "\r\n\x00") {
		return plan, fmt.Errorf("请填写现有的空数据库名称作为恢复目标")
	}
	plan.target = target
	pool, err := s.newDatabasePool(target.lifetime, workspaceID, target.workspace, target.profile, target.password)
	if err != nil {
		return plan, err
	}
	plan.pool = pool
	info, err := queryDatabaseConnectionInfo(ctx, pool, target.profile)
	if err != nil {
		return plan, err
	}
	plan.preview.Database, plan.preview.ServerVersion = info.Database, info.Version
	if plan.selection == nil {
		if err := checkEmptyDatabase(ctx, pool, info.Engine); err != nil {
			return plan, err
		}
	}
	if plan.selection != nil && info.Engine == DatabaseMySQL {
		match := mysqlToolVersion.FindStringSubmatch(manifest.ToolVersion)
		targetMajor := databaseServerMajor.FindStringSubmatch(info.Version)
		if len(match) != 2 || len(targetMajor) != 2 || match[1] != targetMajor[1] {
			return plan, limitedTableRestore("mysqldump 与目标 MySQL 主版本不匹配")
		}
		plan.preview.ToolVersion = "MySQL · 内置驱动"
	} else {
		toolName := "pg_restore"
		if info.Engine == DatabaseMySQL {
			toolName = "mysql"
		}
		tool, err := resolveDatabaseNativeTool(ctx, info.Engine, toolName, input.ToolPath)
		if err != nil {
			return plan, err
		}
		if err := validateBackupToolVersion(info.Engine, info.Version, tool); err != nil {
			return plan, err
		}
		plan.tool = tool
		plan.preview.ToolVersion = tool.version
	}
	tool := plan.tool
	if info.Engine == DatabasePostgres {
		match := postgresToolVersion.FindStringSubmatch(manifest.ToolVersion)
		targetMatch := databaseServerMajor.FindStringSubmatch(info.Version)
		if len(match) != 2 || len(targetMatch) != 2 {
			return plan, fmt.Errorf("无法识别 PostgreSQL 归档工具或目标版本")
		}
		archiveMajor, _ := strconv.Atoi(match[1])
		targetMajor, _ := strconv.Atoi(targetMatch[1])
		if tool.major < archiveMajor || tool.major > targetMajor {
			return plan, fmt.Errorf("PostgreSQL 恢复工具必须能读取归档，且主版本不得高于目标数据库")
		}
		if len(manifest.Extensions) != 0 {
			// Extensions in a scoped backup may not be included. Show actual
			// target availability and leave exact dependencies to the archive.
			for _, extension := range manifest.Extensions {
				var available bool
				if err := pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_available_extensions WHERE name=$1)", extension).Scan(&available); err != nil {
					return plan, err
				}
				if !available {
					plan.preview.Warnings = append(plan.preview.Warnings, "目标 PostgreSQL 缺少扩展 "+extension)
				}
			}
		}
		toc, err := listDatabaseRestoreArchive(ctx, tool, plan.payload, plan.selection != nil)
		if err != nil {
			return plan, err
		}
		plan.toc = toc
	} else {
		var charset, collation, autoInc string
		if err := pool.QueryRowContext(ctx, "SELECT DEFAULT_CHARACTER_SET_NAME,DEFAULT_COLLATION_NAME,@@session.auto_increment_increment FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=DATABASE()").Scan(&charset, &collation, &autoInc); err != nil {
			return plan, err
		}
		if charset != manifest.Charset || collation != manifest.Collation {
			plan.preview.Warnings = append(plan.preview.Warnings, "目标 MySQL 数据库的默认字符集或排序规则与源库不同。")
		}
	}
	if plan.selection != nil {
		if err := plan.prepareTables(ctx); err != nil {
			return plan, err
		}
	} else {
		plan.preview.Objects = slices.Clone(manifest.Objects)
	}
	plan.preview.Ready = true
	return plan, nil
}

func checkEmptyDatabase(ctx context.Context, pool *sql.DB, engine string) error {
	var used bool
	query := `SELECT EXISTS (
		SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE()
		UNION ALL SELECT 1 FROM information_schema.routines WHERE routine_schema=DATABASE()
		UNION ALL SELECT 1 FROM information_schema.events WHERE event_schema=DATABASE()
	)`
	if engine == DatabasePostgres {
		query = `SELECT EXISTS(
			SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
			WHERE c.relkind IN ('r','p','S','v','m','f') AND n.nspname NOT IN ('pg_catalog','information_schema') AND left(n.nspname,3)<>'pg_'
			UNION ALL SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
			WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND left(n.nspname,3)<>'pg_'
			UNION ALL SELECT 1 FROM pg_type t JOIN pg_namespace n ON n.oid=t.typnamespace
			WHERE t.typtype IN ('d','e','r','m','c') AND n.nspname NOT IN ('pg_catalog','information_schema') AND left(n.nspname,3)<>'pg_'
		)`
	}
	if err := pool.QueryRowContext(ctx, query).Scan(&used); err != nil {
		return err
	}
	if used {
		return fmt.Errorf("恢复目标已有数据库对象，请选择一个空数据库")
	}
	return nil
}

func listDatabaseRestoreArchive(ctx context.Context, tool databaseNativeTool, payload *os.File, verbose bool) (string, error) {
	cmd := exec.CommandContext(ctx, tool.path, "--list")
	if verbose {
		cmd.Args = append(cmd.Args, "--verbose")
	}
	var output dockerOutputBuffer
	output.limit = databaseBackupManifestMax
	cmd.Env, cmd.Stdin, cmd.Stdout = tool.env, databaseBackupReader{ctx, payload}, &output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("无法解析 PostgreSQL 归档对象清单: %w", err)
	}
	if output.truncated {
		return "", fmt.Errorf("PostgreSQL 归档对象清单超出大小限制")
	}
	if _, err := payload.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return string(output.data), nil
}

var defaultPostgresSchemaEntry = regexp.MustCompile(`^\d+; \d+ \d+ SCHEMA - public(?: |$)`)

func postgresRestoreList(toc string) (string, func(), error) {
	tocLines := strings.Split(toc, "\n")
	for i, line := range tocLines {
		if defaultPostgresSchemaEntry.MatchString(line) {
			tocLines[i] = ";" + line
		}
	}
	dir, err := os.MkdirTemp("", "termferry-restore-toc-")
	if err != nil {
		return "", nil, err
	}
	clean := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "toc.txt")
	if err := os.WriteFile(path, []byte(strings.Join(tocLines, "\n")), 0o600); err != nil {
		clean()
		return "", nil, err
	}
	return path, clean, nil
}

func (s *Service) RestoreDatabaseBackup(ctx context.Context, workspaceID, profileID string, input DatabaseRestoreInput) (result DatabaseRestoreResult, operationErr error) {
	if input.PreviewToken == "" {
		return result, fmt.Errorf("请重新预览恢复")
	}
	job := DatabaseBackupJob{
		ID: uuid.NewString(), Kind: "restore", Status: "running", Stage: "preflight",
		Path: input.Path, Database: input.Database, ProfileID: profileID, StartedAt: time.Now().UTC(),
	}
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	if err := checkpointAgentReceipt(ctx, job.ID); err != nil {
		s.completeDatabaseBackupJob(&job, ctx, &err)
		return result, err
	}
	defer s.completeDatabaseBackupJob(&job, ctx, &operationErr)
	if input.Selection != nil {
		defer func() {
			if operationErr != nil {
				operationErr = restoreTableFailure(input.Selection.Tables, result.Objects, operationErr)
			}
		}()
	}
	unlock, err := lockDatabaseBackupPath(input.Path)
	if err != nil {
		return result, err
	}
	defer unlock()
	plan, err := s.prepareDatabaseRestore(ctx, workspaceID, profileID, input)
	defer plan.close()
	if err != nil {
		return result, err
	}
	if !plan.preview.Ready || !hmac.Equal([]byte(input.PreviewToken), []byte(plan.preview.PreviewToken)) {
		return result, fmt.Errorf("备份包、连接、目标库或恢复工具已变化，请重新预览")
	}
	if plan.preview.Manifest.Engine == DatabaseDoris {
		return s.restoreDorisLocalBackup(ctx, workspaceID, profileID, input, &plan, &job)
	}
	target := plan.target
	ctx, closeLifetime := withDatabaseLifetime(ctx, target.lifetime)
	defer closeLifetime()
	result = DatabaseRestoreResult{
		Manifest: plan.preview.Manifest, Database: plan.preview.Database,
		Warnings: slices.Clone(plan.preview.Warnings),
	}
	job.Engine, job.Bytes, job.Stage = result.Manifest.Engine, result.Manifest.Files[0].Size, "restoring"
	if err := s.saveDatabaseBackupJob(job); err != nil {
		return result, err
	}
	defer func() {
		if operationErr == nil {
			return
		}
		result.Recovery = "核对该目标库的对象及数据和作业记录。全库恢复请选择新的空目标库重新预览，按表恢复请先核对部分写入。"
		if result.ApplyStatus == "" {
			result.ApplyStatus = "not_started"
		}
		operationErr = fmt.Errorf("%w\n目标库 %s · %s\n%s", operationErr, result.Database, restoreApplyStatusLabel(result.ApplyStatus), result.Recovery)
	}()
	if plan.selection != nil && result.Manifest.Engine == DatabaseMySQL {
		result.ApplyStatus = "unknown"
		operationErr = plan.restoreMySQLTables(ctx, &result)
		if operationErr == nil {
			result.ApplyStatus = "committed"
		} else if len(result.Objects) > 0 {
			result.ApplyStatus = "partial"
		}
		return result, operationErr
	}
	args := []string{"--binary-mode=1", "--local-infile=0", "--database=" + target.profile.Database}
	if result.Manifest.Engine == DatabasePostgres {
		tocPath, cleanup, err := postgresRestoreList(plan.toc)
		if err != nil {
			return result, err
		}
		defer cleanup()
		database := strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(target.profile.Database)
		args = []string{"--single-transaction", "--exit-on-error", "--no-owner", "--no-privileges", "--no-password",
			"--use-list=" + tocPath, "--dbname=dbname='" + database + "'"}
	}
	if plan.selection == nil {
		if err := checkEmptyDatabase(ctx, plan.pool, target.profile.Engine); err != nil {
			return result, err
		}
	}
	result.ApplyStatus = "unknown"
	if err := s.runDatabaseNativeTool(ctx, workspaceID, target, plan.tool, args, databaseBackupReader{ctx, plan.payload}, io.Discard); err != nil {
		// The client can stop while the server finishes a commit.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if plan.selection != nil {
			return result, err
		}
		objects, probeErr := readDatabaseBackupObjects(probeCtx, plan.pool, target.profile.Engine, result.Manifest.Schema)
		if probeErr == nil && len(objects) > 0 {
			result.Objects = objects
			var observed []string
			for _, object := range objects[:min(len(objects), 20)] {
				observed = append(observed, object.Schema+"."+object.Name)
			}
			return result, fmt.Errorf("目标已观察到 %d 个对象，数据完成度待核对（%s）: %w", len(objects), strings.Join(observed, ", "), err)
		}
		if probeErr == nil {
			return result, fmt.Errorf("复核时未观察到归档对象，提交状态待确认: %w", err)
		}
		return result, fmt.Errorf("无法重新读取目标对象，提交状态待确认: %w", err)
	}
	result.ApplyStatus = "committed"
	result.Objects = slices.Clone(plan.preview.Objects)
	job.Stage = "validating"
	actualObjects, err := readDatabaseBackupObjects(ctx, plan.pool, target.profile.Engine, result.Manifest.Schema)
	if err != nil {
		return result, err
	}
	for _, expected := range plan.preview.Objects {
		if !slices.ContainsFunc(actualObjects, func(actual DatabaseBackupObject) bool {
			matchedSchema := actual.Schema == expected.Schema || target.profile.Engine == DatabaseMySQL
			return matchedSchema && actual.Name == expected.Name && actual.Kind == expected.Kind
		}) {
			return result, fmt.Errorf("恢复后未找到预期对象 %s.%s", expected.Schema, expected.Name)
		}
	}
	if plan.selection == nil {
		result.Objects = actualObjects
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Verified = true
	return result, nil
}

func restoreApplyStatusLabel(status string) string {
	switch status {
	case "not_started":
		return "尚未启动写入"
	case "committed":
		return "导入已完成，后续核验未完成"
	case "partial":
		return "部分写入已确认"
	default:
		return "写入范围待核对"
	}
}
