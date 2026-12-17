package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"slices"
	"time"
	"unicode/utf8"
)

type DatabaseCompareFilter struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Value  string `json:"value"`
	IsNull bool   `json:"isNull"`
}

type DatabaseDataCompareInput struct {
	Source         DatabaseCompareEndpoint  `json:"source"`
	Target         DatabaseCompareEndpoint  `json:"target"`
	KeyColumns     []DatabaseCompareMapping `json:"keyColumns"`
	ColumnMappings []DatabaseCompareMapping `json:"columnMappings"`
	IgnoreColumns  []string                 `json:"ignoreColumns"`
	Filter         *DatabaseCompareFilter   `json:"filter"`
	Offset         int                      `json:"offset"`
	Kind           string                   `json:"kind,omitempty"`
	Limit          int                      `json:"limit"`
}

type DatabaseDataCompareResult struct {
	Engine            string                   `json:"engine"`
	Source            DatabaseCompareEndpoint  `json:"source"`
	Target            DatabaseCompareEndpoint  `json:"target"`
	KeyColumns        []DatabaseCompareMapping `json:"keyColumns"`
	ColumnMappings    []DatabaseCompareMapping `json:"columnMappings"`
	Summary           DatabaseDataDiffSummary  `json:"summary"`
	Differences       []DatabaseRowDifference  `json:"differences"`
	HasMore           bool                     `json:"hasMore"`
	Truncated         bool                     `json:"truncated"`
	Consistency       string                   `json:"consistency"`
	ComparisonMode    string                   `json:"comparisonMode"`
	Warnings          []string                 `json:"warnings"`
	SourceRows        int64                    `json:"sourceRows"`
	TargetRows        int64                    `json:"targetRows"`
	Fingerprint       string                   `json:"fingerprint"`
	SourceOnlyColumns []string                 `json:"sourceOnlyColumns"`
	TargetOnlyColumns []string                 `json:"targetOnlyColumns"`
	CanDelete         bool                     `json:"canDelete"`
	DurationMS        int64                    `json:"durationMs"`
}

type DatabaseDataDiffSummary struct {
	SourceOnly        int64 `json:"sourceOnly"`
	TargetOnly        int64 `json:"targetOnly"`
	Changed           int64 `json:"changed"`
	Equal             int64 `json:"equal"`
	DuplicateKey      int64 `json:"duplicateKey"`
	NullKey           int64 `json:"nullKey"`
	CollationConflict int64 `json:"collationConflict"`
}

type DatabaseRowDifference struct {
	ID                   string    `json:"id"`
	SourceTruncated      []bool    `json:"sourceTruncated,omitempty"`
	TargetTruncated      []bool    `json:"targetTruncated,omitempty"`
	SourceExtra          []*string `json:"sourceExtra,omitempty"`
	TargetExtra          []*string `json:"targetExtra,omitempty"`
	SourceExtraTruncated []bool    `json:"sourceExtraTruncated,omitempty"`
	TargetExtraTruncated []bool    `json:"targetExtraTruncated,omitempty"`
	Kind                 string    `json:"kind"`
	Key                  []*string `json:"key"`
	Source               []*string `json:"source"`
	Target               []*string `json:"target"`
	Columns              []string  `json:"columns"`
	SourceCount          int64     `json:"sourceCount"`
	TargetCount          int64     `json:"targetCount"`
}

type databaseCompareColumnMeta struct {
	generated        bool
	charset          string
	collation        string
	padSpace         bool
	nondeterministic bool
	dataType         string
}

func (s *Service) CompareDatabaseData(ctx context.Context, input DatabaseDataCompareInput) (DatabaseDataCompareResult, error) {
	var result DatabaseDataCompareResult
	if input.Source.Table == "" || input.Target.Table == "" {
		return result, errors.New("请选择源表和目标表")
	}
	switch input.Kind {
	case "", "sourceOnly", "changed", "targetOnly", "conflict":
	default:
		return result, errors.New("差异筛选类型无效")
	}
	if input.Offset < 0 {
		return result, errors.New("分页偏移量不能为负数")
	}
	started := time.Now()
	err := s.withDatabaseComparison(ctx, input.Source, input.Target, func(ctx context.Context, source, target *sql.Tx, engine string) error {
		result = DatabaseDataCompareResult{
			Engine: engine, Source: input.Source, Target: input.Target, Differences: []DatabaseRowDifference{},
			Warnings: []string{}, Consistency: "independentRepeatableRead", ComparisonMode: "full",
		}
		return compareDatabaseData(ctx, source, target, input, &result, nil)
	})
	result.DurationMS = time.Since(started).Milliseconds()
	return result, err
}

type databaseCompareObserver struct {
	validate func(databaseCompareLayout, databaseCompareLayout, *DatabaseDataCompareResult) error
	observe  func(DatabaseRowDifference, databaseCompareGroup, databaseCompareGroup) error
}

func compareDatabaseData(ctx context.Context, source, target *sql.Tx, input DatabaseDataCompareInput, result *DatabaseDataCompareResult, observer *databaseCompareObserver) error {
	engine := result.Engine
	from, err := readComparisonLayout(ctx, source, engine, &result.Source)
	if err != nil {
		return fmt.Errorf("读取源表: %w", err)
	}
	to, err := readComparisonLayout(ctx, target, engine, &result.Target)
	if err != nil {
		return fmt.Errorf("读取目标表: %w", err)
	}
	if from.bestEffort || to.bestEffort {
		result.Consistency = "bestEffort"
		result.Warnings = append(result.Warnings, "视图、外部表和非事务表的读取一致性取决于底层存储")
	}
	if err := selectDatabaseCompareMappings(input, from.structure, to.structure, result); err != nil {
		return err
	}
	result.SourceOnlyColumns = databaseCompareMissingColumns(from, to, input.IgnoreColumns)
	result.TargetOnlyColumns = databaseCompareMissingColumns(to, from, nil)
	result.SourceOnlyColumns = slices.DeleteFunc(result.SourceOnlyColumns, func(name string) bool {
		return slices.ContainsFunc(result.ColumnMappings, func(mapping DatabaseCompareMapping) bool { return mapping.Source == name })
	})
	result.TargetOnlyColumns = slices.DeleteFunc(result.TargetOnlyColumns, func(name string) bool {
		return slices.ContainsFunc(result.ColumnMappings, func(mapping DatabaseCompareMapping) bool { return mapping.Target == name })
	})
	result.CanDelete = len(result.ColumnMappings) == len(to.structure.Columns)
	snapshot := sha256.New()
	layout := databaseSyncLayoutSignature(from, to)
	sourceScope, targetScope := result.Source, result.Target
	sourceScope.WorkspaceID, targetScope.WorkspaceID = "", ""
	scope := databaseSyncFingerprint([]any{sourceScope, targetScope, result.KeyColumns, result.ColumnMappings,
		input.Filter, layout, result.SourceOnlyColumns, result.TargetOnlyColumns, from.identity, to.identity})
	snapshot.Write(scope[:])
	defer func() {
		counts := databaseSyncFingerprint(result.Summary)
		snapshot.Write(counts[:])
		result.Fingerprint = hex.EncodeToString(snapshot.Sum(nil))
	}()

	for _, key := range result.KeyColumns {
		columnFrom, columnTo := from.metadata[key.Source], to.metadata[key.Target]
		switch {
		case columnFrom.nondeterministic || columnTo.nondeterministic:
			result.Warnings = append(result.Warnings, fmt.Sprintf("匹配键 %s → %s 使用了非确定性排序规则", key.Source, key.Target))
		case columnFrom.dataType == "citext" || columnTo.dataType == "citext":
			result.Warnings = append(result.Warnings, fmt.Sprintf("匹配键 %s → %s 使用了暂未支持的 citext 匹配规则", key.Source, key.Target))
		case engine == DatabaseMySQL && (columnFrom.charset != columnTo.charset || columnFrom.collation != columnTo.collation || columnFrom.padSpace != columnTo.padSpace):
			result.Warnings = append(result.Warnings, fmt.Sprintf("匹配键 %s → %s 的字符集或排序规则不同 (%s → %s)", key.Source, key.Target, columnFrom.collation, columnTo.collation))
		default:
			continue
		}
		result.ComparisonMode = "blockedByCollation"
		result.Summary.CollationConflict++
		result.Differences = append(result.Differences, DatabaseRowDifference{
			ID: "collation:" + key.Source, Kind: "collationConflict", Key: []*string{}, Columns: []string{key.Source},
		})
	}
	if result.ComparisonMode != "full" {
		if input.Kind != "" && input.Kind != "conflict" {
			result.Differences = nil
		} else {
			start := min(input.Offset, len(result.Differences))
			end := min(start+dbPageSize(input.Limit), len(result.Differences))
			result.HasMore = end < len(result.Differences)
			result.Differences = result.Differences[start:end]
		}
		return nil
	}
	if observer != nil {
		if err := observer.validate(from, to, result); err != nil {
			return err
		}
	}

	projections := slices.Clone(result.ColumnMappings)
	for _, name := range result.SourceOnlyColumns {
		projections = append(projections, DatabaseCompareMapping{Source: name})
	}
	for _, name := range result.TargetOnlyColumns {
		projections = append(projections, DatabaseCompareMapping{Target: name})
	}
	sourceRows, err := startDatabaseCompareStream(ctx, source, result.Source, engine, result.KeyColumns, projections, from.metadata, input.Filter, false)
	if err != nil {
		return fmt.Errorf("扫描源表: %w", err)
	}
	defer sourceRows.Close()
	targetRows, err := startDatabaseCompareStream(ctx, target, result.Target, engine, result.KeyColumns, projections, to.metadata, input.Filter, true)
	if err != nil {
		return fmt.Errorf("扫描目标表: %w", err)
	}
	defer targetRows.Close()
	sourceRows.captureKeys, targetRows.captureKeys = true, true
	sourceRows.valueCount, targetRows.valueCount = len(result.ColumnMappings), len(result.ColumnMappings)
	if err := mergeDatabaseCompareStreams(ctx, sourceRows, targetRows, input, result, observer, snapshot); err != nil {
		return err
	}
	return nil
}

func databaseCompareMissingColumns(side, other databaseCompareLayout, ignore []string) []string {
	var missing []string
	for _, column := range side.structure.Columns {
		if _, exists := other.metadata[column.Name]; !exists && !slices.Contains(ignore, column.Name) {
			missing = append(missing, column.Name)
		}
	}
	return missing
}

type databaseCompareLayout struct {
	structure  DatabaseTableStructure
	metadata   map[string]databaseCompareColumnMeta
	bestEffort bool
	identity   string
}

func readComparisonLayout(ctx context.Context, tx *sql.Tx, engine string, endpoint *DatabaseCompareEndpoint) (databaseCompareLayout, error) {
	var layout databaseCompareLayout
	structure, schema, err := readDatabaseTableLayout(ctx, tx, engine, DatabaseTableInput{
		Database: endpoint.Database, Schema: endpoint.Schema, Table: endpoint.Table,
	})
	if err != nil {
		return layout, err
	}
	endpoint.Schema = schema
	if endpoint.Database == "" {
		current := "pg_catalog.current_database()"
		if engine == DatabaseMySQL {
			current = "DATABASE()"
		}
		var name sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT "+current).Scan(&name); err != nil {
			return layout, err
		}
		endpoint.Database = name.String
	}
	layout.structure = structure
	layout.metadata, err = comparisonColumnMetadata(ctx, tx, engine, schema, endpoint.Table)
	if err != nil {
		return layout, err
	}
	statement := "SELECT c.relkind IN ('r','p'), c.oid::text || ':' || pg_catalog.pg_postmaster_start_time()::text FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2"
	if engine == DatabaseMySQL {
		statement = "SELECT COALESCE(ENGINE = 'InnoDB',false), COALESCE(CAST(CREATE_TIME AS CHAR),'') FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=?"
	}
	var transactional bool
	if err := tx.QueryRowContext(ctx, statement, schema, endpoint.Table).Scan(&transactional, &layout.identity); err != nil {
		return layout, err
	}
	layout.bestEffort = !transactional
	return layout, nil
}

func comparisonColumnMetadata(ctx context.Context, tx *sql.Tx, engine, schema, table string) (map[string]databaseCompareColumnMeta, error) {
	statement := `SELECT a.attname, '', COALESCE(cn.nspname || '.' || co.collname, ''), false, COALESCE(NOT co.collisdeterministic, false), COALESCE(base_typ.typname, typ.typname),
		(COALESCE(to_jsonb(a)->>'attgenerated', '') <> '' OR a.attidentity <> '' OR base_typ.oid IS NOT NULL)
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid=a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_catalog.pg_type typ ON typ.oid=a.atttypid
		LEFT JOIN pg_catalog.pg_type base_typ ON base_typ.oid=typ.typbasetype
		LEFT JOIN pg_catalog.pg_collation co ON co.oid=a.attcollation
		LEFT JOIN pg_catalog.pg_namespace cn ON cn.oid=co.collnamespace
		WHERE n.nspname=$1 AND c.relname=$2 AND a.attnum>0 AND NOT a.attisdropped`
	if engine == DatabaseMySQL {
		statement = `SELECT c.COLUMN_NAME, COALESCE(c.CHARACTER_SET_NAME,''), COALESCE(c.COLLATION_NAME,''), COALESCE(co.PAD_ATTRIBUTE='PAD SPACE',false), false, c.DATA_TYPE,
			(COALESCE(c.GENERATION_EXPRESSION, '') <> '' OR c.EXTRA LIKE '%auto_increment%')
			FROM information_schema.COLUMNS c LEFT JOIN information_schema.COLLATIONS co ON co.COLLATION_NAME=c.COLLATION_NAME
			WHERE c.TABLE_SCHEMA=? AND c.TABLE_NAME=?`
	}
	rows, err := tx.QueryContext(ctx, statement, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]databaseCompareColumnMeta{}
	for rows.Next() {
		var name string
		var meta databaseCompareColumnMeta
		if err := rows.Scan(&name, &meta.charset, &meta.collation, &meta.padSpace, &meta.nondeterministic, &meta.dataType, &meta.generated); err != nil {
			return nil, err
		}
		result[name] = meta
	}
	return result, rows.Err()
}

func selectDatabaseCompareMappings(input DatabaseDataCompareInput, source, target DatabaseTableStructure, result *DatabaseDataCompareResult) error {
	sourceColumns, targetColumns := comparisonColumnMap(source.Columns), comparisonColumnMap(target.Columns)
	keys := input.KeyColumns
	if len(keys) == 0 {
		sourceKey, targetKey := databasePageKey(source), databasePageKey(target)
		if len(sourceKey) == 0 || !slices.Equal(sourceKey, targetKey) {
			return errors.New("请选择两端的匹配键，默认需要名称相同的主键或非空唯一键")
		}
		keys = make([]DatabaseCompareMapping, len(sourceKey))
		for i, name := range sourceKey {
			keys[i] = DatabaseCompareMapping{Source: name, Target: name}
		}
	}
	if err := checkDatabaseCompareMappings(keys, sourceColumns, targetColumns, true); err != nil {
		return err
	}
	result.KeyColumns = keys
	columns := input.ColumnMappings
	if len(columns) == 0 {
		columns = make([]DatabaseCompareMapping, 0, len(source.Columns))
		keyTargets := make(map[string]string, len(keys))
		taken := make(map[string]bool, len(keys))
		for _, key := range keys {
			keyTargets[key.Source] = key.Target
			taken[key.Target] = true
		}
		for _, column := range source.Columns {
			if targetName, key := keyTargets[column.Name]; key {
				columns = append(columns, DatabaseCompareMapping{Source: column.Name, Target: targetName})
				continue
			}
			if _, found := targetColumns[column.Name]; found && !taken[column.Name] {
				columns = append(columns, DatabaseCompareMapping{Source: column.Name, Target: column.Name})
			}
		}
	}
	if err := checkDatabaseCompareMappings(columns, sourceColumns, targetColumns, false); err != nil {
		return err
	}
	for _, ignored := range input.IgnoreColumns {
		if _, exists := sourceColumns[ignored]; !exists {
			return fmt.Errorf("忽略列 %q 不存在", ignored)
		}
	}
	result.ColumnMappings = make([]DatabaseCompareMapping, 0, len(columns))
	for _, mapping := range columns {
		if !slices.Contains(input.IgnoreColumns, mapping.Source) {
			result.ColumnMappings = append(result.ColumnMappings, mapping)
		}
	}
	if input.Filter != nil {
		_, sourceFound := sourceColumns[input.Filter.Source]
		_, targetFound := targetColumns[input.Filter.Target]
		if !sourceFound || !targetFound {
			return errors.New("筛选列在源表或目标表中不存在")
		}
	}
	return nil
}

func comparisonColumnMap(columns []DatabaseColumn) map[string]DatabaseColumn {
	result := make(map[string]DatabaseColumn, len(columns))
	for _, column := range columns {
		result[column.Name] = column
	}
	return result
}

func checkDatabaseCompareMappings(mappings []DatabaseCompareMapping, source, target map[string]DatabaseColumn, keys bool) error {
	seenSource, seenTarget := map[string]bool{}, map[string]bool{}
	for _, mapping := range mappings {
		from, sourceExists := source[mapping.Source]
		to, targetExists := target[mapping.Target]
		if !sourceExists || !targetExists || seenSource[mapping.Source] || seenTarget[mapping.Target] {
			return fmt.Errorf("列映射 %q → %q 不存在或重复", mapping.Source, mapping.Target)
		}
		seenSource[mapping.Source], seenTarget[mapping.Target] = true, true
		if keys && from.Type != to.Type {
			return fmt.Errorf("匹配键 %q → %q 的数据类型不同 (%s → %s)", mapping.Source, mapping.Target, from.Type, to.Type)
		}
	}
	return nil
}

type databaseCompareStream struct {
	rows        *sql.Rows
	keyCount    int
	valueCount  int
	values      []sql.RawBytes
	slots       []any
	types       []string
	collated    []bool
	captureKeys bool
}

type databaseCompareRow struct {
	order   []string
	rawKey  []string
	key     []*string
	values  []databaseComparedValue
	extra   []databaseComparedValue
	nullKey bool
	fullKey [][]byte
}

type databaseComparedValue struct {
	size      int
	hash      [32]byte
	null      bool
	display   *string
	truncated bool
}

type databaseCompareGroup struct {
	row   databaseCompareRow
	count int64
}

func (stream *databaseCompareStream) Close() {
	_ = stream.rows.Close()
}

func (stream *databaseCompareStream) firstRow() (*databaseCompareRow, error) {
	if !stream.rows.Next() {
		return nil, stream.rows.Err()
	}
	return stream.readRow()
}

func (stream *databaseCompareStream) nextGroup(first *databaseCompareRow) (databaseCompareGroup, *databaseCompareRow, error) {
	group := databaseCompareGroup{row: *first, count: 1}
	for stream.rows.Next() {
		row, err := stream.readOrder()
		if err != nil {
			return group, nil, err
		}
		if slices.Equal(group.row.order, row.order) {
			group.count++
			continue
		}
		return group, stream.readValues(row), nil
	}
	return group, nil, stream.rows.Err()
}

func (stream *databaseCompareStream) readRow() (*databaseCompareRow, error) {
	row, err := stream.readOrder()
	if err != nil {
		return nil, err
	}
	return stream.readValues(row), nil
}

func (stream *databaseCompareStream) readOrder() (*databaseCompareRow, error) {
	if err := stream.rows.Scan(stream.slots...); err != nil {
		return nil, err
	}
	row := &databaseCompareRow{order: make([]string, stream.keyCount)}
	for i := range row.order {
		value := stream.values[i]
		if value == nil {
			row.nullKey = true
		}
		row.order[i] = string(value)
	}
	return row, nil
}

func (stream *databaseCompareStream) readValues(row *databaseCompareRow) *databaseCompareRow {
	row.rawKey = make([]string, stream.keyCount)
	row.key = make([]*string, stream.keyCount)
	values := make([]databaseComparedValue, len(stream.values)-2*stream.keyCount)
	row.values, row.extra = values[:stream.valueCount], values[stream.valueCount:]
	if stream.captureKeys {
		row.fullKey = make([][]byte, stream.keyCount)
	}
	for i := range row.key {
		value := stream.values[stream.keyCount+i]
		if stream.collated[i] {
			row.rawKey[i] = string(value)
		}
		if value != nil {
			row.key[i], _ = databaseCell([]byte(value), stream.types[stream.keyCount+i])
			if stream.captureKeys {
				row.fullKey[i] = append([]byte{}, value...)
			}
		}
	}
	for i := range values {
		value := stream.values[2*stream.keyCount+i]
		if value == nil {
			values[i].null = true
			continue
		}
		display, truncated := databaseCell([]byte(value), stream.types[2*stream.keyCount+i])
		values[i] = databaseComparedValue{hash: databaseCompareValueHash(value), size: len(value), display: display, truncated: truncated}
	}
	return row
}

func mergeDatabaseCompareStreams(ctx context.Context, source, target *databaseCompareStream, input DatabaseDataCompareInput, result *DatabaseDataCompareResult, observer *databaseCompareObserver, snapshot hash.Hash) error {
	firstSource, err := source.firstRow()
	if err != nil {
		return err
	}
	firstTarget, err := target.firstRow()
	if err != nil {
		return err
	}
	var skipped int
	limit := dbPageSize(input.Limit)
	bytesLeft := databaseMaxResultBytes
	for firstSource != nil || firstTarget != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		var from, to databaseCompareGroup
		order := 0
		if firstTarget == nil {
			order = -1
		} else if firstSource == nil {
			order = 1
		} else {
			order = slices.Compare(firstSource.order, firstTarget.order)
		}
		if order <= 0 {
			from, firstSource, err = source.nextGroup(firstSource)
			if err != nil {
				return err
			}
		}
		if order >= 0 {
			to, firstTarget, err = target.nextGroup(firstTarget)
			if err != nil {
				return err
			}
		}
		result.SourceRows += from.count
		result.TargetRows += to.count
		difference, truncated := classifyDatabaseCompareGroup(from, to, result)
		if difference.Kind == "" {
			continue
		}
		if databaseCompareConflict(difference.Kind) {
			id := databaseSyncFingerprint([]any{difference.Kind, from.row.order, to.row.order})
			difference.ID = hex.EncodeToString(id[:])
		} else {
			key := from.row.fullKey
			if from.count == 0 {
				key = to.row.fullKey
			}
			difference.ID = (databaseSyncIntent{Kind: difference.Kind, Key: key}).id()
		}
		snapshot.Write([]byte(difference.ID))
		for _, group := range []databaseCompareGroup{from, to} {
			var count [8]byte
			binary.BigEndian.PutUint64(count[:], uint64(group.count))
			snapshot.Write(count[:])
			for _, values := range [][]databaseComparedValue{group.row.values, group.row.extra} {
				for _, value := range values {
					snapshot.Write(value.hash[:])
				}
			}
		}
		if observer != nil {
			if err := observer.observe(difference, from, to); err != nil {
				return err
			}
		}
		if input.Kind != "" && input.Kind != difference.Kind && !(input.Kind == "conflict" && databaseCompareConflict(difference.Kind)) {
			continue
		}
		if skipped < input.Offset {
			skipped++
			continue
		}
		if result.HasMore || len(result.Differences) == limit {
			result.HasMore = true
			continue
		}
		serialized, err := json.Marshal(difference)
		if err != nil {
			return err
		}
		if len(serialized) > bytesLeft {
			if len(result.Differences) == 0 {
				return errors.New("单组差异超过结果大小限制，请减少参与比较的列")
			}
			result.HasMore, result.Truncated = true, true
			continue
		}
		result.Differences = append(result.Differences, difference)
		result.Truncated = result.Truncated || truncated
		bytesLeft -= len(serialized) + 1
	}
	return nil
}

func databaseCompareConflict(kind string) bool {
	return kind == "nullKey" || kind == "duplicateKey" || kind == "collationConflict"
}

func classifyDatabaseCompareGroup(from, to databaseCompareGroup, result *DatabaseDataCompareResult) (DatabaseRowDifference, bool) {
	difference := DatabaseRowDifference{SourceCount: from.count, TargetCount: to.count, Columns: []string{}}
	switch {
	case from.row.nullKey || to.row.nullKey:
		difference.Kind = "nullKey"
		result.Summary.NullKey++
	case from.count > 1 || to.count > 1:
		difference.Kind = "duplicateKey"
		result.Summary.DuplicateKey++
	case from.count == 0:
		difference.Kind = "targetOnly"
		result.Summary.TargetOnly++
	case to.count == 0:
		difference.Kind = "sourceOnly"
		result.Summary.SourceOnly++
	case !slices.Equal(from.row.rawKey, to.row.rawKey):
		difference.Kind = "collationConflict"
		result.Summary.CollationConflict++
	default:
		for i, left := range from.row.values {
			right := to.row.values[i]
			if left.null != right.null || left.hash != right.hash {
				difference.Columns = append(difference.Columns, result.ColumnMappings[i].Source)
			}
		}
		if len(difference.Columns) == 0 {
			result.Summary.Equal++
			return difference, false
		}
		difference.Kind = "changed"
		result.Summary.Changed++
	}
	truncated := false
	if from.count != 0 {
		difference.Key = from.row.key
		difference.Source, difference.SourceTruncated = compareDisplayValues(from.row.values)
		difference.SourceExtra, difference.SourceExtraTruncated = compareDisplayValues(from.row.extra)
	}
	if to.count != 0 {
		if from.count == 0 {
			difference.Key = to.row.key
		}
		difference.Target, difference.TargetTruncated = compareDisplayValues(to.row.values)
		difference.TargetExtra, difference.TargetExtraTruncated = compareDisplayValues(to.row.extra)
	}
	for _, flags := range [][]bool{difference.SourceTruncated, difference.TargetTruncated, difference.SourceExtraTruncated, difference.TargetExtraTruncated} {
		truncated = truncated || slices.Contains(flags, true)
	}
	return difference, truncated
}

func compareDisplayValues(values []databaseComparedValue) ([]*string, []bool) {
	result := make([]*string, len(values))
	var truncated []bool
	limit := (128 << 10) / max(1, len(values))
	for i, value := range values {
		result[i] = value.display
		if value.display != nil && len(*value.display) > limit {
			end := limit
			for end > 0 && !utf8.RuneStart((*value.display)[end]) {
				end--
			}
			short := (*value.display)[:end]
			result[i] = &short
			value.truncated = true
		}
		if value.truncated {
			if truncated == nil {
				truncated = make([]bool, len(values))
			}
			truncated[i] = true
		}
	}
	return result, truncated
}
