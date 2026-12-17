package service

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

type DatabaseExportInput struct {
	Format  string                `json:"format"`
	Engine  string                `json:"engine"`
	Table   string                `json:"table"`
	Preview *DatabasePreviewInput `json:"preview,omitempty"`
	Query   *DatabaseQueryInput   `json:"query,omitempty"`
	Columns []DatabaseQueryColumn `json:"columns,omitempty"`
	Rows    [][]*string           `json:"rows,omitempty"`
}

func (s *Service) ExportDatabaseData(ctx context.Context, workspaceID string, input DatabaseExportInput, target io.Writer) (int, error) {
	if input.Query != nil {
		query := *input.Query
		return databaseReadWithTimeout(ctx, s, workspaceID, query.ConnectionID, query.Database, databaseReadInteractive, 30*time.Minute, true, func(ctx context.Context, tx databaseReader, engine string) (int, error) {
			if databaseAnalyticsEngine(engine) || engine == DatabaseSQLServer || query.TransactionID != "" || query.Explain || len(query.SQL) > databaseMaxSQLBytes {
				return 0, errors.New("此查询无法重新运行并导出")
			}
			var mode string
			if isMySQLDatabase(engine) {
				if err := tx.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
					return 0, err
				}
			}
			if err := validateDatabaseReadSQL(query.SQL, engine, mode); err != nil {
				return 0, err
			}
			statement, err := tx.PrepareContext(ctx, query.SQL)
			if err != nil {
				return 0, err
			}
			defer statement.Close()
			rows, err := statement.QueryContext(ctx)
			if err != nil {
				return 0, err
			}
			defer rows.Close()
			input.Engine = engine
			return exportDatabaseRows(ctx, input, rows, target)
		})
	}

	if input.Preview == nil {
		return writeDatabaseExport(ctx, input, input.Columns, target, func(write func([]*string) error) error {
			for _, row := range input.Rows {
				if err := write(row); err != nil {
					return err
				}
			}
			return nil
		})
	}
	preview := *input.Preview
	return databaseReadWithTimeout(ctx, s, workspaceID, preview.ConnectionID, preview.Database, databaseReadShared, 30*time.Minute, true, func(ctx context.Context, tx databaseReader, engine string) (int, error) {
		layout, schema, err := readDatabaseTableLayout(ctx, tx, engine, DatabaseTableInput{
			Database: preview.Database, Schema: preview.Schema, Table: preview.Table,
		})
		if err != nil {
			return 0, err
		}
		statement, args, _, err := databaseSelectionSQL(engine, schema, layout, preview, false)
		if err != nil {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, statement, args...)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		input.Engine = engine
		return exportDatabaseRows(ctx, input, rows, target)
	})
}

func exportDatabaseRows(ctx context.Context, input DatabaseExportInput, rows *sql.Rows, target io.Writer) (int, error) {
	types, err := rows.ColumnTypes()
	if err != nil {
		return 0, err
	}
	columns := make([]DatabaseQueryColumn, len(types))
	for i, column := range types {
		columns[i] = DatabaseQueryColumn{Name: column.Name(), Type: column.DatabaseTypeName()}
	}
	return writeDatabaseExport(ctx, input, columns, target, func(write func([]*string) error) error {
		return streamDatabaseExportRows(rows, columns, write)
	})
}

func streamDatabaseExportRows(rows *sql.Rows, columns []DatabaseQueryColumn, write func([]*string) error) error {
	values, slots := make([]any, len(columns)), make([]any, len(columns))
	record := make([]*string, len(columns))
	for i := range values {
		slots[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(slots...); err != nil {
			return err
		}
		for i, column := range columns {
			record[i] = fullDatabaseExportCell(values[i], column.Type)
		}
		if err := write(record); err != nil {
			return err
		}
	}
	return rows.Err()
}

func fullDatabaseExportCell(value any, kind string) *string {
	var text string
	switch value := value.(type) {
	case nil:
		return nil
	case []byte:
		if databaseTransferBinary(kind) || !utf8.Valid(value) {
			text = "0x" + hex.EncodeToString(value)
		} else {
			text = string(value)
		}
	case time.Time:
		text = value.Format(time.RFC3339Nano)
	default:
		text = fmt.Sprint(value)
	}
	return &text
}

func writeDatabaseExport(ctx context.Context, input DatabaseExportInput, columns []DatabaseQueryColumn, out io.Writer, stream func(func([]*string) error) error) (int, error) {
	if len(columns) == 0 {
		return 0, errors.New("没有可导出的列")
	}
	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = column.Name
	}
	input.Columns = columns
	write, finish, err := databaseExportWriter(input, names, out)
	if err != nil {
		return 0, err
	}
	count := 0
	err = stream(func(row []*string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(row) != len(names) {
			return errors.New("结果列数不一致")
		}
		if err := write(row); err != nil {
			return fmt.Errorf("第 %d 行: %w", count+1, err)
		}
		count++
		return nil
	})
	return count, errors.Join(err, finish())
}

func databaseExportWriter(input DatabaseExportInput, names []string, out io.Writer) (func([]*string) error, func() error, error) {
	noop := func() error { return nil }
	switch input.Format {
	case "csv":
		if _, err := io.WriteString(out, "\ufeff"); err != nil {
			return nil, nil, err
		}
		writer := csv.NewWriter(out)
		err := writer.Write(names)
		return func(row []*string) error {
			fields := make([]string, len(row))
			for i, value := range row {
				fields[i] = encodeDatabaseCSVCell(value)
				if len(row) == 1 && fields[i] == "" {
					fields[i] = "\\E"
				}
			}
			return writer.Write(fields)
		}, func() error { writer.Flush(); return writer.Error() }, err
	case "xlsx":
		return databaseXLSXWriter(names, out)
	case "json":
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			if seen[name] {
				return nil, nil, fmt.Errorf("JSON 导出需要唯一列名，请为 %q 设置别名", name)
			}
			seen[name] = true
		}
		if _, err := io.WriteString(out, "[\n"); err != nil {
			return nil, nil, err
		}
		first := true
		encoder := json.NewEncoder(out)
		return func(row []*string) error {
			if !first {
				if _, err := io.WriteString(out, ","); err != nil {
					return err
				}
			}
			first = false
			record := make(map[string]*string, len(row))
			for i, value := range row {
				record[names[i]] = value
			}
			return encoder.Encode(record)
		}, func() error { _, err := io.WriteString(out, "]\n"); return err }, nil
	case "sql":
		if strings.TrimSpace(input.Table) == "" || strings.ContainsAny(input.Table, "\x00\r\n") {
			return nil, nil, errors.New("请输入 SQL 目标表名")
		}
		quoted := make([]string, len(names))
		for i, name := range names {
			quoted[i] = quoteDatabaseIdentifier(input.Engine, name)
		}
		prefix := "INSERT INTO " + quoteDatabaseIdentifier(input.Engine, input.Table) + " (" + strings.Join(quoted, ", ") + ") VALUES ("
		return func(row []*string) error {
			values := make([]string, len(row))
			for i, value := range row {
				if value != nil && databaseTransferBinary(input.Columns[i].Type) {
					if _, err := databaseTransferBytes(*value); err != nil {
						return fmt.Errorf("字段 %s: %w", names[i], err)
					}
					if input.Engine == DatabasePostgres {
						values[i] = "decode('" + (*value)[2:] + "','hex')"
					} else {
						values[i] = "X'" + (*value)[2:] + "'"
					}
				} else {
					values[i] = databaseExportSQLValue(input.Engine, value)
				}
			}
			_, err := io.WriteString(out, prefix+strings.Join(values, ", ")+");\n")
			return err
		}, noop, nil
	default:
		return nil, nil, errors.New("不支持的导出格式")
	}
}

func databaseExportSQLValue(engine string, value *string) string {
	if value == nil {
		return "NULL"
	}
	// Hex literals avoid dependence on the server's string escape mode.
	hexValue := hex.EncodeToString([]byte(*value))
	switch {
	case isMySQLDatabase(engine):
		return "CONVERT(X'" + hexValue + "' USING utf8mb4)"
	case engine == DatabaseSQLite:
		return "CAST(X'" + hexValue + "' AS TEXT)"
	case engine == DatabasePostgres:
		return "E'" + strings.NewReplacer("\\", "\\\\", "'", "''", "\r", "\\r", "\n", "\\n").Replace(*value) + "'"
	default:
		return "'" + strings.ReplaceAll(*value, "'", "''") + "'"
	}
}

func encodeDatabaseCSVCell(value *string) string {
	if value == nil {
		return "\\N"
	}
	if strings.ContainsRune(*value, '\r') {
		encoded, _ := json.Marshal(*value)
		return "\\R" + string(encoded)
	}
	if strings.HasPrefix(*value, "\\") {
		return "\\" + *value
	}
	return *value
}

func decodeDatabaseCSVCell(value string) *string {
	switch {
	case value == "\\N":
		return nil
	case value == "\\E":
		value = ""
	case strings.HasPrefix(value, "\\\\"):
		value = value[1:]
	case strings.HasPrefix(value, "\\R\""):
		var decoded string
		if json.Unmarshal([]byte(value[2:]), &decoded) == nil {
			value = decoded
		}
	}
	return &value
}
