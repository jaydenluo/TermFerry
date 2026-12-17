package service

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const databaseCleanupRowLimit = 10000

type DatabaseCleanupInput struct {
	Database  string               `json:"database"`
	Schema    string               `json:"schema"`
	Table     string               `json:"table"`
	Action    string               `json:"action"`
	Column    string               `json:"column"`
	Start     string               `json:"start"`
	End       string               `json:"end"`
	Partition string               `json:"partition"`
	MaxRows   int                  `json:"maxRows"`
	BatchSize int                  `json:"batchSize"`
	Backup    *DatabaseBackupInput `json:"backup"`
}

type DatabaseCleanupPreview struct {
	Version        string     `json:"version"`
	Engine         string     `json:"engine"`
	Database       string     `json:"database"`
	Schema         string     `json:"schema"`
	Table          string     `json:"table"`
	Action         string     `json:"action"`
	Filter         string     `json:"filter"`
	Partition      string     `json:"partition"`
	Bounds         string     `json:"bounds"`
	ExpectedRows   int64      `json:"expectedRows"`
	AtLeast        bool       `json:"atLeast"`
	SampleKeys     [][]string `json:"sampleKeys"`
	Statement      string     `json:"statement"`
	BackupPath     string     `json:"backupPath"`
	EstimatedBytes *int64     `json:"estimatedBytes"`
	BeforeBytes    *int64     `json:"beforeBytes"`
	Warnings       []string   `json:"warnings"`
}

type DatabaseCleanupResult struct {
	Status            string `json:"status"`
	DeletedRows       int64  `json:"deletedRows"`
	CommittedBatches  int    `json:"committedBatches"`
	PlannedRows       int64  `json:"plannedRows"`
	DroppedPartitions int    `json:"droppedPartitions"`
	BeforeBytes       *int64 `json:"beforeBytes"`
	EstimatedBytes    *int64 `json:"estimatedBytes"`
	BeforeFreeBytes   *int64 `json:"beforeFreeBytes"`
	AfterFreeBytes    *int64 `json:"afterFreeBytes"`
	AfterBytes        *int64 `json:"afterBytes"`
	Recovery          string `json:"recovery"`
	BackupPath        string `json:"backupPath"`
	Message           string `json:"message"`
}

type databaseCleanupPlan struct {
	preview   DatabaseCleanupPreview
	input     DatabaseCleanupInput
	keys      []string
	rows      [][]string
	table     string
	shape     string
	boundType string
	rowToken  string
	rowBytes  string
	session   [32]byte
	guard     func(context.Context) error
}

func (p databaseCleanupPlan) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.guard != nil {
		return p.guard(ctx)
	}
	return nil
}

func (s *Service) PreviewDatabaseCleanup(ctx context.Context, workspaceID, profileID string, input DatabaseCleanupInput) (DatabaseCleanupPreview, error) {
	pool, lifetime, engine, err := s.DatabaseSession(workspaceID, profileID, input.Database)
	if err != nil {
		return DatabaseCleanupPreview{}, err
	}
	ctx, finish := databaseRequestContext(ctx, lifetime)
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	plan, err := s.prepareDatabaseCleanup(ctx, pool, workspaceID, profileID, engine, input)
	return plan.preview, err
}

func (s *Service) prepareDatabaseCleanup(ctx context.Context, pool *sql.DB, workspaceID, profileID, engine string, input DatabaseCleanupInput) (databaseCleanupPlan, error) {
	var plan databaseCleanupPlan
	if strings.TrimSpace(input.Database) == "" || strings.TrimSpace(input.Table) == "" {
		return plan, fmt.Errorf("请选择要清理的数据库和表")
	}
	if input.Schema == "" {
		input.Schema = input.Database
		if engine == DatabasePostgres {
			input.Schema = "public"
		}
	}
	if engine != DatabasePostgres && input.Schema != input.Database {
		return plan, fmt.Errorf("清理范围与所选数据库不一致")
	}
	if input.MaxRows < 1 || input.MaxRows > databaseCleanupRowLimit {
		return plan, fmt.Errorf("清理行数上限须在 1 到 10000 之间")
	}
	if input.BatchSize < 1 || input.BatchSize > 500 {
		return plan, fmt.Errorf("每批清理须在 1 到 500 行之间")
	}
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return plan, err
	}
	plan.session = target.restoreKey
	query := "SELECT DATABASE()"
	if engine == DatabasePostgres {
		query = "SELECT current_database()"
	}
	var actual string
	if err := pool.QueryRowContext(ctx, query).Scan(&actual); err != nil {
		return plan, err
	}
	if actual != input.Database {
		return plan, fmt.Errorf("实际连接的数据库与请求不一致")
	}
	plan.input = input
	identifierEngine := engine
	if engine == DatabaseDoris {
		identifierEngine = DatabaseMySQL
	}
	quote := func(name string) string { return quoteDatabaseIdentifier(identifierEngine, name) }
	plan.table = quote(input.Schema) + "." + quote(input.Table)
	plan.preview = DatabaseCleanupPreview{Engine: engine, Database: input.Database, Schema: input.Schema, Table: input.Table,
		Action: input.Action, Partition: input.Partition, SampleKeys: [][]string{}, Warnings: []string{}}
	if input.Backup != nil {
		if engine != DatabaseMySQL && engine != DatabasePostgres && engine != DatabaseDoris {
			return plan, fmt.Errorf("此清理方式暂不支持先备份")
		}
		if _, err := checkDatabaseBackupPath(input.Backup.Path); err != nil {
			return plan, err
		}
		plan.preview.BackupPath = input.Backup.Path
	}
	switch input.Action {
	case "delete":
		err = plan.previewDelete(ctx, pool)
	case "vacuum", "vacuum-full", "optimize":
		err = plan.previewMaintenance(ctx, pool)
	case "partition":
		err = plan.previewDorisPartition(ctx, pool)
	default:
		err = fmt.Errorf("不支持此清理动作")
	}
	if err != nil {
		return plan, err
	}
	plan.preview.Version = fmt.Sprintf("%x", databaseSyncFingerprint([]any{workspaceID, profileID, engine, plan.session, plan.input, plan.shape, plan.rows, plan.preview.ExpectedRows, plan.preview.AtLeast}))
	return plan, nil
}

func (s *Service) RunDatabaseCleanup(ctx context.Context, workspaceID, profileID, version string, input DatabaseCleanupInput, progress func(DatabaseCleanupResult)) (DatabaseCleanupResult, error) {
	return s.runDatabaseCleanup(ctx, workspaceID, profileID, version, input, progress, nil)
}

func (s *Service) runDatabaseCleanup(ctx context.Context, workspaceID, profileID, version string, input DatabaseCleanupInput, progress func(DatabaseCleanupResult), guard func(context.Context) error) (DatabaseCleanupResult, error) {
	result := DatabaseCleanupResult{Status: "failed", Recovery: "unknown"}
	pool, lifetime, engine, err := s.databaseTargetSession(workspaceID, profileID, input.Database, true)
	if err != nil {
		return result, err
	}
	ctx, finish := withDatabaseLifetime(ctx, lifetime)
	defer finish()
	plan, err := s.prepareDatabaseCleanup(ctx, pool, workspaceID, profileID, engine, input)
	if err != nil {
		return result, err
	}
	if plan.preview.Version != version {
		return result, fmt.Errorf("清理预览已失效，请重新检查")
	}
	plan.guard = guard
	if err := plan.check(ctx); err != nil {
		return result, err
	}
	result.PlannedRows = plan.preview.ExpectedRows
	result.EstimatedBytes = plan.preview.EstimatedBytes
	if input.Backup != nil {
		result.Status = "backup"
		if progress != nil {
			progress(result)
		}
		backup := *input.Backup
		backup.Database, backup.Schema, backup.Tables = input.Database, "", nil
		backup.StructureOnly, backup.Overwrite, backup.AllowNonTransactional = false, false, false
		backup.scheduledSession = &plan.session
		if engine == DatabasePostgres {
			backup.Schema = plan.input.Schema
		}
		backup.Tables = []string{input.Table}
		created, err := s.CreateDatabaseBackup(ctx, workspaceID, profileID, backup, nil)
		if err != nil {
			result.Status, result.Message = "backup-failed", err.Error()
			if ctx.Err() != nil {
				result.Status = "interrupted"
			}
			result.BackupPath = created.PartialPath
			return result, nil
		}
		result.BackupPath = created.Path
		result.Status = "verifying"
		if progress != nil {
			progress(result)
		}
		unlock, err := lockDatabaseBackupPath(created.Path)
		if err == nil {
			defer unlock()
			var verified DatabaseBackupManifest
			verified, err = verifyLockedDatabaseBackup(ctx, created.Path, "")
			if err == nil && (databaseSyncFingerprint(verified) != databaseSyncFingerprint(created.Manifest) || verified.Database != input.Database || verified.Engine != engine || verified.StructureOnly || len(verified.Tables) != 1 || verified.Tables[0] != input.Table) {
				err = fmt.Errorf("备份清单与清理目标不一致")
			}
		}
		if err != nil {
			result.Status, result.Message = "backup-failed", fmt.Sprintf("无法校验本地备份: %v", err)
			if ctx.Err() != nil {
				result.Status = "interrupted"
			}
			return result, nil
		}
	}
	statsInput := DatabaseSpaceInput{Database: input.Database, Schema: plan.input.Schema, Table: input.Table}
	before, statErr := s.ReadDatabaseSpace(ctx, workspaceID, profileID, statsInput)
	if statErr == nil && !before.Truncated {
		result.BeforeBytes = before.VisibleTotalBytes
		result.BeforeFreeBytes = plan.freeBytes(ctx, pool, before)
	}
	result.Status = "running"
	if progress != nil {
		progress(result)
	}
	// Refresh after potentially slow statistics, backups and progress callbacks.
	fresh, err := s.prepareDatabaseCleanup(ctx, pool, workspaceID, profileID, engine, input)
	if err == nil {
		err = plan.check(ctx)
	}
	if err != nil || fresh.preview.Version != version {
		result.Status, result.Message = "stale", "清理预览已失效，请重新检查"
		if err != nil {
			result.Message = err.Error()
		}
		if ctx.Err() != nil {
			result.Status = "interrupted"
		}
		return result, nil
	}
	switch input.Action {
	case "delete":
		err = plan.deleteRows(ctx, pool, &result, progress)
	case "partition":
		_, err = pool.ExecContext(ctx, plan.preview.Statement)
		if err == nil {
			// ALTER TABLE reports no affected row count. Keep the last observed
			// count in PlannedRows and report only the confirmed partition drop.
			result.DroppedPartitions = 1
			result.Recovery = "background"
		}
	case "optimize":
		err = validateCleanupOptimize(ctx, pool, plan.preview.Statement)
	default:
		_, err = pool.ExecContext(ctx, plan.preview.Statement)
	}
	if err != nil {
		result.Status, result.Message = "failed", err.Error()
		if ctx.Err() != nil {
			result.Status = "interrupted"
		}
	} else {
		result.Status = "complete"
	}
	if ctx.Err() == nil {
		stats, statsErr := s.ReadDatabaseSpace(ctx, workspaceID, profileID, statsInput)
		if statsErr == nil && stats.Basis == before.Basis && !stats.Truncated && !before.Truncated {
			result.AfterBytes = stats.VisibleTotalBytes
			result.AfterFreeBytes = plan.freeBytes(ctx, pool, stats)
		}
	}
	if result.Recovery == "unknown" && (input.Action == "delete" || input.Action == "vacuum") {
		result.Recovery = "internal"
	}
	return result, nil
}

func validateCleanupOptimize(ctx context.Context, pool *sql.DB, statement string) error {
	rows, err := pool.QueryContext(ctx, statement)
	if err != nil {
		return err
	}
	defer rows.Close()
	confirmed := false
	for rows.Next() {
		var table, operation, kind, message string
		if err := rows.Scan(&table, &operation, &kind, &message); err != nil {
			return err
		}
		if kind == "error" {
			return fmt.Errorf("OPTIMIZE TABLE: %s", message)
		}
		confirmed = confirmed || (kind == "status" && message == "OK")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !confirmed {
		return fmt.Errorf("数据库没有确认 OPTIMIZE TABLE 已成功")
	}
	return nil
}

func (p *databaseCleanupPlan) previewMaintenance(ctx context.Context, pool *sql.DB) error {
	_, shape, size, err := readCleanupTable(ctx, pool, p.preview.Engine, p.input.Schema, p.input.Table)
	if err != nil {
		return err
	}
	p.shape, p.preview.BeforeBytes = shape, size
	switch p.input.Action {
	case "vacuum", "vacuum-full":
		if p.preview.Engine != DatabasePostgres {
			return fmt.Errorf("此引擎不支持 VACUUM")
		}
		p.preview.Statement = "VACUUM " + p.table
		p.preview.Warnings = append(p.preview.Warnings, "普通 VACUUM 主要使数据库能重用表内空间。")
		if p.input.Action == "vacuum-full" {
			p.preview.Statement = "VACUUM FULL " + p.table
			p.preview.Warnings[0] = "VACUUM FULL 会独占锁定并重写表和索引，需要额外磁盘空间。"
		}
	case "optimize":
		if p.preview.Engine != DatabaseMySQL {
			return fmt.Errorf("此引擎不支持 OPTIMIZE TABLE")
		}
		p.preview.Statement = "OPTIMIZE TABLE " + p.table
		p.preview.Warnings = append(p.preview.Warnings, "OPTIMIZE TABLE 可能重建表并等待元数据锁，需要额外磁盘空间。")
	}
	return nil
}

func (p *databaseCleanupPlan) previewDorisPartition(ctx context.Context, pool *sql.DB) error {
	if p.preview.Engine != DatabaseDoris || p.input.Partition == "" {
		return fmt.Errorf("请选择一个 Doris 历史分区")
	}
	partition := quoteDatabaseIdentifier(DatabaseMySQL, p.input.Partition)
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+p.table+" PARTITION ("+partition+")").Scan(&p.preview.ExpectedRows); err != nil {
		return err
	}
	var id, bounds, visible, committed, state string
	_, err := readDorisSpaceRows(ctx, pool, "SHOW PARTITIONS FROM "+p.table, func(row map[string]string) {
		if row["partitionname"] == p.input.Partition {
			id, bounds, visible = row["partitionid"], row["range"], row["visibleversion"]
			committed, state = row["committedversion"], row["state"]
			p.preview.BeforeBytes = parseDorisSpaceSize(row["datasize"])
		}
	})
	if err != nil {
		return err
	}
	if id == "" || bounds == "" || visible == "" || !strings.EqualFold(state, "NORMAL") || committed != "" && committed != visible {
		return fmt.Errorf("无法确认此 Doris 分区及其边界")
	}
	p.shape, p.preview.Bounds = id+"/"+bounds+"/"+visible, bounds
	p.preview.EstimatedBytes = p.preview.BeforeBytes
	p.preview.Statement = "ALTER TABLE " + p.table + " DROP PARTITION " + quoteDatabaseIdentifier(DatabaseMySQL, p.input.Partition)
	p.preview.Warnings = append(p.preview.Warnings, "分区移除后，实际磁盘回收取决于 Doris 回收站和后台回收。")
	return nil
}

type cleanupQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readCleanupTable(ctx context.Context, query cleanupQueryer, engine, schema, table string) (string, string, *int64, error) {
	var kind, id string
	var size *int64
	switch engine {
	case DatabasePostgres:
		err := query.QueryRowContext(ctx, `SELECT relkind::text, concat_ws(':',d.oid,c.oid,c.relfilenode), pg_total_relation_size(c.oid)
			FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_database d ON d.datname=current_database() WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('r','p')`, schema, table).Scan(&kind, &id, &size)
		return kind, id, size, err
	case DatabaseMySQL:
		err := query.QueryRowContext(ctx, `SELECT COALESCE(ENGINE,''), CONCAT(@@server_uuid,':',COALESCE(UNIX_TIMESTAMP(CREATE_TIME),0)), DATA_LENGTH+INDEX_LENGTH
			FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND TABLE_TYPE='BASE TABLE'`, schema, table).Scan(&kind, &id, &size)
		if err == nil && strings.EqualFold(kind, "InnoDB") {
			// CREATE_TIME has one-second precision. Prefer the InnoDB object ID
			// when the account can read the engine dictionary.
			var object string
			if query.QueryRowContext(ctx, "SELECT TABLE_ID FROM information_schema.INNODB_TABLES WHERE NAME=CONCAT(?,'/',?)", schema, table).Scan(&object) == nil {
				id += ":" + object
			}
		}
		return kind, id, size, err
	default:
		return "", "", nil, fmt.Errorf("此引擎不支持此维护操作")
	}
}

func cleanupConnection(ctx context.Context, pool *sql.DB, engine string) (*sql.Conn, func(), error) {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var previous string
	get, set, value := "SELECT @@session.time_zone", "SET SESSION time_zone=?", "+00:00"
	if engine == DatabasePostgres {
		get, set, value = "SHOW TIME ZONE", "SELECT set_config('TimeZone',$1,false)", "UTC"
	}
	if err = conn.QueryRowContext(ctx, get).Scan(&previous); err == nil {
		_, err = conn.ExecContext(ctx, set, value)
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, func() {
		reset, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = conn.ExecContext(reset, set, previous)
		_ = conn.Close()
	}, nil
}

func (p databaseCleanupPlan) bind(index int) string {
	if p.preview.Engine == DatabasePostgres {
		return "$" + strconv.Itoa(index)
	}
	return "?"
}

// Never equate a relation size delta with filesystem blocks released. PostgreSQL
// has no built-in per-table free byte counter. Use an existing extension only
// for small heaps, where a full scan is bounded, and leave unavailable data nil.
func (p databaseCleanupPlan) freeBytes(ctx context.Context, pool *sql.DB, stats DatabaseSpaceResult) *int64 {
	if p.preview.Engine != DatabasePostgres {
		return stats.FreeBytes
	}
	if stats.VisibleTotalBytes == nil || *stats.VisibleTotalBytes > 64<<20 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var schema string
	if pool.QueryRowContext(ctx, "SELECT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='pgstattuple'").Scan(&schema) != nil {
		return nil
	}
	var free int64
	if pool.QueryRowContext(ctx, "SELECT free_space FROM "+quoteDatabaseIdentifier(DatabasePostgres, schema)+".pgstattuple($1::text::regclass)", p.table).Scan(&free) != nil {
		return nil
	}
	return &free
}
