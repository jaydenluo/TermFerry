package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Accept single-target DML. A transaction cannot undo writes to MyISAM
// tables. Reject multi-table statements instead of checking only one table.
const mysqlImportName = "(?:`(?:[^`]|\x60\x60)+`|[a-zA-Z0-9_$\u0080-\uffff]+)"

var mysqlImportTarget = regexp.MustCompile(`(?i)^(INSERT(?:\s+(?:LOW_PRIORITY|HIGH_PRIORITY|IGNORE))*\s+INTO|UPDATE(?:\s+(?:LOW_PRIORITY|IGNORE))*|DELETE(?:\s+(?:LOW_PRIORITY|QUICK|IGNORE))*\s+FROM)\s+(?:(` + mysqlImportName + `)\s*\.\s*)?(` + mysqlImportName + `)`)

func checkMySQLImportTarget(ctx context.Context, tx *sql.Tx, statement, database string, checked map[string]bool) error {
	m := mysqlImportTarget.FindStringSubmatch(statement)
	unsupported := errors.New("SQL 导入仅支持当前数据库中可确认目标的单表 INSERT INTO、UPDATE SET 或 DELETE FROM")
	if m == nil {
		return unsupported
	}
	// Parse the clause separately: a single regex can backtrack into the
	// table name and mistake its suffix ("...SET") for the next keyword.
	tail := strings.TrimLeft(statement[len(m[0]):], " \t\n\r\v\f")
	end := 0
	for end < len(tail) && isDatabaseSQLWordByte(tail[end]) {
		end++
	}
	if end == 0 && len(tail) != 0 {
		end = 1
	}
	keyword, clause := strings.ToUpper(strings.Fields(m[1])[0]), strings.ToUpper(tail[:end])
	if keyword == "UPDATE" && clause != "SET" ||
		keyword == "DELETE" && clause != "" && clause != "WHERE" && clause != "ORDER" && clause != "LIMIT" ||
		keyword == "INSERT" && clause != "(" && clause != "VALUES" && clause != "VALUE" && clause != "SET" && clause != "SELECT" {
		return unsupported
	}
	unquote := func(name string) string {
		if strings.HasPrefix(name, "`") {
			return strings.ReplaceAll(name[1:len(name)-1], "``", "`")
		}
		return name
	}
	if m[2] != "" && unquote(m[2]) != database {
		return unsupported
	}
	table := unquote(m[3])
	if checked[table] {
		return nil
	}
	// Keep a metadata lock until the transaction ends, including the interval
	// between verifying the engine and executing the DML.
	qualified := quoteDatabaseIdentifier(DatabaseMySQL, database) + "." + quoteDatabaseIdentifier(DatabaseMySQL, table)
	rows, err := tx.QueryContext(ctx, "SELECT 1 FROM "+qualified+" LIMIT 0")
	if err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	var valid bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND TABLE_TYPE='BASE TABLE' AND ENGINE='InnoDB')", database, table).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("仅可导入支持事务回滚的 InnoDB 表：%s", table)
	}
	checked[table] = true
	return nil
}

func checkImportWarnings(ctx context.Context, tx *sql.Tx) error {
	var warnings int
	if err := tx.QueryRowContext(ctx, "SHOW COUNT(*) WARNINGS").Scan(&warnings); err != nil {
		return err
	}
	if warnings != 0 {
		return errors.New("数据库写入时产生警告，已取消导入，请检查字段长度、类型及精度")
	}
	return nil
}
