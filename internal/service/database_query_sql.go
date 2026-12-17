package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func runDatabaseQuery(ctx context.Context, tx databaseReader, engine string, input DatabaseQueryInput) (DatabaseQueryResult, error) {
	statement := strings.TrimSpace(input.SQL)
	if statement == "" || len(statement) > databaseMaxSQLBytes {
		return DatabaseQueryResult{}, errors.New("请输入一条不超过 1 MiB 的 SQL 语句")
	}
	var mysqlMode string
	if isMySQLDatabase(engine) {
		if err := tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mysqlMode); err != nil {
			return DatabaseQueryResult{}, err
		}
	}
	return executeDatabaseReadSQL(ctx, tx, engine, mysqlMode, statement, input.Limit, false)
}

func executeDatabaseReadSQL(ctx context.Context, tx databaseReader, engine, mysqlMode, statement string, limit int, batch bool) (DatabaseQueryResult, error) {
	if err := validateDatabaseReadSQL(statement, engine, mysqlMode); err != nil {
		return DatabaseQueryResult{}, err
	}
	return executeDatabasePreparedSQL(ctx, tx, statement, limit, batch)
}

func executeDatabasePreparedSQL(ctx context.Context, tx databaseReader, statement string, limit int, batch bool) (DatabaseQueryResult, error) {
	started := time.Now()
	// The native prepared statement parser enforces single-statement execution.
	prepared, err := tx.PrepareContext(ctx, statement)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	defer prepared.Close()
	result, err := collectDatabaseRows(ctx, dbPageSize(limit), batch, func(ctx context.Context, _ string, args ...any) (*sql.Rows, error) {
		return prepared.QueryContext(ctx, args...)
	}, statement)
	result.DurationMS = time.Since(started).Milliseconds()
	return result, err
}

func validateDatabaseReadSQL(statement, engine, mysqlMode string) error {
	return validateDatabaseSQL(statement, engine, mysqlMode, false)
}

// A generated EXPLAIN FORMAT=JSON can contain INSERT INTO, while ordinary
// queries must still reject INTO (including assignment to session variables).
func validateDatabaseSQL(statement, engine, mysqlMode string, generatedPlan bool) error {
	mysql := isMySQLDatabase(engine)
	ansiQuotes := false
	backslashEscapes := true
	for mode := range strings.SplitSeq(mysqlMode, ",") {
		switch mode {
		case "ANSI_QUOTES":
			ansiQuotes = true
		case "NO_BACKSLASH_ESCAPES":
			backslashEscapes = false
		}
	}
	hasCommand := false
	for i := 0; i < len(statement); {
		switch {
		case isDatabaseSQLSpace(statement[i]):
			i++
		case strings.HasPrefix(statement[i:], "--") && (!mysql || i+2 == len(statement) || isDatabaseSQLSpace(statement[i+2])) || mysql && statement[i] == '#':
			end := strings.IndexAny(statement[i:], "\r\n")
			if end < 0 {
				i = len(statement)
			} else {
				i += end + 1
			}
		case strings.HasPrefix(statement[i:], "/*"):
			if mysql && (strings.HasPrefix(statement[i:], "/*!") || strings.HasPrefix(statement[i:], "/*M!")) {
				return errors.New("只读 SQL 不支持 MySQL 可执行注释")
			}
			end := endDatabaseBlockComment(statement, i, !mysql)
			if end < 0 {
				return errors.New("SQL 块注释未闭合")
			}
			i = end
		case isDatabaseSQLWordByte(statement[i]):
			start := i
			for i < len(statement) && isDatabaseSQLWordByte(statement[i]) {
				i++
			}
			word := statement[start:i]
			if !hasCommand {
				switch strings.ToUpper(word) {
				case "SELECT", "WITH", "TABLE", "VALUES", "SHOW", "EXPLAIN", "DESCRIBE", "DESC":
					hasCommand = true
				default:
					return errors.New("只读 SQL 面板仅支持查询语句")
				}
				if !mysql {
					return nil
				}
			} else if !generatedPlan && strings.EqualFold(word, "INTO") || strings.EqualFold(word, "OUTFILE") || strings.EqualFold(word, "DUMPFILE") {
				return errors.New("只读 SQL 不支持 MySQL INTO、OUTFILE 或 DUMPFILE 子句")
			}
		case hasCommand && (statement[i] == '\'' || statement[i] == '"' || statement[i] == '`'):
			quote := statement[i]
			backslash := backslashEscapes && (quote == '\'' || quote == '"' && !ansiQuotes)
			end := endDatabaseSQLQuote(statement, i, quote, backslash)
			if end < 0 {
				return errors.New("SQL 引用未闭合")
			}
			i = end
		default:
			if !hasCommand {
				return errors.New("只读 SQL 面板仅支持查询语句")
			}
			i++
		}
	}
	if !hasCommand {
		return errors.New("请输入一条 SQL 语句")
	}
	return nil
}

func isDatabaseSQLSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n' || value == '\r' || value == '\v' || value == '\f'
}

func isDatabaseSQLWordByte(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '_' || value == '$' || value >= 128
}

func endDatabaseBlockComment(statement string, start int, nested bool) int {
	depth := 1
	for i := start + 2; i+1 < len(statement); i++ {
		if strings.HasPrefix(statement[i:], "*/") {
			depth--
			if depth == 0 {
				return i + 2
			}
			i++
		} else if nested && strings.HasPrefix(statement[i:], "/*") {
			depth++
			i++
		}
	}
	return -1
}

func endDatabaseSQLQuote(statement string, start int, quote byte, backslash bool) int {
	for i := start + 1; i < len(statement); i++ {
		if statement[i] == '\\' && backslash {
			i++
		} else if statement[i] == quote {
			if i+1 == len(statement) || statement[i+1] != quote {
				return i + 1
			}
			i++
		}
	}
	return -1
}
