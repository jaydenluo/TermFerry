package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	databaseDefaultPageSize = 100
	databaseMaxPageSize     = 1000
	databaseMaxResultBytes  = 4 << 20
	databaseMaxCellBytes    = 64 << 10
	databaseMaxSQLBytes     = 1 << 20
	databaseReadTimeout     = 30 * time.Second
)

type DatabaseCatalogInput struct {
	AllSchemas      bool   `json:"allSchemas,omitempty"`
	IncludeRoutines bool   `json:"includeRoutines,omitempty"`
	ConnectionID    string `json:"connectionId"`
	Database        string `json:"database"`
	Schema          string `json:"schema"`
}

type DatabaseCatalog struct {
	Routines  []DatabaseCatalogTable `json:"routines,omitempty"`
	Database  string                 `json:"database"`
	Schema    string                 `json:"schema"`
	Databases []string               `json:"databases"`
	Schemas   []string               `json:"schemas"`
	Tables    []DatabaseCatalogTable `json:"tables"`
}

type DatabaseCatalogTable struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
}

type DatabaseTableInput struct {
	ConnectionID string `json:"connectionId"`
	Database     string `json:"database"`
	Schema       string `json:"schema"`
	Table        string `json:"table"`
}

type DatabaseTableStructure struct {
	Columns     []DatabaseColumn     `json:"columns"`
	Indexes     []DatabaseIndex      `json:"indexes"`
	Constraints []DatabaseConstraint `json:"constraints"`
}

type DatabaseColumn struct {
	Name          string  `json:"name"`
	Type          string  `json:"type"`
	Nullable      bool    `json:"nullable"`
	Default       *string `json:"default"`
	AutoIncrement bool    `json:"autoIncrement"`
	Generated     bool    `json:"generated"`
}

type DatabaseIndex struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	Unique     bool     `json:"unique"`
	Primary    bool     `json:"primary"`
	Definition string   `json:"definition"`
	orderable  bool
}

type DatabaseConstraint struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Definition string `json:"definition"`
}

type DatabasePreviewFilter struct {
	Operator string   `json:"operator,omitempty"`
	End      string   `json:"end,omitempty"`
	Values   []string `json:"values,omitempty"`
	// The first condition in each group selects its internal connective.
	NewGroup bool   `json:"newGroup,omitempty"`
	Or       bool   `json:"or,omitempty"`
	Column   string `json:"column"`
	Value    string `json:"value"`
	Null     bool   `json:"null"`
}

type DatabasePreviewSort struct {
	Column     string `json:"column"`
	Descending bool   `json:"descending"`
}

type DatabasePreviewInput struct {
	OrGroups     bool                    `json:"orGroups,omitempty"`
	Filters      []DatabasePreviewFilter `json:"filters,omitempty"`
	Sorts        []DatabasePreviewSort   `json:"sorts,omitempty"`
	ConnectionID string                  `json:"connectionId"`
	Database     string                  `json:"database"`
	Schema       string                  `json:"schema"`
	Table        string                  `json:"table"`
	Offset       int                     `json:"offset"`
	Limit        int                     `json:"limit"`
	SortColumn   string                  `json:"sortColumn"`
	Descending   bool                    `json:"descending"`
	FilterColumn string                  `json:"filterColumn"`
	FilterValue  string                  `json:"filterValue"`
	FilterNull   bool                    `json:"filterNull"`
}

type DatabaseQueryInput struct {
	TransactionID     string `json:"transactionId,omitempty"`
	TransactionAction string `json:"transactionAction,omitempty"`
	Editor            bool   `json:"editor,omitempty"`
	From              int    `json:"from,omitempty"`
	To                int    `json:"to,omitempty"`
	Explain           bool   `json:"explain,omitempty"`
	Schema            string `json:"schema,omitempty"`
	ConnectionID      string `json:"connectionId"`
	Database          string `json:"database"`
	SQL               string `json:"sql"`
	Limit             int    `json:"limit"`
}

type DatabaseQueryColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type DatabaseQueryResult struct {
	TransactionState string                    `json:"transactionState,omitempty"`
	TransactionError string                    `json:"transactionError,omitempty"`
	AffectedRows     *int64                    `json:"affectedRows,omitempty"`
	Results          []DatabaseStatementResult `json:"results,omitempty"`
	Editing          *DatabaseTableEditing     `json:"editing,omitempty"`
	Columns          []DatabaseQueryColumn     `json:"columns"`
	Rows             [][]*string               `json:"rows"`
	HasMore          bool                      `json:"hasMore"`
	Truncated        bool                      `json:"truncated"`
	UnstableOrder    bool                      `json:"unstableOrder"`
	DurationMS       int64                     `json:"durationMs"`
}

func (s *Service) ListDatabaseCatalog(ctx context.Context, workspaceID string, input DatabaseCatalogInput) (DatabaseCatalog, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (DatabaseCatalog, error) {
		return listDatabaseCatalog(ctx, tx, engine, input)
	})
}

func (s *Service) GetDatabaseTableStructure(ctx context.Context, workspaceID string, input DatabaseTableInput) (DatabaseTableStructure, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (DatabaseTableStructure, error) {
		return readDatabaseTableStructure(ctx, tx, engine, input)
	})
}

func (s *Service) PreviewDatabaseTable(ctx context.Context, workspaceID string, input DatabasePreviewInput) (DatabaseQueryResult, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (DatabaseQueryResult, error) {
		return previewDatabaseTable(ctx, tx, engine, input)
	})
}

func (s *Service) RunDatabaseQuery(ctx context.Context, workspaceID string, input DatabaseQueryInput) (result DatabaseQueryResult, err error) {
	defer func() {
		sanitizeDatabaseQueryResult(&result)
		if err != nil {
			if clean := SanitizeText(err.Error()); clean != err.Error() {
				err = errors.New(clean)
			}
		}
	}()
	if input.Editor && (input.TransactionAction == "" || input.TransactionAction == "execute") && len(input.SQL) <= databaseMaxSQLBytes && strings.TrimSpace(input.SQL) != "" && s.db != nil {
		finish := s.beginDatabaseSQLHistory(input)
		defer func() { finish(result, err) }()
	}
	if input.TransactionAction != "" || input.TransactionID != "" {
		return s.runDatabaseTransaction(ctx, workspaceID, input)
	}
	mode := databaseReadInteractive
	if input.Editor && input.Explain {
		mode = databaseReadPlan
	}
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, mode, func(ctx context.Context, tx databaseReader, engine string) (DatabaseQueryResult, error) {
		if engine == DatabaseSQLServer || databaseAnalyticsEngine(engine) {
			return DatabaseQueryResult{}, fmt.Errorf("此连接支持表浏览和数据预览")
		}
		if input.Editor {
			return runDatabaseEditorQuery(ctx, tx, engine, input)
		}
		return runDatabaseQuery(ctx, tx, engine, input)
	})
}

func sanitizeDatabaseQueryResult(result *DatabaseQueryResult) {
	result.TransactionError = SanitizeText(result.TransactionError)
	for i := range result.Columns {
		result.Columns[i].Name = SanitizeText(result.Columns[i].Name)
	}
	for i := range result.Results {
		statement := &result.Results[i]
		statement.SQL = SanitizeText(statement.SQL)
		statement.Error = SanitizeText(statement.Error)
		sanitizeDatabaseQueryResult(&statement.Result)
	}
}

type databaseReadMode int

const (
	databaseReadShared databaseReadMode = iota
	databaseReadInteractive
	databaseReadPlan
)

func databaseRead[T any](ctx context.Context, service *Service, workspaceID, connectionID, database string, mode databaseReadMode, read func(context.Context, databaseReader, string) (T, error)) (T, error) {
	return databaseReadWithTimeout(ctx, service, workspaceID, connectionID, database, mode, databaseReadTimeout, false, read)
}

func databaseReadWithTimeout[T any](ctx context.Context, service *Service, workspaceID, connectionID, database string, mode databaseReadMode, timeout time.Duration, retainPartial bool, read func(context.Context, databaseReader, string) (T, error)) (T, error) {
	var zero T
	pool, sessionCtx, engine, err := service.DatabaseSession(workspaceID, connectionID, database)
	if err != nil {
		return zero, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(sessionCtx, cancel)
	defer stop()
	if sessionCtx.Err() != nil {
		return zero, context.Canceled
	}
	if databaseAnalyticsEngine(engine) {
		return read(ctx, pool, engine)
	}
	var tx *sql.Tx
	txOptions := &sql.TxOptions{ReadOnly: engine != DatabaseSQLServer}
	if mode != databaseReadShared {
		conn, err := pool.Conn(ctx)
		if err != nil {
			return zero, err
		}
		defer func() {
			// Interactive SQL can change session state, such as acquiring a session lock.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
		}()
		// MySQL rejects EXPLAIN DML inside a read-only transaction. The editor
		// opens a separate, always rolled-back transaction for each generated plan.
		if isMySQLDatabase(engine) && mode == databaseReadPlan {
			result, err := read(ctx, conn, engine)
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			return result, err
		}
		if engine == DatabaseSQLite {
			if err := authorizeSQLiteQueryConnection(conn); err != nil {
				return zero, err
			}
		}
		tx, err = conn.BeginTx(ctx, txOptions)
		if err != nil {
			return zero, err
		}
	} else {
		tx, err = pool.BeginTx(ctx, txOptions)
		if err != nil {
			return zero, err
		}
	}
	defer tx.Rollback()
	result, err := read(ctx, tx, engine)
	if ctx.Err() != nil {
		if !retainPartial {
			return zero, ctx.Err()
		}
		return result, ctx.Err()
	}
	return result, err
}

func previewDatabaseTable(ctx context.Context, tx databaseReader, engine string, input DatabasePreviewInput) (DatabaseQueryResult, error) {
	if input.Offset < 0 {
		return DatabaseQueryResult{}, errors.New("分页偏移量不能为负数")
	}
	ref := DatabaseTableInput{Database: input.Database, Schema: input.Schema, Table: input.Table}
	structure, schema, err := readDatabaseTableLayout(ctx, tx, engine, ref)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	statement, args, unstableOrder, err := databasePreviewSQL(engine, schema, structure, input)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	editing, err := databaseTableEditing(ctx, tx, engine, schema, input.Table, structure)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	started := time.Now()
	result, err := collectDatabaseRows(ctx, dbPageSize(input.Limit), true, tx.QueryContext, statement, args...)
	result.UnstableOrder = unstableOrder
	if !result.Truncated {
		result.Editing = editing
	}
	result.DurationMS = time.Since(started).Milliseconds()
	return result, err
}

func databasePreviewSQL(engine, schema string, structure DatabaseTableStructure, input DatabasePreviewInput) (string, []any, bool, error) {
	return databaseSelectionSQL(engine, schema, structure, input, true)
}

func databaseSelectionSQL(engine, schema string, structure DatabaseTableStructure, input DatabasePreviewInput, paginate bool) (string, []any, bool, error) {
	isColumn := func(name string) bool {
		for _, column := range structure.Columns {
			if column.Name == name {
				return true
			}
		}
		return false
	}
	filters, sorts := input.Filters, input.Sorts
	if len(filters) == 0 && input.FilterColumn != "" {
		filters = []DatabasePreviewFilter{{Column: input.FilterColumn, Value: input.FilterValue, Null: input.FilterNull}}
	}
	if len(sorts) == 0 && input.SortColumn != "" {
		sorts = []DatabasePreviewSort{{Column: input.SortColumn, Descending: input.Descending}}
	}
	if len(filters) > 16 || len(sorts) > 16 {
		return "", nil, false, errors.New("筛选条件和排序列各最多支持 16 项")
	}
	quote := func(name string) string { return quoteDatabaseIdentifier(engine, name) }
	columns := make([]string, len(structure.Columns))
	for i, column := range structure.Columns {
		columns[i] = quote(column.Name)
	}
	statement := "SELECT " + strings.Join(columns, ", ") + " FROM " + quote(schema) + "." + quote(input.Table)
	args := make([]any, 0, len(filters)+2)
	bind := func(value string) string {
		args = append(args, value)
		return dbPlaceholder(engine, len(args))
	}
	castType := "TEXT"
	switch {
	case isMySQLDatabase(engine) || engine == DatabaseStarRocks:
		castType = "CHAR"
	case engine == DatabaseSQLServer:
		castType = "nvarchar(max)"
	case engine == DatabaseOracle:
		castType = "VARCHAR2(4000)"
	case engine == DatabaseClickHouse:
		castType = "String"
	}
	var groups []string
	for len(filters) > 0 {
		join := " AND "
		if filters[0].Or {
			join = " OR "
		}
		var conditions []string
		for {
			filter := filters[0]
			if !isColumn(filter.Column) {
				return "", nil, false, errors.New("排序或筛选列不存在")
			}
			condition, err := previewCondition(filter, quote(filter.Column), castType, bind)
			if err != nil {
				return "", nil, false, err
			}
			conditions = append(conditions, condition)
			filters = filters[1:]
			if len(filters) == 0 || filters[0].NewGroup {
				break
			}
		}
		groups = append(groups, strings.Join(conditions, join))
	}
	if len(groups) == 1 {
		statement += " WHERE " + groups[0]
	} else if len(groups) > 1 {
		join := ") AND ("
		if input.OrGroups {
			join = ") OR ("
		}
		statement += " WHERE (" + strings.Join(groups, join) + ")"
	}
	key := databasePageKey(structure)
	order := make([]string, 0, len(key)+len(sorts))
	sorted := make(map[string]bool, len(sorts))
	for _, sort := range sorts {
		if !isColumn(sort.Column) {
			return "", nil, false, errors.New("排序或筛选列不存在")
		}
		if sorted[sort.Column] {
			return "", nil, false, errors.New("排序列重复")
		}
		sorted[sort.Column] = true
		direction := " ASC"
		if sort.Descending {
			direction = " DESC"
		}
		order = append(order, quote(sort.Column)+direction)
	}
	for _, name := range key {
		if !sorted[name] {
			order = append(order, quote(name)+" ASC")
		}
	}
	if len(order) != 0 {
		statement += " ORDER BY " + strings.Join(order, ", ")
	}
	if !paginate {
		return statement, args, len(key) == 0, nil
	}
	if engine == DatabaseSQLServer {
		if len(order) == 0 {
			statement += " ORDER BY (SELECT NULL)"
		}
		statement += " OFFSET " + dbPlaceholder(engine, len(args)+1) + " ROWS FETCH NEXT " + dbPlaceholder(engine, len(args)+2) + " ROWS ONLY"
		return statement, append(args, input.Offset, dbPageSize(input.Limit)+1), len(key) == 0, nil
	}
	if engine == DatabaseOracle {
		statement += " OFFSET " + dbPlaceholder(engine, len(args)+1) + " ROWS FETCH NEXT " + dbPlaceholder(engine, len(args)+2) + " ROWS ONLY"
		return statement, append(args, input.Offset, dbPageSize(input.Limit)+1), len(key) == 0, nil
	}
	if engine == DatabaseStarRocks {
		// StarRocks requires integer literals for pagination. Filter values stay bound.
		statement += " LIMIT " + strconv.Itoa(dbPageSize(input.Limit)+1) + " OFFSET " + strconv.Itoa(input.Offset)
		return statement, args, len(key) == 0, nil
	}
	statement += " LIMIT " + dbPlaceholder(engine, len(args)+1) + " OFFSET " + dbPlaceholder(engine, len(args)+2)
	return statement, append(args, dbPageSize(input.Limit)+1, input.Offset), len(key) == 0, nil
}

func databasePageKey(structure DatabaseTableStructure) []string {
	notNull := make(map[string]bool, len(structure.Columns))
	for _, column := range structure.Columns {
		notNull[column.Name] = !column.Nullable
	}
	for _, index := range structure.Indexes {
		if index.Primary && index.orderable && databaseOrderableKey(index.Columns, notNull) {
			return index.Columns
		}
	}
	for _, index := range structure.Indexes {
		if index.Unique && index.orderable && databaseOrderableKey(index.Columns, notNull) {
			return index.Columns
		}
	}
	return nil
}

func databaseOrderableKey(columns []string, notNull map[string]bool) bool {
	for _, column := range columns {
		if !notNull[column] {
			return false
		}
	}
	return len(columns) > 0
}

func quoteDatabaseIdentifier(engine, name string) string {
	quote := `"`
	if isMySQLDatabase(engine) || engine == DatabaseStarRocks || engine == DatabaseClickHouse {
		quote = "`"
	}
	if engine == DatabaseSQLServer {
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	}
	return quote + strings.ReplaceAll(name, quote, quote+quote) + quote
}

func dbPlaceholder(engine string, pos int) string {
	if isMySQLDatabase(engine) || engine == DatabaseSQLite || engine == DatabaseDuckDB || engine == DatabaseClickHouse || engine == DatabaseStarRocks {
		return "?"
	}
	if engine == DatabaseSQLServer {
		return "@p" + strconv.Itoa(pos)
	}
	if engine == DatabaseOracle {
		return ":" + strconv.Itoa(pos)
	}
	return "$" + strconv.Itoa(pos)
}

func dbPageSize(size int) int {
	if size <= 0 {
		return databaseDefaultPageSize
	}
	return min(size, databaseMaxPageSize)
}

func collectDatabaseRows(ctx context.Context, limit int, serverLimitsRows bool, query func(context.Context, string, ...any) (*sql.Rows, error), statement string, args ...any) (DatabaseQueryResult, error) {
	queryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	rows, err := query(queryCtx, statement, args...)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	defer rows.Close()
	columns, err := rows.ColumnTypes()
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	result := DatabaseQueryResult{Columns: make([]DatabaseQueryColumn, len(columns)), Rows: make([][]*string, 0)}
	values := make([]any, len(columns))
	slots := make([]any, len(columns))
	for i, column := range columns {
		result.Columns[i] = DatabaseQueryColumn{Name: column.Name(), Type: column.DatabaseTypeName()}
		slots[i] = &values[i]
	}
	metadata, err := json.Marshal(result)
	if err != nil {
		return DatabaseQueryResult{}, err
	}
	bytesLeft := databaseMaxResultBytes - len(metadata) - 128
	for rows.Next() {
		if len(result.Rows) == limit {
			result.HasMore = true
			if !serverLimitsRows {
				cancel()
			}
			return result, nil
		}
		if err := rows.Scan(slots...); err != nil {
			return DatabaseQueryResult{}, err
		}
		row := make([]*string, len(values))
		rowSize := 3
		for i, value := range values {
			value, shortened := databaseOutputCell(value, result.Columns[i].Type, result.Columns[i].Name)
			row[i] = value
			result.Truncated = result.Truncated || shortened
			encoded, err := json.Marshal(value)
			if err != nil {
				return DatabaseQueryResult{}, err
			}
			rowSize += len(encoded) + 1
			if rowSize > bytesLeft {
				if len(result.Rows) == 0 {
					cancel()
					return DatabaseQueryResult{}, errors.New("单行数据超过结果大小限制，请缩小查询列范围")
				}
				result.HasMore = true
				result.Truncated = true
				cancel()
				return result, nil
			}
		}
		bytesLeft -= rowSize
		result.Rows = append(result.Rows, row)
	}
	return result, rows.Err()
}

func databaseCell(value any, dataType string) (*string, bool) {
	return formatDatabaseCell(value, dataType, false)
}

func databaseOutputCell(value any, dataType, column string) (*string, bool) {
	if value != nil && sensitiveField.MatchString(strings.TrimSpace(column)) {
		hidden := "[redacted]"
		return &hidden, false
	}
	return formatDatabaseCell(value, dataType, true)
}

func formatDatabaseCell(value any, dataType string, redact bool) (*string, bool) {
	var text string
	switch value := value.(type) {
	case nil:
		return nil, false
	case []byte:
		binary := strings.Contains(dataType, "BLOB") || strings.Contains(dataType, "BINARY") || dataType == "BYTEA" || !utf8.Valid(value)
		if binary {
			if redact && SanitizeText(string(value)) != string(value) {
				text = "[redacted]"
				return &text, false
			}
			maxBytes := (databaseMaxCellBytes - len("0x")) / 2
			text = "0x" + hex.EncodeToString(value[:min(maxBytes, len(value))])
			return &text, len(value) > maxBytes
		}
		text = string(value)
	case time.Time:
		text = value.Format(time.RFC3339Nano)
	default:
		text = fmt.Sprint(value)
	}
	if redact {
		text = SanitizeText(text)
	}
	if len(text) <= databaseMaxCellBytes {
		return &text, false
	}
	length := databaseMaxCellBytes
	for !utf8.RuneStart(text[length]) {
		length--
	}
	text = strings.Clone(text[:length])
	return &text, true
}

func previewCondition(f DatabasePreviewFilter, column, castType string, bind func(string) string) (string, error) {
	if f.Null {
		return column + " IS NULL", nil
	}
	text := "CAST(" + column + " AS " + castType + ")"
	switch f.Operator {
	case "", "eq":
		return text + " = " + bind(f.Value), nil
	case "notNull":
		return column + " IS NOT NULL", nil
	case "contains":
		escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![").Replace(f.Value)
		return text + " LIKE " + bind("%"+escaped+"%") + " ESCAPE '!'", nil
	case "gt", "gte", "lt", "lte", "ne":
		op := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<=", "ne": "<>"}[f.Operator]
		return column + " " + op + " " + bind(f.Value), nil
	case "in":
		if len(f.Values) == 0 {
			return "1 = 0", nil
		}
		if len(f.Values) > 100 {
			return "", errors.New("IN 最多支持 100 个值")
		}
		params := make([]string, len(f.Values))
		for i, value := range f.Values {
			params[i] = bind(value)
		}
		return column + " IN (" + strings.Join(params, ", ") + ")", nil
	case "dates":
		// Bind calendar dates in the database session zone, including the full final day.
		start, err := time.Parse(time.DateOnly, f.Value)
		end, endErr := time.Parse(time.DateOnly, f.End)
		if err != nil || endErr != nil || end.Before(start) || end.Year() == 9999 && end.Month() == 12 && end.Day() == 31 {
			return "", errors.New("日期范围无效")
		}
		return "(" + column + " >= " + bind(f.Value) + " AND " + column + " < " + bind(end.AddDate(0, 0, 1).Format(time.DateOnly)) + ")", nil
	default:
		return "", errors.New("未知筛选运算符")
	}
}
