package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const databaseCDCJournal = "termferry_cdc_checkpoint"

type DatabaseCDCInput struct {
	Source DatabaseCompareEndpoint `json:"source"`
	Target DatabaseCompareEndpoint `json:"target"`
}

type DatabaseCDCPollInput struct {
	ID                string `json:"id"`
	SourceWorkspaceID string `json:"sourceWorkspaceId"`
	TargetWorkspaceID string `json:"targetWorkspaceId"`
	MaxTransactions   int    `json:"maxTransactions"`
	WaitSeconds       int    `json:"waitSeconds"`
}

type DatabaseCDCResult struct {
	ID                  string                  `json:"id"`
	Source              DatabaseCompareEndpoint `json:"source"`
	Target              DatabaseCompareEndpoint `json:"target"`
	Status              string                  `json:"status"`
	File                string                  `json:"file"`
	Position            uint32                  `json:"position"`
	SnapshotRows        int64                   `json:"snapshotRows"`
	AppliedTransactions int64                   `json:"appliedTransactions"`
	AppliedRows         int64                   `json:"appliedRows"`
	LagSeconds          int64                   `json:"lagSeconds"`
	Error               string                  `json:"error"`
}

type databaseCDCRecord struct {
	Result                           DatabaseCDCResult
	SourceSignature, TargetSignature [32]byte
	LayoutSignature                  [32]byte
	SourceIdentity, TargetIdentity   string
	Columns, Keys                    []string
}

type databaseCDCSession struct {
	source, target *sql.DB
	profile        databaseBackupTarget
	ctx            context.Context
	close          func()
}

var databaseCDCRunning sync.Map

func (s *Service) databaseCDCOpen(ctx context.Context, record *databaseCDCRecord, initialize bool) (databaseCDCSession, error) {
	from, to := record.Result.Source, record.Result.Target
	source, sourceLife, sourceEngine, err := s.DatabaseSession(from.WorkspaceID, from.ConnectionID, from.Database)
	if err != nil {
		return databaseCDCSession{}, err
	}
	target, targetLife, targetEngine, err := s.databaseTargetSession(to.WorkspaceID, to.ConnectionID, to.Database, true)
	if err != nil {
		return databaseCDCSession{}, err
	}
	if sourceEngine != DatabaseMySQL || targetEngine != DatabaseMySQL {
		return databaseCDCSession{}, errors.New("持续同步试点需要两个 MySQL 连接")
	}
	profile, err := s.databaseBackupTarget(from.WorkspaceID, from.ConnectionID)
	if err != nil {
		return databaseCDCSession{}, err
	}
	sourceSignature, err := s.databaseSyncSignature(from)
	if err != nil {
		return databaseCDCSession{}, err
	}
	targetSignature, err := s.databaseSyncSignature(to)
	if err != nil {
		return databaseCDCSession{}, err
	}
	if initialize {
		record.SourceSignature, record.TargetSignature = sourceSignature, targetSignature
	} else if record.SourceSignature != sourceSignature || record.TargetSignature != targetSignature {
		return databaseCDCSession{}, errors.New("同步连接已变化，需要为原目标重新连接或初始化")
	}
	ctx, stopSource := withDatabaseLifetime(ctx, sourceLife)
	ctx, stopTarget := withDatabaseLifetime(ctx, targetLife)
	return databaseCDCSession{source: source, target: target, profile: profile, ctx: ctx, close: func() { stopTarget(); stopSource() }}, nil
}

func (s *Service) InitializeDatabaseCDC(ctx context.Context, input DatabaseCDCInput) (DatabaseCDCResult, error) {
	record := databaseCDCRecord{Result: DatabaseCDCResult{ID: uuid.NewString(), Source: input.Source, Target: input.Target, Status: "initializing"}}
	if input.Source.Table == "" || input.Target.Table == "" || strings.EqualFold(input.Source.Table, databaseCDCJournal) ||
		strings.EqualFold(input.Target.Table, databaseCDCJournal) {
		return record.Result, errors.New("请选择两端业务表")
	}
	for _, endpoint := range []*DatabaseCompareEndpoint{&record.Result.Source, &record.Result.Target} {
		if endpoint.Database == "" {
			endpoint.Database = endpoint.Schema
		}
		if endpoint.Schema == "" {
			endpoint.Schema = endpoint.Database
		}
		if endpoint.Schema == "" {
			return record.Result, errors.New("请选择两端数据库")
		}
	}
	session, err := s.databaseCDCOpen(ctx, &record, true)
	if err != nil {
		return record.Result, err
	}
	defer session.close()
	if err := s.initializeDatabaseCDCSnapshot(session, &record); err != nil {
		record.Result.Error = err.Error()
		if record.Result.Status != "unknown" {
			record.Result.Status = "failed"
		}
		return record.Result, err
	}
	record.Result.Status = "ready"
	return record.Result, s.saveDatabaseCDC(record)
}

func (s *Service) initializeDatabaseCDCSnapshot(session databaseCDCSession, record *databaseCDCRecord) error {
	ctx := session.ctx
	if err := checkDatabaseCDCSource(ctx, session.source); err != nil {
		return err
	}
	lock, err := session.source.Conn(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	relation := databaseSyncQualified(DatabaseMySQL, record.Result.Source)
	if _, err := lock.ExecContext(ctx, "FLUSH TABLES "+relation+" WITH READ LOCK"); err != nil {
		return fmt.Errorf("无法短暂锁定源表以取得一致快照: %w", err)
	}
	unlock := func() error {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := lock.ExecContext(unlockCtx, "UNLOCK TABLES")
		return err
	}
	locked := true
	defer func() {
		if locked {
			if unlock() != nil {
				_ = lock.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()
	if err := readDatabaseCDCPosition(ctx, lock, &record.Result); err != nil {
		return err
	}
	sourceTx, err := session.source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer sourceTx.Rollback()
	// The read against InnoDB creates the MVCC view while the explicit read lock holds.
	var one int
	if err := sourceTx.QueryRowContext(ctx, "SELECT 1 FROM "+relation+" LIMIT 1").Scan(&one); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	targetTx, err := session.target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer func() { _ = targetTx.Rollback() }()
	sourceDialect, targetDialect, err := databaseCDCLayouts(ctx, sourceTx, targetTx, record, true)
	if err != nil {
		return err
	}
	if err := unlock(); err != nil {
		return err
	}
	locked = false
	empty, err := targetDialect.empty(ctx, targetTx, true)
	if err != nil {
		return err
	}
	if !empty {
		return errors.New("增量同步初始化需要空目标表")
	}
	// The checkpoint table is distinct from the destination and is created before
	// staging or consumer data writes. Its row is committed with the copied data.
	if err := createDatabaseCDCJournal(ctx, session.target, record.Result.Target); err != nil {
		return err
	}
	var args []any
	batch := 0
	flush := func() error {
		if batch == 0 {
			return nil
		}
		res, err := targetTx.ExecContext(ctx, targetDialect.insert(batch), args...)
		if err := databaseSyncAffected(res, err, int64(batch)); err != nil {
			return err
		}
		args, batch = nil, 0
		return nil
	}
	count, digest, err := sourceDialect.readAll(ctx, sourceTx, func(values [][]byte) error {
		args = append(args, targetDialect.arguments(values, targetDialect.columns)...)
		batch++
		if batch == 100 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	actual, targetDigest, err := targetDialect.readAll(ctx, targetTx, nil)
	if err != nil {
		return err
	}
	if actual != count || digest != targetDigest {
		return errors.New("初始目标快照摘要不一致")
	}
	record.Result.SnapshotRows = int64(count)
	journal := databaseCDCJournalName(record.Result.Target)
	if _, err := targetTx.ExecContext(ctx, "INSERT INTO "+journal+" (id,file_name,file_pos,snapshot_rows) VALUES (?,?,?,?)",
		record.Result.ID, record.Result.File, record.Result.Position, record.Result.SnapshotRows); err != nil {
		return err
	}
	record.Result.Status = "unknown"
	if err := s.saveDatabaseCDC(*record); err != nil {
		return err
	}
	return targetTx.Commit()
}

func checkDatabaseCDCSource(ctx context.Context, pool *sql.DB) error {
	var format, image string
	var enabled bool
	if err := pool.QueryRowContext(ctx, "SELECT @@GLOBAL.log_bin, @@GLOBAL.binlog_format, @@GLOBAL.binlog_row_image").Scan(&enabled, &format, &image); err != nil {
		return err
	}
	if !enabled || format != "ROW" || image != "FULL" {
		return errors.New("源 MySQL 需要启用二进制日志并配置 ROW 格式和 FULL 行镜像")
	}
	return nil
}

func readDatabaseCDCPosition(ctx context.Context, conn *sql.Conn, result *DatabaseCDCResult) error {
	rows, err := conn.QueryContext(ctx, "SHOW BINARY LOG STATUS")
	if err != nil {
		rows, err = conn.QueryContext(ctx, "SHOW MASTER STATUS")
	}
	if err != nil {
		return fmt.Errorf("无法读取 MySQL 二进制日志位置: %w", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	if len(columns) < 2 || !rows.Next() {
		return errors.New("MySQL 未返回二进制日志位置")
	}
	dest := make([]any, len(columns))
	for i := range dest {
		dest[i] = new(any)
	}
	dest[0], dest[1] = &result.File, &result.Position
	return rows.Scan(dest...)
}

func databaseCDCLayouts(ctx context.Context, source, target *sql.Tx, record *databaseCDCRecord, initialize bool) (databaseSyncDialect, databaseSyncDialect, error) {
	var empty databaseSyncDialect
	from, to, err := databaseSyncReadLayouts(ctx, source, target, DatabaseMySQL, &record.Result.Source, &record.Result.Target)
	if err != nil {
		return empty, empty, err
	}
	fromID, err := databaseSyncTableIdentity(ctx, source, DatabaseMySQL, record.Result.Source)
	if err != nil {
		return empty, empty, err
	}
	toID, err := databaseSyncTableIdentity(ctx, target, DatabaseMySQL, record.Result.Target)
	if err != nil {
		return empty, empty, err
	}
	if fromID == toID {
		return empty, empty, errors.New("增量同步需要不同的源表和目标表")
	}
	signature := databaseSyncLayoutSignature(from, to)
	if initialize {
		record.SourceIdentity, record.TargetIdentity, record.LayoutSignature = fromID, toID, signature
	} else if record.SourceIdentity != fromID || record.TargetIdentity != toID || record.LayoutSignature != signature {
		return empty, empty, errDatabaseCDCSchema
	}
	targetCols := comparisonColumnMap(to.structure.Columns)
	if len(from.structure.Columns) != len(targetCols) {
		return empty, empty, errDatabaseCDCSchema
	}
	keys := databasePageKey(from.structure)
	if len(keys) == 0 || !slices.Equal(keys, databasePageKey(to.structure)) {
		return empty, empty, errors.New("两端需要同名的非空唯一键")
	}
	columns := make([]string, 0, len(from.structure.Columns))
	for _, column := range from.structure.Columns {
		other := targetCols[column.Name]
		meta := from.metadata[column.Name]
		if column.Type != other.Type || column.Nullable != other.Nullable || meta != to.metadata[column.Name] {
			return empty, empty, errDatabaseCDCSchema
		}
		switch meta.dataType {
		case "tinyint", "smallint", "mediumint", "int", "bigint", "varchar", "char", "text", "tinytext", "mediumtext", "longtext", "binary", "varbinary", "blob", "tinyblob", "mediumblob", "longblob", "decimal":
		default:
			return empty, empty, fmt.Errorf("增量试点尚未验证列 %q 的数据类型 %s", column.Name, column.Type)
		}
		if strings.Contains(column.Type, " unsigned") {
			return empty, empty, fmt.Errorf("增量试点暂不支持无符号列 %q", column.Name)
		}
		columns = append(columns, column.Name)
	}
	if initialize {
		record.Columns, record.Keys = columns, keys
	}
	return databaseCDCDialect(record.Result.Source, record, from.structure), databaseCDCDialect(record.Result.Target, record, to.structure), nil
}

func databaseCDCDialect(endpoint DatabaseCompareEndpoint, record *databaseCDCRecord, structure DatabaseTableStructure) databaseSyncDialect {
	keys, columns := make([]DatabaseCompareMapping, len(record.Keys)), make([]DatabaseCompareMapping, len(record.Columns))
	for i, key := range record.Keys {
		keys[i] = DatabaseCompareMapping{Source: key, Target: key}
	}
	for i, col := range record.Columns {
		columns[i] = DatabaseCompareMapping{Source: col, Target: col}
	}
	return newDatabaseSyncDialect(DatabaseMySQL, endpoint, keys, columns, structure)
}

func databaseCDCJournalName(endpoint DatabaseCompareEndpoint) string {
	endpoint.Table = databaseCDCJournal
	return databaseSyncQualified(DatabaseMySQL, endpoint)
}

func createDatabaseCDCJournal(ctx context.Context, pool *sql.DB, target DatabaseCompareEndpoint) error {
	_, err := pool.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+databaseCDCJournalName(target)+` (
		id VARCHAR(36) PRIMARY KEY, file_name VARCHAR(255) NOT NULL, file_pos BIGINT UNSIGNED NOT NULL,
		snapshot_rows BIGINT NOT NULL, applied_transactions BIGINT NOT NULL DEFAULT 0, applied_rows BIGINT NOT NULL DEFAULT 0,
		event_timestamp BIGINT NOT NULL DEFAULT 0) ENGINE=InnoDB`)
	return err
}

func readDatabaseCDCCheckpoint(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, record *databaseCDCRecord, lock bool) error {
	statement := "SELECT file_name,file_pos,snapshot_rows,applied_transactions,applied_rows,event_timestamp FROM " + databaseCDCJournalName(record.Result.Target) + " WHERE id=?"
	if lock {
		statement += " FOR UPDATE"
	}
	var timestamp int64
	result := &record.Result
	err := query.QueryRowContext(ctx, statement, result.ID).Scan(&result.File, &result.Position, &result.SnapshotRows, &result.AppliedTransactions, &result.AppliedRows, &timestamp)
	if timestamp > 0 {
		result.LagSeconds = max(0, time.Now().Unix()-timestamp)
	}
	return err
}

var errDatabaseCDCSchema = errors.New("表结构变更，需要重新初始化")
