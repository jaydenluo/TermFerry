package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

type DatabaseCellEditInput struct {
	DatabaseTableInput
	Key    map[string]string `json:"key"`
	Column string            `json:"column"`
	Before *string           `json:"before"`
	Value  *string           `json:"value"`
}

type DatabaseCellChange struct {
	Column string  `json:"column"`
	Before *string `json:"before"`
	Value  *string `json:"value"`
}

// DatabaseWriteValue keeps JSON transport unambiguous: absent map entries use
// column defaults; a present value with Null set writes SQL NULL.
type DatabaseWriteValue struct {
	Null  bool   `json:"null"`
	Value string `json:"value"`
}

func (v DatabaseWriteValue) pointer() *string {
	if v.Null {
		return nil
	}
	return &v.Value
}

type DatabaseRowChange struct {
	// Operation is update (the compatibility default), insert, or delete.
	Operation string               `json:"operation,omitempty"`
	Key       map[string]string    `json:"key,omitempty"`
	Changes   []DatabaseCellChange `json:"changes,omitempty"`
	// An omitted key uses the database default. Null requests explicit SQL NULL.
	Values map[string]DatabaseWriteValue `json:"values,omitempty"`
	// Before is a complete preview-row snapshot for destructive operations.
	// It makes a delete fail, rather than silently removing a concurrently
	// changed record.
	Before map[string]DatabaseWriteValue `json:"before,omitempty"`
	// SourceRow is the one-based row number from an imported spreadsheet. It is
	// not used to address a database row; it only makes a rejected batch point
	// back to the source cell that needs correction.
	SourceRow int `json:"sourceRow,omitempty"`
}

type DatabaseBatchEditInput struct {
	DatabaseTableInput
	Rows []DatabaseRowChange `json:"rows"`
}

type DatabaseTableEditing struct {
	Key             []string `json:"key"`
	Columns         []string `json:"columns"`
	InsertColumns   []string `json:"insertColumns"`
	RequiredColumns []string `json:"requiredColumns"`
	CanInsert       bool     `json:"canInsert"`
	CanDelete       bool     `json:"canDelete"`
}

func databaseEditingSupported(engine string) bool {
	return engine == DatabasePostgres || isMySQLDatabase(engine)
}

func databaseEditType(column DatabaseColumn) bool {
	kind, _, _ := strings.Cut(column.Type, "(")
	kind = strings.TrimSuffix(strings.ToLower(kind), " unsigned")
	switch kind {
	case "text", "character varying", "varchar", "tinytext", "mediumtext", "longtext",
		"smallint", "integer", "int", "bigint", "tinyint", "mediumint", "decimal", "numeric", "uuid", "boolean":
		return true
	default:
		return false
	}
}

func databaseTableEditing(ctx context.Context, tx databaseReader, engine, schema, table string, structure DatabaseTableStructure) (*DatabaseTableEditing, error) {
	if !databaseEditingSupported(engine) {
		return nil, nil
	}
	columnTypes := make(map[string]bool, len(structure.Columns))
	notNull := make(map[string]bool, len(structure.Columns))
	insertable := make(map[string]bool, len(structure.Columns))
	required := make(map[string]bool, len(structure.Columns))
	for _, column := range structure.Columns {
		columnTypes[column.Name] = databaseEditType(column)
		notNull[column.Name] = !column.Nullable
		insertable[column.Name] = databaseEditType(column) && !column.AutoIncrement && !column.Generated
		required[column.Name] = insertable[column.Name] && !column.Nullable && column.Default == nil
	}
	var key []string
	for _, index := range structure.Indexes {
		if index.Primary && index.orderable && databaseOrderableKey(index.Columns, notNull) &&
			!slices.ContainsFunc(index.Columns, func(name string) bool { return !columnTypes[name] }) {
			key = index.Columns
			break
		}
	}
	if len(key) == 0 {
		return nil, nil
	}
	statement := `SELECT a.attname, pg_catalog.has_column_privilege(c.oid, a.attnum, 'UPDATE'),
		pg_catalog.has_column_privilege(c.oid, a.attnum, 'INSERT'),
		pg_catalog.has_table_privilege(c.oid, 'DELETE') FROM pg_catalog.pg_attribute a
		JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p')
			AND a.attnum > 0 AND NOT a.attisdropped
		`
	if isMySQLDatabase(engine) {
		statement = `SELECT c.COLUMN_NAME, LOCATE('UPDATE', UPPER(c.PRIVILEGES)) > 0,
			LOCATE('INSERT', UPPER(c.PRIVILEGES)) > 0, true FROM information_schema.COLUMNS c JOIN information_schema.TABLES t
			ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
			WHERE c.TABLE_SCHEMA = ? AND c.TABLE_NAME = ? AND t.TABLE_TYPE = 'BASE TABLE' AND t.ENGINE = 'InnoDB'`
	}
	rows, err := tx.QueryContext(ctx, statement, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	editing := &DatabaseTableEditing{Key: key}
	insertPrivilege := false
	for rows.Next() {
		var name string
		var canUpdate, canInsert, canDelete bool
		if err := rows.Scan(&name, &canUpdate, &canInsert, &canDelete); err != nil {
			return nil, err
		}
		if canUpdate && columnTypes[name] && !slices.Contains(key, name) {
			editing.Columns = append(editing.Columns, name)
		}
		if canInsert && insertable[name] {
			editing.InsertColumns = append(editing.InsertColumns, name)
			if required[name] {
				editing.RequiredColumns = append(editing.RequiredColumns, name)
			}
		}
		insertPrivilege = insertPrivilege || canInsert
		editing.CanDelete = editing.CanDelete || canDelete
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	editing.CanInsert = insertPrivilege
	if len(editing.Columns) == 0 && !editing.CanInsert && !editing.CanDelete {
		return nil, nil
	}
	return editing, nil
}

func (s *Service) UpdateDatabaseCell(ctx context.Context, workspaceID string, input DatabaseCellEditInput) error {
	return s.UpdateDatabaseCells(ctx, workspaceID, DatabaseBatchEditInput{
		DatabaseTableInput: input.DatabaseTableInput,
		Rows: []DatabaseRowChange{{Key: input.Key, Changes: []DatabaseCellChange{
			{Column: input.Column, Before: input.Before, Value: input.Value},
		}}},
	})
}

func (s *Service) UpdateDatabaseCells(ctx context.Context, workspaceID string, input DatabaseBatchEditInput) error {
	pool, sessionCtx, engine, err := s.databaseTargetSession(workspaceID, input.ConnectionID, input.Database, true)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(sessionCtx, cancel)
	defer stop()
	if sessionCtx.Err() != nil {
		return context.Canceled
	}
	return updateDatabaseCells(ctx, pool, engine, input)
}

var errDatabaseCellReadOnly = errors.New("当前表或字段不支持编辑")
var errDatabaseCellConflict = errors.New("记录已被修改或删除，请刷新后重试")

func updateDatabaseCells(ctx context.Context, pool *sql.DB, engine string, input DatabaseBatchEditInput) error {
	if !databaseEditingSupported(engine) {
		return errDatabaseCellReadOnly
	}
	total, bytes := 0, 0
	if len(input.Rows) == 0 || len(input.Rows) > 1000 {
		return errors.New("批量粘贴最多支持 1000 行、2000 个单元格和 2 MiB 数据")
	}
	for _, row := range input.Rows {
		total += len(row.Changes) + len(row.Values) + len(row.Before)
		for name, value := range row.Key {
			bytes += len(name) + len(value)
		}
		for name, value := range row.Values {
			bytes += len(name)
			if !value.Null {
				if !validDatabaseEditValue(value.Value) {
					return databaseEditRowErrorFor(row, &databaseEditFieldError{Column: name, Err: errors.New("字段值超过编辑限制或包含无效字符")})
				}
				bytes += len(value.Value)
			}
		}
		for name, value := range row.Before {
			bytes += len(name)
			if !value.Null {
				if !validDatabaseEditValue(value.Value) {
					return errors.New("字段值超过编辑限制或包含无效字符")
				}
				bytes += len(value.Value)
			}
		}
		for _, change := range row.Changes {
			bytes += len(change.Column)
			for _, value := range []*string{change.Before, change.Value} {
				if value != nil {
					if !validDatabaseEditValue(*value) {
						return errors.New("字段值超过编辑限制或包含无效字符")
					}
					bytes += len(*value)
				}
			}
		}
		if total > 2000 || bytes > 2<<20 {
			return errors.New("批量粘贴最多支持 1000 行、2000 个单元格和 2 MiB 数据")
		}
	}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	schema, err := databaseTableSchema(ctx, tx, engine, input.DatabaseTableInput)
	if err != nil {
		return err
	}
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	table := quote(schema) + "." + quote(input.Table)
	// Hold the table's metadata lock while validating its layout and editing the row.
	lock, err := tx.QueryContext(ctx, "SELECT 1 FROM "+table+" LIMIT 0")
	if err != nil {
		return err
	}
	if err := lock.Close(); err != nil {
		return err
	}
	structure, _, err := readDatabaseTableLayout(ctx, tx, engine, input.DatabaseTableInput)
	if err != nil {
		return err
	}
	editing, err := databaseTableEditing(ctx, tx, engine, schema, input.Table, structure)
	if err != nil {
		return err
	}
	if editing == nil {
		return errDatabaseCellReadOnly
	}
	rowsByKey := make(map[string]DatabaseRowChange, len(input.Rows))
	keys := make([]string, 0, len(input.Rows))
	inserts := make([]DatabaseRowChange, 0, len(input.Rows))
	for _, row := range input.Rows {
		operation := row.Operation
		if operation == "" {
			operation = "update"
		}
		if operation == "insert" {
			if !editing.CanInsert || len(row.Key) != 0 || len(row.Changes) != 0 || len(row.Before) != 0 {
				return databaseEditRowErrorFor(row, errDatabaseCellReadOnly)
			}
			if err := validateDatabaseInsert(editing, row); err != nil {
				return databaseEditRowErrorFor(row, err)
			}
			inserts = append(inserts, row)
			continue
		}
		if operation != "update" && operation != "delete" {
			return errDatabaseCellReadOnly
		}
		if len(row.Key) != len(editing.Key) || (operation == "update" && len(row.Changes) == 0) ||
			(operation == "delete" && (!editing.CanDelete || len(row.Changes) != 0)) {
			return databaseEditRowErrorFor(row, errDatabaseCellReadOnly)
		}
		values := make([]string, len(editing.Key))
		for i, column := range editing.Key {
			value, ok := row.Key[column]
			if !ok || !validDatabaseEditValue(value) {
				return databaseEditRowErrorFor(row, errDatabaseCellReadOnly)
			}
			values[i] = value
		}
		encoded, _ := json.Marshal(values)
		key := string(encoded)
		if _, exists := rowsByKey[key]; exists {
			return databaseEditRowErrorFor(row, errDatabaseCellReadOnly)
		}
		if operation == "update" {
			columns := make(map[string]bool, len(row.Changes))
			for _, change := range row.Changes {
				if columns[change.Column] || !slices.Contains(editing.Columns, change.Column) {
					return databaseEditRowErrorFor(row, errDatabaseCellReadOnly)
				}
				columns[change.Column] = true
			}
		} else if err := validateDatabaseDelete(structure, row); err != nil {
			return databaseEditRowErrorFor(row, err)
		}
		rowsByKey[key] = row
		keys = append(keys, key)
	}
	// Consistent lock order reduces deadlocks between overlapping pastes.
	sort.Strings(keys)
	for _, key := range keys {
		row := rowsByKey[key]
		var err error
		if row.Operation == "delete" {
			err = deleteDatabaseRow(ctx, tx, engine, table, editing.Key, structure, row)
		} else {
			err = updateDatabaseRow(ctx, tx, engine, table, editing.Key, structure, row)
		}
		if err != nil {
			return databaseEditRowErrorFor(row, err)
		}
	}
	// Preserve clipboard order when the database assigns identity values.
	if !slices.ContainsFunc(inserts, func(row DatabaseRowChange) bool { return row.SourceRow > 0 }) {
		sort.Slice(inserts, func(i, j int) bool { return databaseInsertIdentity(inserts[i]) < databaseInsertIdentity(inserts[j]) })
	}
	for _, row := range inserts {
		if err := insertDatabaseRow(ctx, tx, engine, table, structure, row); err != nil {
			return databaseEditRowErrorFor(row, err)
		}
	}
	if err := tx.Commit(); err != nil {
		// Wails serializes errors as text. Keep this prefix stable across translations.
		return fmt.Errorf("[DB_EDIT_COMMIT_UNKNOWN] 无法确认修改是否已提交，请刷新后核对: %w", err)
	}
	return nil
}

type databaseEditFieldError struct {
	Column string
	Err    error
}

func (e *databaseEditFieldError) Error() string { return fmt.Sprintf("字段 %q: %v", e.Column, e.Err) }
func (e *databaseEditFieldError) Unwrap() error { return e.Err }

type databaseEditRowError struct {
	Row int
	Err error
}

func (e *databaseEditRowError) Error() string { return fmt.Sprintf("第 %d 行: %v", e.Row, e.Err) }
func (e *databaseEditRowError) Unwrap() error { return e.Err }

func databaseEditRowErrorFor(row DatabaseRowChange, err error) error {
	if err == nil || row.SourceRow <= 0 {
		return err
	}
	return &databaseEditRowError{Row: row.SourceRow, Err: err}
}

func databaseInsertIdentity(row DatabaseRowChange) string {
	keys := make([]string, 0, len(row.Values))
	for key := range row.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := row.Values[key].Value
		if row.Values[key].Null {
			value = "<null>"
		}
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, "\x00")
}

func validateDatabaseInsert(editing *DatabaseTableEditing, row DatabaseRowChange) error {
	for column, value := range row.Values {
		if !slices.Contains(editing.InsertColumns, column) || (!value.Null && !validDatabaseEditValue(value.Value)) {
			return &databaseEditFieldError{Column: column, Err: errDatabaseCellReadOnly}
		}
	}
	for _, column := range editing.RequiredColumns {
		value, present := row.Values[column]
		if !present || value.Null {
			return &databaseEditFieldError{Column: column, Err: errors.New("必填字段不能为空")}
		}
	}
	return nil
}

func validateDatabaseDelete(structure DatabaseTableStructure, row DatabaseRowChange) error {
	if len(row.Before) != len(structure.Columns) {
		return errDatabaseCellReadOnly
	}
	for _, column := range structure.Columns {
		value, ok := row.Before[column.Name]
		if !ok || !value.Null && !validDatabaseEditValue(value.Value) {
			return errDatabaseCellReadOnly
		}
	}
	return nil
}

func updateDatabaseRow(ctx context.Context, tx *sql.Tx, engine, table string, keys []string, structure DatabaseTableStructure, input DatabaseRowChange) error {
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	fields := make([]string, 0, len(keys)+len(input.Changes))
	parts := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys)+len(input.Changes))
	for _, key := range keys {
		value := input.Key[key]
		fields = append(fields, quote(key))
		args = append(args, value)
		condition := quote(key) + " = " + dbPlaceholder(engine, len(args))
		if isMySQLDatabase(engine) {
			// Keep the indexed predicate and require the exact key returned by the grid.
			args = append(args, value)
			condition += " AND CAST(CAST(" + quote(key) + " AS CHAR) AS BINARY) = CAST(? AS BINARY)"
		}
		parts = append(parts, condition)
	}
	for _, change := range input.Changes {
		fields = append(fields, quote(change.Column))
	}
	where := strings.Join(parts, " AND ")
	found, err := collectDatabaseRows(ctx, 2, true, tx.QueryContext, "SELECT "+strings.Join(fields, ", ")+" FROM "+table+
		" WHERE "+where+" LIMIT 2 FOR UPDATE", args...)
	if err != nil {
		return err
	}
	if len(found.Rows) != 1 || found.Truncated {
		return errDatabaseCellConflict
	}
	row := found.Rows[0]
	for i, key := range keys {
		if row[i] == nil || *row[i] != input.Key[key] {
			return errDatabaseCellConflict
		}
	}
	assignments := make([]string, 0, len(input.Changes))
	values := make([]any, 0, len(input.Changes))
	for i, change := range input.Changes {
		before := row[len(keys)+i]
		if !equalDatabaseEditValues(before, change.Before) {
			return errDatabaseCellConflict
		}
		if !equalDatabaseEditValues(before, change.Value) {
			values = append(values, change.Value)
			assignments = append(assignments, quote(change.Column)+" = "+dbPlaceholder(engine, len(args)+len(values)))
		}
	}
	if len(assignments) == 0 {
		return nil
	}
	if isMySQLDatabase(engine) {
		args = append(values, args...)
	} else {
		args = append(args, values...)
	}
	updated, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+strings.Join(assignments, ", ")+" WHERE "+where, args...)
	if err != nil {
		return databaseWriteError(err, input.Changes, structure)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("数据库未更新恰好一条记录")
	}
	return checkDatabaseEditWarnings(ctx, tx, engine)
}

// Non-strict MySQL can silently truncate a successful write. Check the same
// session before another statement replaces its diagnostics.
func checkDatabaseEditWarnings(ctx context.Context, tx *sql.Tx, engine string) error {
	if isMySQLDatabase(engine) {
		var warnings int
		if err := tx.QueryRowContext(ctx, "SHOW COUNT(*) WARNINGS").Scan(&warnings); err != nil {
			return err
		}
		if warnings != 0 {
			return errors.New("数据库转换字段值时产生警告，修改已回滚")
		}
	}
	return nil
}

func deleteDatabaseRow(ctx context.Context, tx *sql.Tx, engine, table string, keys []string, structure DatabaseTableStructure, input DatabaseRowChange) error {
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	fields := make([]string, 0, len(structure.Columns))
	for _, column := range structure.Columns {
		fields = append(fields, quote(column.Name))
	}
	parts := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys))
	for _, key := range keys {
		value := input.Key[key]
		args = append(args, value)
		condition := quote(key) + " = " + dbPlaceholder(engine, len(args))
		if isMySQLDatabase(engine) {
			args = append(args, value)
			condition += " AND CAST(CAST(" + quote(key) + " AS CHAR) AS BINARY) = CAST(? AS BINARY)"
		}
		parts = append(parts, condition)
	}
	where := strings.Join(parts, " AND ")
	found, err := collectDatabaseRows(ctx, 2, true, tx.QueryContext, "SELECT "+strings.Join(fields, ", ")+" FROM "+table+
		" WHERE "+where+" LIMIT 2 FOR UPDATE", args...)
	if err != nil {
		return err
	}
	if len(found.Rows) != 1 || found.Truncated {
		return errDatabaseCellConflict
	}
	for index, column := range structure.Columns {
		if !equalDatabaseEditValues(found.Rows[0][index], input.Before[column.Name].pointer()) {
			return errDatabaseCellConflict
		}
	}
	deleted, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+where, args...)
	if err != nil {
		return err
	}
	count, err := deleted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errDatabaseCellConflict
	}
	return nil
}

func insertDatabaseRow(ctx context.Context, tx *sql.Tx, engine, table string, structure DatabaseTableStructure, input DatabaseRowChange) error {
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	columns := make([]string, 0, len(input.Values))
	for _, column := range structure.Columns {
		if _, ok := input.Values[column.Name]; ok {
			columns = append(columns, column.Name)
		}
	}
	statement := "INSERT INTO " + table
	args := make([]any, 0, len(columns))
	if len(columns) == 0 {
		if isMySQLDatabase(engine) {
			statement += " () VALUES ()"
		} else {
			statement += " DEFAULT VALUES"
		}
	} else {
		quoted := make([]string, 0, len(columns))
		marks := make([]string, 0, len(columns))
		for _, column := range columns {
			quoted = append(quoted, quote(column))
			args = append(args, input.Values[column].pointer())
			marks = append(marks, dbPlaceholder(engine, len(args)))
		}
		statement += " (" + strings.Join(quoted, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	}
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		changes := make([]DatabaseCellChange, 0, len(columns))
		for _, column := range columns {
			changes = append(changes, DatabaseCellChange{Column: column, Value: input.Values[column].pointer()})
		}
		// pgx reports invalid input as a bind parameter in Where. INSERT
		// arguments follow the table layout, independently of clipboard order.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			var position int
			if _, scanErr := fmt.Sscanf(pgErr.Where, "unnamed portal parameter $%d", &position); scanErr == nil && position > 0 && position <= len(columns) {
				return &databaseEditFieldError{Column: columns[position-1], Err: err}
			}
		}
		return databaseWriteError(err, changes, structure)
	}
	return checkDatabaseEditWarnings(ctx, tx, engine)
}

func databaseWriteError(err error, cells []DatabaseCellChange, structure DatabaseTableStructure) error {
	message := err.Error()
	column := ""
	for _, marker := range []string{`null value in column "`, "Column '", "for column '"} {
		if before, after, ok := strings.Cut(message, marker); ok {
			_ = before
			end := `"`
			if strings.HasSuffix(marker, "'") {
				end = "'"
			}
			if name, _, found := strings.Cut(after, end); found {
				column = name
			}
		}
	}
	// MariaDB reports a fully qualified, backtick-quoted column name.
	if column == "" {
		if _, qualified, ok := strings.Cut(message, "for column `"); ok {
			for _, cell := range cells {
				if strings.Contains(qualified, ".`"+strings.ReplaceAll(cell.Column, "`", "``")+"` at row ") {
					column = cell.Column
					break
				}
			}
		}
	}
	if column == "" && (strings.Contains(message, "duplicate key") || strings.Contains(message, "Duplicate entry")) {
		for _, index := range structure.Indexes {
			if !index.Unique || !strings.Contains(message, index.Name) {
				continue
			}
			for _, field := range index.Columns {
				if slices.ContainsFunc(cells, func(cell DatabaseCellChange) bool { return cell.Column == field }) {
					column = field
					break
				}
			}
		}
		if column == "" && len(cells) == 1 {
			column = cells[0].Column
		}
	}
	if column != "" {
		return &databaseEditFieldError{Column: column, Err: err}
	}
	return err
}

func validDatabaseEditValue(value string) bool {
	return len(value) <= databaseMaxCellBytes && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func equalDatabaseEditValues(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
