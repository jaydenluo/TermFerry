package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/replication"
	"github.com/google/uuid"
)

func (s *Service) PollDatabaseCDC(ctx context.Context, input DatabaseCDCPollInput) (DatabaseCDCResult, error) {
	if _, err := uuid.Parse(input.ID); err != nil {
		return DatabaseCDCResult{}, errors.New("增量同步任务 ID 无效")
	}
	lock := s.dataDir + ":" + input.ID
	if _, loaded := databaseCDCRunning.LoadOrStore(lock, struct{}{}); loaded {
		return DatabaseCDCResult{}, errors.New("增量同步任务正在读取")
	}
	defer databaseCDCRunning.Delete(lock)
	record, err := s.loadDatabaseCDC(input.ID)
	if err != nil {
		return record.Result, err
	}
	if input.SourceWorkspaceID != "" {
		record.Result.Source.WorkspaceID = input.SourceWorkspaceID
	}
	if input.TargetWorkspaceID != "" {
		record.Result.Target.WorkspaceID = input.TargetWorkspaceID
	}
	session, err := s.databaseCDCOpen(ctx, &record, false)
	if err != nil {
		return record.Result, err
	}
	defer session.close()
	if err := readDatabaseCDCCheckpoint(session.ctx, session.target, &record, false); err != nil {
		record.Result.Status, record.Result.Error = "reinitialize", "目标端找不到已确认的初始化检查点"
		return record.Result, nil
	}
	record.Result.Status, record.Result.Error = "ready", ""
	err = s.consumeDatabaseCDC(session, &record, clampDatabaseCDC(input.MaxTransactions, 100, 1000), time.Duration(clampDatabaseCDC(input.WaitSeconds, 3, 30))*time.Second)
	if err != nil {
		record.Result.Error = sanitizeDorisText(err.Error(), session.profile.password)
		switch {
		case errors.Is(err, errDatabaseCDCSchema), errors.Is(err, errDatabaseCDCExpired):
			record.Result.Status = "reinitialize"
		case errors.Is(err, errDatabaseCDCConflict):
			record.Result.Status = "conflict"
		default:
			record.Result.Status = "paused"
		}
	}
	return record.Result, s.saveDatabaseCDC(record)
}

func clampDatabaseCDC(value, defaultValue, maxValue int) int {
	if value <= 0 {
		return defaultValue
	}
	return min(value, maxValue)
}

func (s *Service) consumeDatabaseCDC(session databaseCDCSession, record *databaseCDCRecord, maxTransactions int, wait time.Duration) error {
	ctx := session.ctx
	if err := checkDatabaseCDCSource(ctx, session.source); err != nil {
		return err
	}
	files, err := databaseCDCBinlogs(ctx, session.source)
	if err != nil {
		return err
	}
	if !slices.Contains(files, record.Result.File) {
		return errDatabaseCDCExpired
	}
	// Fail before opening a stream when the table contract differs from the snapshot.
	if err := validateDatabaseCDCPollLayouts(ctx, session, record); err != nil {
		return err
	}
	config, err := s.databaseCDCStreamConfig(ctx, session.profile, record.Result.Source)
	if err != nil {
		return err
	}
	syncer := replication.NewBinlogSyncer(config)
	defer syncer.Close()
	stream, err := syncer.StartSync(mysql.Position{Name: record.Result.File, Pos: record.Result.Position})
	if err != nil {
		return err
	}
	poll, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var pending []databaseCDCChange
	var pendingBytes int
	file := record.Result.File
	for transactions := 0; transactions < maxTransactions; {
		event, err := stream.GetEvent(poll)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil
		}
		if err != nil {
			return err
		}
		switch content := event.Event.(type) {
		case *replication.RotateEvent:
			if len(pending) > 0 {
				return errDatabaseCDCSchema
			}
			file = string(content.NextLogName)
		case *replication.QueryEvent:
			query := strings.TrimSpace(strings.ToUpper(string(content.Query)))
			switch query {
			case "BEGIN", "COMMIT":
			case "ROLLBACK":
				pending = nil
				pendingBytes = 0
			default:
				// Row-mode DDL cannot be applied as row images. If it mentions
				// the table, hold the checkpoint until the operator reseeds.
				if databaseCDCQueryTouchesSource(content, record.Result.Source) {
					return errDatabaseCDCSchema
				}
			}
		case *replication.RowsEvent:
			if string(content.Table.Schema) != record.Result.Source.Schema || string(content.Table.Table) != record.Result.Source.Table {
				continue
			}
			pendingBytes += len(event.RawData)
			if pendingBytes > 16<<20 || len(pending)+len(content.Rows) > 20000 {
				return errors.New("单个事务超出试点的 16 MiB 或 20000 行限制")
			}
			changes, err := databaseCDCEventChanges(content, len(record.Columns))
			if err != nil {
				return err
			}
			pending = append(pending, changes...)
		case *replication.XIDEvent:
			if len(pending) == 0 {
				continue
			}
			if event.Header.LogPos == 0 {
				return errors.New("MySQL 提交事件没有日志位点")
			}
			if err := applyDatabaseCDCCommit(ctx, session, record, pending, file, event.Header.LogPos, event.Header.Timestamp); err != nil {
				return err
			}
			pending = nil
			pendingBytes = 0
			transactions++
		}
	}
	return nil
}

func (s *Service) databaseCDCStreamConfig(ctx context.Context, source databaseBackupTarget, endpoint DatabaseCompareEndpoint) (replication.BinlogSyncerConfig, error) {
	network, address, err := s.databaseAddress(ctx, endpoint.WorkspaceID, source.workspace, source.profile)
	if err != nil {
		return replication.BinlogSyncerConfig{}, err
	}
	var tlsConfig *tls.Config
	switch source.profile.TLSMode {
	case "require":
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	case "verify-full":
		roots, err := databaseRootCAs(source.profile.TLSRootCA)
		if err != nil {
			return replication.BinlogSyncerConfig{}, err
		}
		tlsConfig = &tls.Config{ServerName: source.profile.TLSServerName, RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return replication.BinlogSyncerConfig{}, err
	}
	serverID := binary.BigEndian.Uint32(random[:]) | 1<<31
	return replication.BinlogSyncerConfig{
		ServerID: serverID, Host: "termferry.invalid", Port: 3306, User: source.profile.Username, Password: source.password, TLSConfig: tlsConfig,
		UseDecimal: true, VerifyChecksum: true, DisableRetrySync: true, ReadTimeout: 10 * time.Second, HeartbeatPeriod: 2 * time.Second, EventCacheCount: 4,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Dialer: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			dialCtx, stop := databaseRequestContext(dialCtx, ctx)
			defer stop()
			remote, err := source.workspace.dialDatabase(dialCtx, network, address)
			if err != nil {
				return nil, err
			}
			return newDatabaseTunnel(ctx, remote, network, address), nil
		},
	}, nil
}

func databaseCDCBinlogs(ctx context.Context, pool *sql.DB) ([]string, error) {
	rows, err := pool.QueryContext(ctx, "SHOW BINARY LOGS")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return nil, errDatabaseCDCExpired
	}
	var files []string
	for rows.Next() {
		dest := make([]any, len(columns))
		for i := range dest {
			dest[i] = new(any)
		}
		var name string
		dest[0] = &name
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		files = append(files, name)
	}
	return files, rows.Err()
}

func databaseCDCQueryTouchesSource(event *replication.QueryEvent, source DatabaseCompareEndpoint) bool {
	query := strings.ToLower(string(event.Query))
	table := strings.ToLower(source.Table)
	if !strings.Contains(query, table) {
		return false
	}
	return string(event.Schema) == source.Schema || strings.Contains(query, strings.ToLower(source.Schema))
}

type databaseCDCChange struct{ before, after [][]byte }

func databaseCDCEventChanges(event *replication.RowsEvent, columns int) ([]databaseCDCChange, error) {
	changes := make([]databaseCDCChange, 0, len(event.Rows))
	values := make([][][]byte, len(event.Rows))
	for i, row := range event.Rows {
		if len(row) != columns || i < len(event.SkippedColumns) && len(event.SkippedColumns[i]) > 0 {
			return nil, errDatabaseCDCSchema
		}
		values[i] = make([][]byte, len(row))
		for j, value := range row {
			switch typed := value.(type) {
			case nil:
			case []byte:
				values[i][j] = bytes.Clone(typed)
			default:
				values[i][j] = []byte(fmt.Sprint(value))
			}
		}
	}
	switch event.Type() {
	case replication.EnumRowsEventTypeInsert:
		for _, row := range values {
			changes = append(changes, databaseCDCChange{after: row})
		}
	case replication.EnumRowsEventTypeDelete:
		for _, row := range values {
			changes = append(changes, databaseCDCChange{before: row})
		}
	case replication.EnumRowsEventTypeUpdate:
		if len(values)%2 != 0 {
			return nil, errDatabaseCDCSchema
		}
		for i := 0; i < len(values); i += 2 {
			changes = append(changes, databaseCDCChange{before: values[i], after: values[i+1]})
		}
	default:
		return nil, errDatabaseCDCSchema
	}
	return changes, nil
}

func validateDatabaseCDCPollLayouts(ctx context.Context, session databaseCDCSession, record *databaseCDCRecord) error {
	source, err := session.source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer source.Rollback()
	target, err := session.target.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer target.Rollback()
	_, _, err = databaseCDCLayouts(ctx, source, target, record, false)
	return err
}

func applyDatabaseCDCCommit(ctx context.Context, session databaseCDCSession, record *databaseCDCRecord, changes []databaseCDCChange, file string, position, timestamp uint32) error {
	source, err := session.source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer source.Rollback()
	target, err := session.target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer target.Rollback()
	latest := *record
	if err := readDatabaseCDCCheckpoint(ctx, target, &latest, true); err != nil {
		return err
	}
	if latest.Result.File != record.Result.File || latest.Result.Position != record.Result.Position {
		return errors.New("另一同步进程已推进检查点")
	}
	_, dialect, err := databaseCDCLayouts(ctx, source, target, record, false)
	if err != nil {
		return err
	}
	for _, change := range changes {
		if err := applyDatabaseCDCChange(ctx, target, dialect, change); err != nil {
			return err
		}
	}
	result, err := target.ExecContext(ctx, "UPDATE "+databaseCDCJournalName(record.Result.Target)+" SET file_name=?,file_pos=?,applied_transactions=applied_transactions+1,applied_rows=applied_rows+?,event_timestamp=? WHERE id=?",
		file, position, len(changes), timestamp, record.Result.ID)
	if err := databaseSyncAffected(result, err, 1); err != nil {
		return err
	}
	if err := target.Commit(); err != nil {
		return fmt.Errorf("目标提交回执丢失，重连后从目标检查点恢复: %w", err)
	}
	record.Result.File, record.Result.Position = file, position
	record.Result.AppliedTransactions++
	record.Result.AppliedRows += int64(len(changes))
	record.Result.LagSeconds = max(0, time.Now().Unix()-int64(timestamp))
	return nil
}

func applyDatabaseCDCChange(ctx context.Context, tx *sql.Tx, dialect databaseSyncDialect, change databaseCDCChange) error {
	row := change.before
	if row == nil {
		row = change.after
	}
	key := make([][]byte, len(dialect.keys))
	for i, name := range dialect.keys {
		key[i] = row[slices.Index(dialect.columns, name)]
	}
	actual, err := dialect.readRow(ctx, tx, key, true)
	if err != nil {
		return err
	}
	if !databaseCDCMatchRow(dialect, actual, change.before) {
		return errDatabaseCDCConflict
	}
	var write sql.Result
	switch {
	case change.before == nil:
		write, err = tx.ExecContext(ctx, dialect.insert(1), dialect.arguments(change.after, dialect.columns)...)
	case change.after == nil:
		write, err = tx.ExecContext(ctx, dialect.delete(), dialect.arguments(key, dialect.keys)...)
	default:
		columns := dialect.quoted(dialect.columns)
		for i := range columns {
			columns[i] += " = ?"
		}
		stmt := "UPDATE " + dialect.relation + " SET " + strings.Join(columns, ", ") + " WHERE " + dialect.where(len(columns)+1)
		write, err = tx.ExecContext(ctx, stmt, append(dialect.arguments(change.after, dialect.columns), dialect.arguments(key, dialect.keys)...)...)
	}
	if err := databaseSyncAffected(write, err, 1); err != nil {
		return err
	}
	if change.after != nil {
		for i, name := range dialect.keys {
			key[i] = change.after[slices.Index(dialect.columns, name)]
		}
	}
	actual, err = dialect.readRow(ctx, tx, key, true)
	if err != nil {
		return err
	}
	if !databaseCDCMatchRow(dialect, actual, change.after) {
		return errDatabaseCDCConflict
	}
	return nil
}

func databaseCDCMatchRow(dialect databaseSyncDialect, left, right [][]byte) bool {
	if len(left) != len(right) || (left == nil) != (right == nil) {
		return false
	}
	for i, a := range left {
		b := right[i]
		if (a == nil) != (b == nil) {
			return false
		}
		if bytes.Equal(a, b) {
			continue
		}
		columnType := strings.ToLower(dialect.types[dialect.columns[i]])
		if !strings.HasPrefix(columnType, "decimal(") {
			return false
		}
		precision, scale := databaseCrossTypeSize(columnType)
		first, firstErr := normalizeDatabaseCrossDecimal(string(a), precision, scale)
		second, secondErr := normalizeDatabaseCrossDecimal(string(b), precision, scale)
		if firstErr != nil || secondErr != nil || first != second {
			return false
		}
	}
	return true
}

func (s *Service) saveDatabaseCDC(record databaseCDCRecord) error {
	if _, err := s.db.SQL().Exec("CREATE TABLE IF NOT EXISTS database_cdc_jobs (id TEXT PRIMARY KEY,payload BLOB NOT NULL)"); err != nil {
		return err
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = s.db.SQL().Exec("INSERT INTO database_cdc_jobs (id,payload) VALUES (?,?) ON CONFLICT (id) DO UPDATE SET payload=excluded.payload", record.Result.ID, payload)
	return err
}

func (s *Service) loadDatabaseCDC(id string) (databaseCDCRecord, error) {
	var record databaseCDCRecord
	var payload []byte
	if err := s.db.SQL().QueryRow("SELECT payload FROM database_cdc_jobs WHERE id=?", id).Scan(&payload); err != nil {
		return record, err
	}
	return record, json.Unmarshal(payload, &record)
}

var (
	errDatabaseCDCConflict = errors.New("目标记录与源变更的旧值不一致，已暂停")
	errDatabaseCDCExpired  = errors.New("源日志位点已过期，需要重新初始化")
)
