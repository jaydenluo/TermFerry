package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type databaseSyncDialect struct {
	shareLock bool
	engine    string
	relation  string
	keys      []string
	columns   []string
	types     map[string]string
}

func newDatabaseSyncDialect(engine string, endpoint DatabaseCompareEndpoint, keys, columns []DatabaseCompareMapping, structure DatabaseTableStructure) databaseSyncDialect {
	_, keyColumns := mappingNames(keys)
	_, valueColumns := mappingNames(columns)
	types := make(map[string]string, len(structure.Columns))
	for _, column := range structure.Columns {
		types[column.Name] = column.Type
	}
	return databaseSyncDialect{engine: engine, relation: databaseSyncQualified(engine, endpoint), keys: keyColumns, columns: valueColumns, types: types}
}

func (dialect databaseSyncDialect) quoted(columns []string) []string {
	result := make([]string, len(columns))
	for i, column := range columns {
		result[i] = quoteDatabaseIdentifier(dialect.engine, column)
	}
	return result
}

func (dialect databaseSyncDialect) placeholders(columns []string, start int) []string {
	result := make([]string, len(columns))
	for i, column := range columns {
		result[i] = databaseSyncPlaceholder(dialect.engine, dialect.types[column], start+i)
	}
	return result
}

func (dialect databaseSyncDialect) where(start int) string {
	left, right := dialect.quoted(dialect.keys), dialect.placeholders(dialect.keys, start)
	for i, column := range left {
		left[i] = column + " = " + right[i]
	}
	return strings.Join(left, " AND ")
}

func (dialect databaseSyncDialect) previewStatements(update, deleteRows bool) []string {
	statements := []string{dialect.insert(1)}
	if update && len(dialect.columns) > len(dialect.keys) {
		statements = append(statements, dialect.update())
	}
	if deleteRows {
		statements = append(statements, dialect.delete())
	}
	return statements
}

func (dialect databaseSyncDialect) insert(rows int) string {
	values := make([]string, rows)
	for i := range values {
		values[i] = "(" + strings.Join(dialect.placeholders(dialect.columns, 1+i*len(dialect.columns)), ", ") + ")"
	}
	return "INSERT INTO " + dialect.relation + " (" + strings.Join(dialect.quoted(dialect.columns), ", ") + ") VALUES " + strings.Join(values, ", ")
}

func (dialect databaseSyncDialect) update() string {
	columns := dialect.nonKeyColumns()
	left, right := dialect.quoted(columns), dialect.placeholders(columns, 1)
	for i, column := range left {
		left[i] = column + " = " + right[i]
	}
	return "UPDATE " + dialect.relation + " SET " + strings.Join(left, ", ") + " WHERE " + dialect.where(len(columns)+1)
}

func (dialect databaseSyncDialect) nonKeyColumns() []string {
	result := make([]string, 0, len(dialect.columns))
	for _, column := range dialect.columns {
		isKey := false
		for _, key := range dialect.keys {
			if key == column {
				isKey = true
				break
			}
		}
		if !isKey {
			result = append(result, column)
		}
	}
	return result
}

func (dialect databaseSyncDialect) updateArguments(values [][]byte, key [][]byte) []any {
	columns := dialect.nonKeyColumns()
	valuesToBind := make([][]byte, 0, len(columns))
	for i, column := range dialect.columns {
		for _, updated := range columns {
			if updated == column {
				valuesToBind = append(valuesToBind, values[i])
				break
			}
		}
	}
	return append(dialect.arguments(valuesToBind, columns), dialect.arguments(key, dialect.keys)...)
}

func (dialect databaseSyncDialect) delete() string {
	return "DELETE FROM " + dialect.relation + " WHERE " + dialect.where(1)
}

func (dialect databaseSyncDialect) arguments(values [][]byte, columns []string) []any {
	return databaseSyncSQLValues(dialect.engine, values, columns, dialect.types)
}

func (dialect databaseSyncDialect) readRow(ctx context.Context, tx *sql.Tx, key [][]byte, lock bool) ([][]byte, error) {
	query := "SELECT " + strings.Join(dialect.quoted(dialect.columns), ", ") + " FROM " + dialect.relation + " WHERE " + dialect.where(1)
	if lock {
		query += " FOR UPDATE"
	} else if dialect.shareLock {
		query += " FOR SHARE"
	}
	rows, err := tx.QueryContext(ctx, query, dialect.arguments(key, dialect.keys)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	values := make([][]byte, len(dialect.columns))
	slots := make([]any, len(values))
	for i := range values {
		slots[i] = &values[i]
	}
	if err := rows.Scan(slots...); err != nil {
		return nil, err
	}
	if rows.Next() {
		return nil, errors.New("同步键匹配到多行")
	}
	return values, rows.Err()
}

func (dialect databaseSyncDialect) writeBatch(ctx context.Context, tx *sql.Tx, operations []databaseSyncIntent, values [][][]byte) error {
	insertRows := make([][]any, 0, len(operations))
	for i, intent := range operations {
		switch intent.Kind {
		case "sourceOnly":
			insertRows = append(insertRows, dialect.arguments(values[i], dialect.columns))
		case "changed":
			if len(dialect.nonKeyColumns()) == 0 {
				return errors.New("只有键列的同步不支持修改键值")
			}
			result, err := tx.ExecContext(ctx, dialect.update(), dialect.updateArguments(values[i], intent.Key)...)
			if err := databaseSyncAffected(result, err, 1); err != nil {
				return err
			}
		case "targetOnly":
			result, err := tx.ExecContext(ctx, dialect.delete(), dialect.arguments(intent.Key, dialect.keys)...)
			if err := databaseSyncAffected(result, err, 1); err != nil {
				return err
			}
		}
	}
	const maxInsertBytes = 4 << 20
	const maxParameters = 30000
	var args []any
	count, size := 0, 0
	flush := func() error {
		if count == 0 {
			return nil
		}
		result, err := tx.ExecContext(ctx, dialect.insert(count), args...)
		if err := databaseSyncAffected(result, err, int64(count)); err != nil {
			return err
		}
		args, count, size = nil, 0, 0
		return nil
	}
	for _, row := range insertRows {
		rowSize := 0
		for _, bound := range row {
			switch value := bound.(type) {
			case string:
				rowSize += len(value)
			case []byte:
				rowSize += len(value)
			}
		}
		if count > 0 && (size+rowSize > maxInsertBytes || len(args)+len(row) > maxParameters) {
			if err := flush(); err != nil {
				return err
			}
		}
		args = append(args, row...)
		count++
		size += rowSize
	}
	return flush()
}

func databaseSyncAffected(result sql.Result, err error, expected int64) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != expected {
		return fmt.Errorf("预期写入 %d 行，数据库报告 %d 行", expected, count)
	}
	return nil
}

// Retrieve and lock a batch in a bounded number of round trips. Match returned
// rows by the actual key bytes so all columns may be independently mapped.
func (dialect databaseSyncDialect) readSyncRows(ctx context.Context, tx *sql.Tx, intents []databaseSyncIntent, lock bool) ([][][]byte, error) {
	result := make([][][]byte, len(intents))
	for start := 0; start < len(intents); {
		end, keyBytes := start, 0
		for end < len(intents) && (end-start+1)*len(dialect.keys) <= 30000 {
			for _, part := range intents[end].Key {
				keyBytes += len(part)
			}
			if end > start && keyBytes > 2<<20 {
				break
			}
			end++
		}
		if end == start {
			return nil, errors.New("同步匹配键参数过多")
		}
		if err := dialect.readSyncWindow(ctx, tx, intents[start:end], lock, result[start:end]); err != nil {
			return nil, err
		}
		start = end
	}
	return result, nil
}

func (dialect databaseSyncDialect) readSyncWindow(ctx context.Context, tx *sql.Tx, intents []databaseSyncIntent, lock bool, result [][][]byte) error {
	if len(intents) == 1 {
		var err error
		result[0], err = dialect.readRow(ctx, tx, intents[0].Key, lock)
		return err
	}
	var args []any
	tuples := make([]string, len(intents))
	positions := make(map[string]int, len(intents))
	for i, intent := range intents {
		tuple := strings.Join(dialect.placeholders(dialect.keys, len(args)+1), ", ")
		if len(dialect.keys) > 1 {
			tuple = "(" + tuple + ")"
		}
		tuples[i] = tuple
		args = append(args, dialect.arguments(intent.Key, dialect.keys)...)
		positions[databaseSyncKeyString(intent.Key)] = i
	}
	keyColumns := strings.Join(dialect.quoted(dialect.keys), ", ")
	predicate := keyColumns
	if len(dialect.keys) > 1 {
		predicate = "(" + predicate + ")"
	}
	query := "SELECT " + keyColumns + ", " + strings.Join(dialect.quoted(dialect.columns), ", ") +
		" FROM " + dialect.relation + " WHERE " + predicate + " IN (" + strings.Join(tuples, ", ") + ")"
	if lock {
		query += " FOR UPDATE"
	} else if dialect.shareLock {
		query += " FOR SHARE"
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	fallback := false
	for rows.Next() {
		key := make([][]byte, len(dialect.keys))
		values := make([][]byte, len(dialect.columns))
		slots := make([]any, 0, len(key)+len(values))
		for i := range key {
			slots = append(slots, &key[i])
		}
		for i := range values {
			slots = append(slots, &values[i])
		}
		if err := rows.Scan(slots...); err != nil {
			return err
		}
		index, ok := positions[databaseSyncKeyString(key)]
		if !ok {
			// SQL equality may match a different spelling under a collation.
			fallback = true
			break
		}
		result[index] = values
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !fallback {
		return nil
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for i, intent := range intents {
		result[i], err = dialect.readRow(ctx, tx, intent.Key, lock)
		if err != nil {
			return err
		}
	}
	return nil
}
