package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

type DatabaseStatementResult struct {
	SQL         string              `json:"sql"`
	Line        int                 `json:"line"`
	Column      int                 `json:"column"`
	Error       string              `json:"error,omitempty"`
	ErrorLine   int                 `json:"errorLine,omitempty"`
	ErrorColumn int                 `json:"errorColumn,omitempty"`
	Result      DatabaseQueryResult `json:"result"`
}

type databaseSQLSpan struct{ start, end, first int }

var mysqlErrorLine = regexp.MustCompile(`(?i) at line (\d+)$`)

// Split only at top-level statement delimiters. The server's prepared statement
// parser still validates each resulting statement before it can execute.
func splitDatabaseSQL(source, engine, mysqlMode string, pgBackslash bool) []databaseSQLSpan {
	mysql := isMySQLDatabase(engine)
	ansi := strings.Contains(","+mysqlMode+",", ",ANSI_QUOTES,")
	backslash := !strings.Contains(","+mysqlMode+",", ",NO_BACKSLASH_ESCAPES,")
	var spans []databaseSQLSpan
	start, first := 0, -1
	for i := 0; i < len(source); {
		c := source[i]
		if isDatabaseSQLSpace(c) {
			i++
			continue
		}
		if strings.HasPrefix(source[i:], "--") && (!mysql || i+2 == len(source) || isDatabaseSQLSpace(source[i+2])) || mysql && c == '#' {
			end := strings.IndexAny(source[i:], "\r\n")
			if end < 0 {
				break
			}
			i += end + 1
			continue
		}
		if strings.HasPrefix(source[i:], "/*") {
			end := endDatabaseBlockComment(source, i, engine == DatabasePostgres)
			// Executable comments must reach the existing read-only validator.
			if mysql && (strings.HasPrefix(source[i:], "/*!") || strings.HasPrefix(source[i:], "/*M!")) && first < 0 {
				first = i
			}
			if end < 0 {
				if first < 0 {
					first = i
				}
				break
			}
			i = end
			continue
		}
		if c == ';' {
			if first >= 0 {
				spans = append(spans, databaseSQLSpan{start, i, first})
			}
			i++
			start, first = i, -1
			continue
		}
		if first < 0 {
			first = i
		}
		if c == '\'' || c == '"' || c == '`' && (mysql || engine == DatabaseSQLite) {
			escapes := mysql && backslash && (c == '\'' || c == '"' && !ansi)
			if engine == DatabasePostgres && c == '\'' {
				escapes = pgBackslash || i > 0 && (source[i-1] == 'E' || source[i-1] == 'e') && (i == 1 || !isDatabaseSQLWordByte(source[i-2]))
			}
			end := endDatabaseSQLQuote(source, i, c, escapes)
			if end < 0 {
				break
			}
			i = end
			continue
		}
		if engine == DatabaseSQLite && c == '[' {
			end := strings.IndexByte(source[i+1:], ']')
			if end < 0 {
				break
			}
			i += end + 2
			continue
		}
		if engine == DatabasePostgres && c == '$' && (i == 0 || !isDatabaseSQLWordByte(source[i-1])) {
			end := i + 1
			for end < len(source) && source[end] != '$' && isDatabaseSQLWordByte(source[end]) {
				end++
			}
			if end < len(source) && source[end] == '$' && (end == i+1 || source[i+1] < '0' || source[i+1] > '9') {
				tag := source[i : end+1]
				close := strings.Index(source[end+1:], tag)
				if close < 0 {
					break
				}
				i = end + 1 + close + len(tag)
				continue
			}
		}
		i++
	}
	if first >= 0 {
		spans = append(spans, databaseSQLSpan{start, len(source), first})
	}
	return spans
}

// CodeMirror positions are UTF-16 code units. Reject offsets within a surrogate pair.
func databaseEditorByteOffset(source string, offset int) int {
	for index, value := range source {
		if offset == 0 {
			return index
		}
		offset--
		if value > 0xffff {
			offset--
		}
		if offset < 0 {
			return -1
		}
	}
	if offset == 0 {
		return len(source)
	}
	return -1
}

func databaseSQLLocation(source string, offset int) (int, int) {
	prefix := source[:offset]
	return strings.Count(prefix, "\n") + 1, utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:]) + 1
}

func runDatabaseEditorQuery(ctx context.Context, tx databaseReader, engine string, input DatabaseQueryInput) (DatabaseQueryResult, error) {
	if len(input.SQL) > databaseMaxSQLBytes {
		return DatabaseQueryResult{}, errors.New("SQL 超过 1 MiB")
	}
	from, to := databaseEditorByteOffset(input.SQL, input.From), databaseEditorByteOffset(input.SQL, input.To)
	if from < 0 || to < from {
		return DatabaseQueryResult{}, errors.New("SQL 选区无效")
	}
	var mysqlMode, pgMode string
	if isMySQLDatabase(engine) {
		if err := tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mysqlMode); err != nil {
			return DatabaseQueryResult{}, err
		}
	} else if engine == DatabasePostgres {
		if err := tx.QueryRowContext(ctx, "SHOW standard_conforming_strings").Scan(&pgMode); err != nil {
			return DatabaseQueryResult{}, err
		}
	}
	base, source := 0, input.SQL
	if from != to {
		base, source = from, input.SQL[from:to]
	}
	spans := splitDatabaseSQL(source, engine, mysqlMode, pgMode == "off")
	if from == to && len(spans) > 0 {
		// Between statements, the next statement is current (or the final one at EOF).
		chosen := spans[len(spans)-1]
		for _, span := range spans {
			if from <= span.end {
				chosen = span
				break
			}
		}
		spans = []databaseSQLSpan{chosen}
	}
	if len(spans) == 0 {
		return DatabaseQueryResult{}, errors.New("请输入一条 SQL 语句")
	}
	if len(spans) > 32 {
		return DatabaseQueryResult{}, errors.New("一次最多执行 32 条 SQL 语句")
	}
	result := DatabaseQueryResult{}
	bytesLeft := databaseMaxResultBytes
	for _, span := range spans {
		raw := source[span.start:span.end]
		statement := strings.TrimSpace(raw)
		start := base + span.start + strings.Index(raw, statement)
		line, column := databaseSQLLocation(input.SQL, start)
		entry := DatabaseStatementResult{SQL: statement, Line: line, Column: column}
		started := time.Now()
		executed := statement
		var err error
		if input.Explain {
			executed, err = databaseExplainSQL(statement, engine)
		}
		if err == nil {
			if conn, ok := tx.(*sql.Conn); ok && input.Explain && isMySQLDatabase(engine) {
				entry.Result, err = executeMySQLPlan(ctx, conn, engine, mysqlMode, executed, source[span.first:span.end], input.Limit)
			} else {
				entry.Result, err = executeDatabaseReadSQL(ctx, tx, engine, mysqlMode, executed, input.Limit, len(spans) > 1)
			}
		}
		entry.Result.DurationMS = time.Since(started).Milliseconds()
		if err != nil {
			entry.Error = err.Error()
			entry.ErrorLine, entry.ErrorColumn = line, column
			var pgError *pgconn.PgError
			if errors.As(err, &pgError) && pgError.Position > 0 {
				pos := int(pgError.Position) - 1 - utf8.RuneCountInString(executed[:len(executed)-len(statement)])
				for index := range statement {
					if pos == 0 {
						entry.ErrorLine, entry.ErrorColumn = databaseSQLLocation(input.SQL, start+index)
						pos = -1
						break
					}
					pos--
				}
				if pos == 0 {
					entry.ErrorLine, entry.ErrorColumn = databaseSQLLocation(input.SQL, start+len(statement))
				}
			}
			var mysqlError *mysql.MySQLError
			if errors.As(err, &mysqlError) {
				if match := mysqlErrorLine.FindStringSubmatch(mysqlError.Message); len(match) == 2 {
					if relative, err := strconv.Atoi(match[1]); err == nil && relative > 1 && relative <= strings.Count(statement, "\n")+1 {
						entry.ErrorLine, entry.ErrorColumn = line+relative-1, 1
					}
				}
			}
		}
		encoded, _ := json.Marshal(entry)
		if len(encoded) > bytesLeft {
			entry.Result = DatabaseQueryResult{DurationMS: entry.Result.DurationMS}
			entry.Error = "结果超过本次查询大小限制"
		}
		result.Results = append(result.Results, entry)
		bytesLeft -= len(encoded)
		// A failed statement can abort the transaction. Preserve prior results.
		if entry.Error != "" || ctx.Err() != nil {
			break
		}
	}
	return result, nil
}

func databaseExplainSQL(statement, engine string) (string, error) {
	switch {
	case isMySQLDatabase(engine):
		return "EXPLAIN FORMAT=JSON " + statement, nil
	case engine == DatabasePostgres:
		return "EXPLAIN (FORMAT JSON, ANALYZE FALSE) " + statement, nil
	default:
		return "", errors.New("此数据库不支持执行计划预览")
	}
}

// Only EXPLAIN generated by the editor reaches this function. MySQL requires
// a read-write transaction for DML plans even though EXPLAIN does not execute
// the target DML. Keep SELECT plans read-only and always roll back.
func executeMySQLPlan(ctx context.Context, conn *sql.Conn, engine, mysqlMode, explain, target string, limit int) (DatabaseQueryResult, error) {
	end := 0
	for end < len(target) && isDatabaseSQLWordByte(target[end]) {
		end++
	}
	command := strings.ToUpper(target[:end])
	if err := validateDatabaseSQL(explain, engine, mysqlMode, true); err != nil {
		return DatabaseQueryResult{}, err
	}
	// WITH may introduce either a SELECT or DML. Try its plan in a read-only
	// transaction first, and retry only the server's read-only DML rejection.
	writable := command == "UPDATE" || command == "DELETE" || command == "INSERT" || command == "REPLACE"
	result, err := executeMySQLPlanTransaction(ctx, conn, explain, limit, !writable)
	var mysqlError *mysql.MySQLError
	if command == "WITH" && errors.As(err, &mysqlError) && mysqlError.Number == 1792 {
		return executeMySQLPlanTransaction(ctx, conn, explain, limit, false)
	}
	return result, err
}

func executeMySQLPlanTransaction(ctx context.Context, conn *sql.Conn, explain string, limit int, readOnly bool) (DatabaseQueryResult, error) {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	defer tx.Rollback()
	return executeDatabasePreparedSQL(ctx, tx, explain, limit, true)
}
