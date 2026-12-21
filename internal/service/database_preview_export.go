package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
)

func (s *Service) ExportDatabasePreview(ctx context.Context, workspaceID string, input DatabasePreviewInput, w io.Writer) (int, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (int, error) {
		layout, schema, err := readDatabaseTableLayout(ctx, tx, engine, DatabaseTableInput{Database: input.Database, Schema: input.Schema, Table: input.Table})
		if err != nil {
			return 0, err
		}
		return exportPreviewRows(ctx, tx, engine, schema, layout, input, w)
	})
}

func exportPreviewRows(ctx context.Context, tx databaseReader, engine, schema string, layout DatabaseTableStructure, input DatabasePreviewInput, w io.Writer) (int, error) {
	q, args, _, err := databaseSelectionSQL(engine, schema, layout, input, false)
	if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(w)
	values, slots := make([]any, len(cols)), make([]any, len(cols))
	for i := range values {
		slots[i] = &values[i]
	}
	row := make(map[string]*string, len(cols))
	n := 0
	for rows.Next() {
		if err := rows.Scan(slots...); err != nil {
			return 0, err
		}
		for i, c := range cols {
			value, short := databaseOutputCell(values[i], c.DatabaseTypeName(), c.Name())
			if short {
				return 0, fmt.Errorf("列 %s 的值超过导出大小限制", SanitizeText(c.Name()))
			}
			row[SanitizeText(c.Name())] = value
		}
		if err := enc.Encode(row); err != nil {
			return 0, err
		}
		n++
	}
	return n, rows.Err()
}
