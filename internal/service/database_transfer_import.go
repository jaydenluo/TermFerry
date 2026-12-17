package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

type DatabaseImportInput struct {
	DatabaseTableInput
	Format        string   `json:"format"`
	Encoding      string   `json:"encoding"`
	Header        bool     `json:"header"`
	Mapping       []string `json:"mapping"`
	SourceColumns []string `json:"sourceColumns,omitempty"`
	ReviewOffset  int      `json:"reviewOffset"`
	ReviewDigest  string   `json:"reviewDigest"`
}

type DatabaseImportResult struct {
	Source     []string                  `json:"source"`
	Target     []DatabaseColumn          `json:"target"`
	Rows       [][]*string               `json:"rows"`
	Statements []DatabaseImportStatement `json:"statements"`
	Count      int                       `json:"count"`
	Digest     string                    `json:"digest"`
	Error      string                    `json:"error"`
	Row        int                       `json:"row"`
}

type DatabaseImportStatement struct {
	Line int    `json:"line"`
	SQL  string `json:"sql"`
}

const databaseImportPreviewSize = 20
const databaseImportBatchSize = 250

// ImportDatabaseData uses a private disk snapshot so the bytes checked by the
// digest are the same bytes parsed and executed, even if the source is replaced.
func (s *Service) ImportDatabaseData(ctx context.Context, workspaceID, path string, input DatabaseImportInput, action string) (result DatabaseImportResult, err error) {
	if action != "inspect" && action != "preview" && action != "apply" {
		return result, errors.New("无效的导入操作")
	}
	pool, sessionCtx, engine, err := s.databaseTargetSession(workspaceID, input.ConnectionID, input.Database, action == "apply")
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(sessionCtx, cancel)
	defer stop()
	if sessionCtx.Err() != nil {
		return result, context.Canceled
	}
	if !databaseEditingSupported(engine) {
		return result, errDatabaseCellReadOnly
	}
	info, err := os.Stat(path)
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() {
		return result, errors.New("请选择常规文件")
	}
	source, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer source.Close()
	info, err = source.Stat()
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() {
		return result, errors.New("请选择常规文件")
	}
	file := source
	if action != "inspect" {
		file, result.Digest, err = snapshotDatabaseImport(ctx, source, workspaceID, engine, pool, input)
		if err != nil {
			return result, err
		}
		defer os.Remove(file.Name())
		defer file.Close()
		if action == "apply" && result.Digest != input.ReviewDigest {
			return result, errors.New("文件或导入设置已更改，请重新预览")
		}
	}
	digest := result.Digest
	// MySQL rejects even PREPARE of a DML statement in a read-only
	// transaction (1792). For script previews only prepare, never execute,
	// and always roll back. Other previews retain server-side read-only mode.
	readOnly := action != "apply" && !(input.Format == "sql" && isMySQLDatabase(engine))
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if input.Format == "sql" {
		result, err = transferDatabaseSQL(ctx, tx, engine, file, input, action)
	} else {
		result, err = transferDatabaseRecords(ctx, tx, engine, file, input, action)
	}
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return DatabaseImportResult{}, err
	}
	if result.Error != "" {
		if action == "apply" {
			result.Count = 0
		}
		return result, nil
	}
	if action != "apply" {
		result.Digest = digest
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return DatabaseImportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DatabaseImportResult{}, fmt.Errorf("导入提交失败，请核对数据库后重试: %w", err)
	}
	return result, nil
}

func snapshotDatabaseImport(ctx context.Context, source *os.File, workspaceID, engine string, pool *sql.DB, input DatabaseImportInput) (*os.File, string, error) {
	file, err := os.CreateTemp("", "termferry-import-*.part")
	if err != nil {
		return nil, "", err
	}
	digest := sha256.New()
	input.ReviewDigest = ""
	input.ReviewOffset = 0
	metadata, err := json.Marshal([]any{workspaceID, engine, fmt.Sprintf("%p", pool), input})
	if err == nil {
		_, _ = digest.Write(metadata)
		_, _ = digest.Write([]byte{0})
		_, err = io.Copy(io.MultiWriter(file, digest), databaseTransferReader{ctx, source})
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, "", err
	}
	return file, hex.EncodeToString(digest.Sum(nil)), nil
}

func transferDatabaseRecords(ctx context.Context, tx *sql.Tx, engine string, file *os.File, input DatabaseImportInput, action string) (result DatabaseImportResult, err error) {
	source, err := openDatabaseImportSource(ctx, file, input)
	if err != nil {
		return result, err
	}
	defer source.close()
	result.Source = source.names
	layout, schema, err := readDatabaseTableLayout(ctx, tx, engine, input.DatabaseTableInput)
	if err != nil {
		return result, err
	}
	result.Target, err = databaseImportColumns(ctx, tx, engine, schema, input.Table, layout.Columns)
	if err != nil {
		return result, err
	}
	if action == "inspect" {
		return result, nil
	}
	if len(input.Mapping) != len(source.names) || (input.SourceColumns != nil && !slices.Equal(input.SourceColumns, source.names)) {
		return result, errors.New("源列与目标列映射不一致")
	}
	columns, indexes, err := databaseImportMapping(result.Target, input.Mapping)
	if err != nil {
		return result, err
	}
	var prepared *sql.Stmt
	if action == "apply" {
		quote := func(s string) string { return quoteDatabaseIdentifier(engine, s) }
		names, marks := make([]string, len(columns)), make([]string, len(columns))
		for i, column := range columns {
			names[i], marks[i] = quote(column.Name), dbPlaceholder(engine, i+1)
		}
		statement := "INSERT INTO " + quote(schema) + "." + quote(input.Table) + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
		prepared, err = tx.PrepareContext(ctx, statement)
		if err != nil {
			return result, err
		}
		defer prepared.Close()
	}
	var checkWarnings func() error
	if isMySQLDatabase(engine) {
		checkWarnings = func() error { return checkImportWarnings(ctx, tx) }
	}
	return readDatabaseImportBatches(ctx, source, input, result, columns, indexes, prepared, checkWarnings)
}

func readDatabaseImportBatches(ctx context.Context, source databaseImportSource, input DatabaseImportInput, result DatabaseImportResult, columns []DatabaseColumn, indexes []int, prepared *sql.Stmt, checkWarnings func() error) (DatabaseImportResult, error) {
	batch := make([][]any, 0, databaseImportBatchSize)
	batchBytes := 0
	lineOffset := 0
	if input.Header && input.Format != "json" {
		lineOffset = 1
	}
	flush := func() error {
		for i, values := range batch {
			_, err := prepared.ExecContext(ctx, values...)
			if err == nil && checkWarnings != nil {
				err = checkWarnings()
			}
			if err != nil {
				result.Row = result.Count - len(batch) + i + 1 + lineOffset
				return err
			}
		}
		clear(batch)
		batch = batch[:0]
		batchBytes = 0
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		record, err := source.next()
		if errors.Is(err, io.EOF) {
			if err := flush(); err != nil {
				result.Error = err.Error()
			}
			return result, nil
		}
		row := result.Count + 1 + lineOffset
		if err != nil || len(record) > len(source.names) {
			if err == nil {
				err = errors.New("列数超过源文件首行")
			}
			result.Row, result.Error = row, err.Error()
			return result, nil
		}
		values := make([]any, len(columns))
		for i, col := range columns {
			var value *string
			if indexes[i] < len(record) {
				value = record[indexes[i]]
			}
			if err := validateDatabaseImportValue(col, value); err != nil {
				result.Row, result.Error = row, fmt.Sprintf("字段 %s: %v", col.Name, err)
				return result, nil
			}
			if value != nil {
				values[i] = *value
				if databaseTransferBinary(col.Type) {
					data, err := databaseTransferBytes(*value)
					if err != nil {
						result.Row, result.Error = row, fmt.Sprintf("字段 %s: %v", col.Name, err)
						return result, nil
					}
					values[i] = data
				}
				if prepared != nil {
					batchBytes += len(*value)
				}
			}
		}
		if prepared == nil && len(result.Rows) < databaseImportPreviewSize && result.Count >= input.ReviewOffset {
			sample := make([]*string, len(source.names))
			for i, value := range record {
				if value != nil {
					text := *value
					if len(text) > 200 {
						offset := 200
						for !utf8.RuneStart(text[offset]) {
							offset--
						}
						text = text[:offset] + "…"
					}
					sample[i] = &text
				}
			}
			result.Rows = append(result.Rows, sample)
		}
		result.Count++
		if prepared != nil {
			batch = append(batch, values)
			if len(batch) >= databaseImportBatchSize || batchBytes >= 4<<20 {
				if err := flush(); err != nil {
					result.Error = err.Error()
					return result, nil
				}
			}
		}
	}
}

func databaseImportColumns(ctx context.Context, tx *sql.Tx, engine, schema, table string, layout []DatabaseColumn) ([]DatabaseColumn, error) {
	query := `SELECT a.attname, pg_catalog.has_column_privilege(c.oid, a.attnum, 'INSERT')
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p')
		AND a.attnum > 0 AND NOT a.attisdropped AND a.attidentity <> 'a'`
	if isMySQLDatabase(engine) {
		query = `SELECT c.COLUMN_NAME, LOCATE('INSERT', UPPER(c.PRIVILEGES)) > 0
			FROM information_schema.COLUMNS c JOIN information_schema.TABLES t
			ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
			WHERE c.TABLE_SCHEMA = ? AND c.TABLE_NAME = ? AND t.TABLE_TYPE = 'BASE TABLE' AND t.ENGINE = 'InnoDB'`
	}
	rows, err := tx.QueryContext(ctx, query, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	allowed := map[string]bool{}
	for rows.Next() {
		var name string
		var canInsert bool
		if err := rows.Scan(&name, &canInsert); err != nil {
			return nil, err
		}
		allowed[name] = canInsert
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	columns := importableDatabaseColumns(layout, allowed)
	if len(columns) == 0 {
		return nil, errDatabaseCellReadOnly
	}
	return columns, nil
}

func importableDatabaseColumns(layout []DatabaseColumn, allowed map[string]bool) []DatabaseColumn {
	var columns []DatabaseColumn
	for _, column := range layout {
		if !column.Generated && allowed[column.Name] {
			columns = append(columns, column)
		}
	}
	return columns
}

func databaseImportMapping(target []DatabaseColumn, mapping []string) ([]DatabaseColumn, []int, error) {
	byName := make(map[string]DatabaseColumn, len(target))
	for _, column := range target {
		byName[column.Name] = column
	}
	var columns []DatabaseColumn
	var indexes []int
	for i, name := range mapping {
		if name == "" {
			continue
		}
		column, ok := byName[name]
		if !ok {
			return nil, nil, fmt.Errorf("目标列不可写或重复映射 %q", name)
		}
		delete(byName, name)
		columns = append(columns, column)
		indexes = append(indexes, i)
	}
	if len(columns) == 0 {
		return nil, nil, errors.New("至少需要映射一个目标列")
	}
	for _, column := range byName {
		if !column.Nullable && !column.AutoIncrement && column.Default == nil {
			return nil, nil, fmt.Errorf("必填字段 %q 缺少映射", column.Name)
		}
	}
	return columns, indexes, nil
}

func transferDatabaseSQL(ctx context.Context, tx *sql.Tx, engine string, file *os.File, input DatabaseImportInput, action string) (result DatabaseImportResult, err error) {
	reader, err := databaseTransferText(ctx, file, input.Encoding)
	if err != nil {
		return result, err
	}
	parser := databaseSQLImportReader{reader: reader, engine: engine}
	checked := make(map[string]bool)
	if isMySQLDatabase(engine) {
		err = tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&parser.mysqlMode)
	} else if engine == DatabasePostgres {
		var mode string
		err = tx.QueryRowContext(ctx, "SHOW standard_conforming_strings").Scan(&mode)
		parser.pgBackslash = mode == "off"
		schema, schemaErr := databaseTableSchema(ctx, tx, engine, input.DatabaseTableInput)
		if err == nil {
			err = schemaErr
		}
		if err == nil && schema != "" {
			_, err = tx.ExecContext(ctx, "SET LOCAL search_path TO "+quoteDatabaseIdentifier(engine, schema))
		}
	}
	if err != nil {
		return result, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		statement, line, err := parser.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil {
			err = validateDatabaseImportStatement(statement, engine)
		}
		if err == nil && isMySQLDatabase(engine) && action != "inspect" {
			err = checkMySQLImportTarget(ctx, tx, statement, input.Database, checked)
		}
		if err == nil && action != "inspect" {
			var prepared *sql.Stmt
			prepared, err = tx.PrepareContext(ctx, statement)
			if err == nil {
				if action == "apply" {
					_, err = prepared.ExecContext(ctx)
					if err == nil && isMySQLDatabase(engine) {
						err = checkImportWarnings(ctx, tx)
					}
				}
				_ = prepared.Close()
			}
		}
		if err != nil {
			result.Row, result.Error = line, err.Error()
			return result, nil
		}
		if action != "apply" && result.Count >= input.ReviewOffset && len(result.Statements) < databaseImportPreviewSize {
			result.Statements = append(result.Statements, DatabaseImportStatement{Line: line, SQL: statement})
		}
		result.Count++
	}
	if result.Count == 0 {
		return result, errors.New("SQL 文件没有可执行语句")
	}
	return result, nil
}

func validateDatabaseImportStatement(statement, engine string) error {
	if !utf8.ValidString(statement) || strings.ContainsRune(statement, 0) {
		return errors.New("SQL 包含无效字符")
	}
	end := 0
	for end < len(statement) && isDatabaseSQLWordByte(statement[end]) {
		end++
	}
	switch strings.ToUpper(statement[:end]) {
	case "INSERT", "UPDATE", "DELETE":
		if isMySQLDatabase(engine) && (strings.Contains(statement, "/*!") || strings.Contains(strings.ToUpper(statement), "/*M!")) {
			return errors.New("SQL 导入不支持可执行注释")
		}
		return nil
	default:
		return errors.New("SQL 导入支持 INSERT、UPDATE、DELETE 数据语句")
	}
}
