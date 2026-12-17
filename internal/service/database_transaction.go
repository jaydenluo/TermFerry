package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

type databaseManualTransaction struct {
	mu       sync.Mutex
	database string
	state    string
	tx       *sql.Tx
	pool     *sql.DB
	cancel   context.CancelFunc
}

func (s *Service) runDatabaseTransaction(ctx context.Context, workspaceID string, input DatabaseQueryInput) (DatabaseQueryResult, error) {
	if input.TransactionID == "" || len(input.TransactionID) > 100 || input.Database == "" || input.Explain {
		return DatabaseQueryResult{}, errors.New("事务标识或目标数据库无效")
	}
	ws, err := s.getDatabaseWorkspace(workspaceID)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	ws.database.mu.Lock()
	session := ws.database.sessions[input.ConnectionID]
	if session == nil || session.ctx.Err() != nil {
		ws.database.mu.Unlock()
		if input.TransactionAction == "abandon" {
			return DatabaseQueryResult{TransactionState: "idle"}, nil
		}
		return DatabaseQueryResult{}, errors.New("数据库连接已断开，事务状态未知")
	}
	if session.profile.ReadOnly && input.TransactionAction != "rollback" && input.TransactionAction != "abandon" {
		ws.database.mu.Unlock()
		return DatabaseQueryResult{}, errDatabaseProfileReadOnly
	}
	engine := session.profile.Engine
	if !isMySQLDatabase(engine) && engine != DatabasePostgres {
		ws.database.mu.Unlock()
		return DatabaseQueryResult{}, errors.New("此数据库不支持手动事务")
	}
	transaction := session.transactions[input.TransactionID]
	if input.TransactionAction == "begin" && transaction == nil {
		if len(session.transactions) >= 16 {
			ws.database.mu.Unlock()
			return DatabaseQueryResult{}, errors.New("此连接最多打开 16 个手动事务")
		}
		if session.transactions == nil {
			session.transactions = make(map[string]*databaseManualTransaction)
		}
		transaction = &databaseManualTransaction{database: input.Database, state: "starting"}
		transaction.mu.Lock()
		session.transactions[input.TransactionID] = transaction
		ws.database.mu.Unlock()
		defer transaction.mu.Unlock()
		profile := session.profile
		profile.Database = input.Database
		lifetime, cancel := context.WithCancel(session.ctx)
		transaction.cancel = cancel
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		transaction.pool, err = s.newDatabasePool(lifetime, workspaceID, ws, profile, session.password)
		if err == nil {
			transaction.tx, err = transaction.pool.BeginTx(lifetime, nil)
		}
		if err != nil || ctx.Err() != nil || lifetime.Err() != nil {
			transaction.finish("idle")
			ws.database.mu.Lock()
			delete(session.transactions, input.TransactionID)
			ws.database.mu.Unlock()
			if err == nil {
				err = context.Canceled
			}
			return DatabaseQueryResult{TransactionState: "idle", TransactionError: err.Error()}, nil
		}
		transaction.state = "active"
		// A disconnected workspace cancels the dedicated socket and releases the pool.
		context.AfterFunc(lifetime, func() {
			transaction.mu.Lock()
			defer transaction.mu.Unlock()
			if transaction.state == "active" || transaction.state == "failed" {
				transaction.finish("unknown")
			}
		})
		return DatabaseQueryResult{TransactionState: "active"}, nil
	}
	ws.database.mu.Unlock()
	if transaction == nil && input.TransactionAction == "abandon" {
		return DatabaseQueryResult{TransactionState: "idle"}, nil
	}
	if transaction == nil || transaction.database != input.Database {
		return DatabaseQueryResult{}, errors.New("事务不存在或目标数据库不匹配，请核对执行状态")
	}
	if !transaction.mu.TryLock() {
		return DatabaseQueryResult{}, errors.New("此事务正在执行操作")
	}
	defer transaction.mu.Unlock()
	result := DatabaseQueryResult{TransactionState: transaction.state}
	if input.TransactionAction == "abandon" {
		transaction.finish("idle")
		ws.database.mu.Lock()
		delete(session.transactions, input.TransactionID)
		ws.database.mu.Unlock()
		return DatabaseQueryResult{TransactionState: "idle"}, nil
	}
	if transaction.state != "active" && transaction.state != "failed" {
		return result, errors.New("事务已结束或状态未知，请核对数据库")
	}
	switch input.TransactionAction {
	case "execute":
		if transaction.state != "active" {
			return result, errors.New("事务需要回滚后重新开始")
		}
		result = executeManualDatabaseSQL(ctx, transaction, engine, input)
	case "commit", "rollback":
		if input.TransactionAction == "commit" && transaction.state != "active" {
			return result, errors.New("事务需要回滚")
		}
		// Commit/Rollback themselves have no context argument. Cancel the pinned
		// transport if the request expires. An interrupted commit is ambiguous.
		stop := context.AfterFunc(ctx, transaction.cancel)
		if input.TransactionAction == "commit" {
			err = transaction.tx.Commit()
		} else {
			err = transaction.tx.Rollback()
		}
		stop()
		state := "idle"
		if err != nil {
			state = "unknown"
			result.TransactionError = "事务结束状态未知，请核对数据库，避免重复写入：" + err.Error()
		}
		transaction.finish(state)
		result.TransactionState = state
		ws.database.mu.Lock()
		delete(session.transactions, input.TransactionID)
		ws.database.mu.Unlock()
	default:
		return result, errors.New("无效事务操作")
	}
	return result, nil
}

func (transaction *databaseManualTransaction) finish(state string) {
	transaction.state = state
	transaction.cancel()
	if transaction.pool != nil {
		_ = transaction.pool.Close()
	}
}

func executeManualDatabaseSQL(ctx context.Context, transaction *databaseManualTransaction, engine string, input DatabaseQueryInput) DatabaseQueryResult {
	result := DatabaseQueryResult{TransactionState: transaction.state}
	fail := func(err error) DatabaseQueryResult {
		transaction.state = "failed"
		var socketError net.Error
		var pgError *pgconn.PgError
		var mysqlError *mysql.MySQLError
		if ctx.Err() != nil || errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrTxDone) || errors.Is(err, io.EOF) || errors.Is(err, mysql.ErrInvalidConn) || errors.As(err, &socketError) || (errors.As(err, &pgError) && strings.HasPrefix(pgError.Code, "08")) || (errors.As(err, &mysqlError) && (mysqlError.Number == 2006 || mysqlError.Number == 2013)) {
			transaction.finish("unknown")
		}
		result.TransactionState = transaction.state
		result.TransactionError = err.Error()
		return result
	}
	if len(input.SQL) > databaseMaxSQLBytes {
		result.TransactionError = "SQL 超过 1 MiB"
		return result
	}
	from, to := databaseEditorByteOffset(input.SQL, input.From), databaseEditorByteOffset(input.SQL, input.To)
	if from < 0 || to < from {
		result.TransactionError = "SQL 选区无效"
		return result
	}
	var mysqlMode, pgMode string
	if isMySQLDatabase(engine) {
		if err := transaction.tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mysqlMode); err != nil {
			return fail(err)
		}
	} else if err := transaction.tx.QueryRowContext(ctx, "SHOW standard_conforming_strings").Scan(&pgMode); err != nil {
		return fail(err)
	}
	base, source := 0, input.SQL
	if to > from {
		base, source = from, input.SQL[from:to]
	}
	spans := splitDatabaseSQL(source, engine, mysqlMode, pgMode == "off")
	if from == to && len(spans) > 0 {
		chosen := spans[len(spans)-1]
		for _, span := range spans {
			if from <= span.end {
				chosen = span
				break
			}
		}
		spans = []databaseSQLSpan{chosen}
	}
	if len(spans) == 0 || len(spans) > 32 {
		result.TransactionError = "请选择 1 至 32 条 SQL 语句"
		return result
	}
	// Validate the whole selection before executing anything. In particular,
	// MySQL DDL, SET autocommit, LOCK TABLES, etc. can implicitly commit.
	commands := make([]string, len(spans))
	for i, span := range spans {
		statement := source[span.first:span.end]
		end := 0
		for end < len(statement) && isDatabaseSQLWordByte(statement[end]) {
			end++
		}
		command := strings.ToUpper(statement[:end])
		switch command {
		case "INSERT", "UPDATE", "DELETE":
			if isMySQLDatabase(engine) && (strings.Contains(statement, "/*!") || strings.Contains(statement, "/*M!")) {
				result.TransactionError = "手动事务不支持 MySQL 可执行注释"
				return result
			}
		case "SELECT", "SHOW", "DESCRIBE", "DESC", "TABLE", "VALUES":
			if err := validateDatabaseReadSQL(statement, engine, mysqlMode); err != nil {
				result.TransactionError = err.Error()
				return result
			}
		default:
			result.TransactionError = fmt.Sprintf("手动事务不支持 %s。仅支持查询及 INSERT、UPDATE、DELETE，避免隐式提交。", command)
			return result
		}
		commands[i] = command
	}
	bytesLeft := databaseMaxResultBytes
	for i, span := range spans {
		statement := strings.TrimSpace(source[span.first:span.end])
		line, column := databaseSQLLocation(input.SQL, base+span.first)
		entry := DatabaseStatementResult{SQL: statement, Line: line, Column: column}
		started := time.Now()
		var err error
		switch commands[i] {
		case "INSERT", "UPDATE", "DELETE":
			var prepared *sql.Stmt
			prepared, err = transaction.tx.PrepareContext(ctx, statement)
			if err == nil {
				var outcome sql.Result
				outcome, err = prepared.ExecContext(ctx)
				_ = prepared.Close()
				if err == nil {
					var count int64
					count, err = outcome.RowsAffected()
					entry.Result.AffectedRows = &count
				}
			}
		default:
			entry.Result, err = executeDatabasePreparedSQL(ctx, transaction.tx, statement, input.Limit, len(spans) > 1)
		}
		entry.Result.DurationMS = time.Since(started).Milliseconds()
		if err != nil {
			entry.Error = err.Error()
			entry.ErrorLine, entry.ErrorColumn = line, column
		}
		encoded, _ := json.Marshal(entry)
		if err == nil && len(encoded) > bytesLeft {
			entry.Result.Rows = nil
			entry.Result.Truncated = true
			result.Results = append(result.Results, entry)
			result.TransactionError = "结果超过本次查询大小限制，后续语句未执行"
			return result
		}
		bytesLeft -= len(encoded)
		result.Results = append(result.Results, entry)
		if err != nil {
			return fail(err)
		}
	}
	return result
}
