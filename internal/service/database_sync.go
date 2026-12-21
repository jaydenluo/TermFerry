package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	databaseSyncMaxRows      = 2000
	databaseSyncBatchSize    = 100
	databaseSyncMaxKeyBytes  = 16 << 10
	databaseSyncMaxPlanBytes = 16 << 20
)

type DatabaseSyncInput struct {
	IncludedDifferenceIDs *[]string `json:"includedDifferenceIds,omitempty"`
	toolScoped            bool
	Selected              *bool                    `json:"selected,omitempty"`
	ComparisonFingerprint string                   `json:"comparisonFingerprint,omitempty"`
	ExcludedDifferenceIDs []string                 `json:"excludedDifferenceIds,omitempty"`
	MappingStamp          string                   `json:"mappingStamp,omitempty"`
	GroupID               string                   `json:"groupId,omitempty"`
	Comparison            DatabaseDataCompareInput `json:"comparison"`
	Update                bool                     `json:"update"`
	Delete                bool                     `json:"delete"`
	Mode                  string                   `json:"mode"`
}

type DatabaseSyncRunInput struct {
	toolScoped        bool
	RetryIDs          []string `json:"retryIds,omitempty"`
	ReviewOnly        bool     `json:"reviewOnly,omitempty"`
	SelectionRevision int      `json:"selectionRevision,omitempty"`
	ExcludeOperations []int    `json:"excludeOperations,omitempty"`
	JobID             string   `json:"jobId"`
	SourceWorkspaceID string   `json:"sourceWorkspaceId"`
	TargetWorkspaceID string   `json:"targetWorkspaceId"`
}

type DatabaseSyncCounts struct {
	Inserts   int `json:"inserts"`
	Updates   int `json:"updates"`
	Deletes   int `json:"deletes"`
	Conflicts int `json:"conflicts"`
	DDL       int `json:"ddl"`
}

type DatabaseSyncBatch struct {
	Recovered map[string]string `json:"recovered,omitempty"`
	Number    int               `json:"number"`
	Bytes     int64             `json:"bytes,omitempty"`
	Status    string            `json:"status"`
	DatabaseSyncCounts
	Error string `json:"error"`
}

type DatabaseSyncJob struct {
	IncludedDifferenceIDs []string                  `json:"includedDifferenceIds,omitempty"`
	RetryIDs              []string                  `json:"retryIds,omitempty"`
	Failures              []DatabaseSyncFailure     `json:"failures,omitempty"`
	Review                *DatabaseSyncReview       `json:"review,omitempty"`
	Progress              *DatabaseSyncProgress     `json:"progress,omitempty"`
	Comparison            *DatabaseDataCompareInput `json:"comparison,omitempty"`
	ComparisonFingerprint string                    `json:"comparisonFingerprint,omitempty"`
	ComparisonChanged     bool                      `json:"comparisonChanged,omitempty"`
	Operations            []DatabaseSyncOperation   `json:"operations,omitempty"`
	Selection             *DatabaseSyncSelection    `json:"selection,omitempty"`
	Pending               DatabaseSyncCounts        `json:"pending"`
	NeedsPreview          bool                      `json:"needsPreview"`
	RequestedKeys         []DatabaseCompareMapping  `json:"requestedKeys,omitempty"`
	RequestedFields       []DatabaseCompareMapping  `json:"requestedFields,omitempty"`
	KeyColumns            []DatabaseCompareMapping  `json:"keyColumns,omitempty"`
	ColumnMappings        []DatabaseCompareMapping  `json:"columnMappings,omitempty"`
	ID                    string                    `json:"id"`
	Status                string                    `json:"status"`
	Source                DatabaseCompareEndpoint   `json:"source"`
	Target                DatabaseCompareEndpoint   `json:"target"`
	Engine                string                    `json:"engine"`
	Mode                  string                    `json:"mode"`
	Update                bool                      `json:"update"`
	Delete                bool                      `json:"delete"`
	Summary               DatabaseDataDiffSummary   `json:"summary"`
	Planned               DatabaseSyncCounts        `json:"planned"`
	Batches               []DatabaseSyncBatch       `json:"batches"`
	Remaining             *DatabaseDataDiffSummary  `json:"remaining"`
	Warnings              []string                  `json:"warnings"`
	Error                 string                    `json:"error"`
	Statements            []string                  `json:"statements"`
	DDL                   []string                  `json:"ddl"`
}

type databaseSyncValueDigest struct {
	Hash [32]byte
	Null bool
}

type databaseSyncIntent struct {
	Kind       string
	Batch      int
	Bytes      int64
	Key        [][]byte
	DisplayKey []*string
	Source     []databaseSyncValueDigest
	Target     []databaseSyncValueDigest
}

type databaseSyncRecord struct {
	Version         int
	Job             DatabaseSyncJob
	Input           DatabaseSyncInput
	SourceSignature [32]byte
	TargetSignature [32]byte
	LayoutSignature [32]byte
	Intents         []databaseSyncIntent
	SourceIdentity  string
	TargetIdentity  string
	SchemaColumns   []string
	FullDigest      [32]byte
	ToolScoped      bool
}

var runningDatabaseSyncJobs sync.Map

func (s *Service) PreviewDatabaseSync(ctx context.Context, input DatabaseSyncInput) (DatabaseSyncJob, error) {
	if input.Mode == "" {
		input.Mode = "difference"
	}
	var included map[string]bool
	if input.IncludedDifferenceIDs != nil {
		if input.Mode != "difference" || input.ComparisonFingerprint == "" || len(input.ExcludedDifferenceIDs) != 0 {
			return DatabaseSyncJob{}, errors.New("逐行审批需要比较版本和明确选中的行")
		}
		included = databaseSyncExclusionSet(*input.IncludedDifferenceIDs)
		if len(included) == 0 || len(included) != len(*input.IncludedDifferenceIDs) {
			return DatabaseSyncJob{}, errors.New("逐行审批的行选择无效")
		}
	}
	if err := s.checkDatabaseMappingStamp(ctx, input.Comparison.Source, input.Comparison.Target, input.Mode, false, input.MappingStamp); err != nil {
		return DatabaseSyncJob{}, err
	}
	if input.GroupID != "" {
		if _, err := uuid.Parse(input.GroupID); err != nil {
			return DatabaseSyncJob{}, errors.New("同步作业组 ID 无效")
		}
	}
	plan := databaseSyncRecord{
		Version: 2, Input: input, ToolScoped: input.toolScoped, Job: DatabaseSyncJob{
			ID: uuid.NewString(), Status: "ready", Mode: input.Mode, Update: input.Update, Delete: input.Delete,
			Batches: []DatabaseSyncBatch{}, Warnings: []string{}, Statements: []string{}, DDL: []string{},
			RequestedKeys: input.Comparison.KeyColumns, RequestedFields: input.Comparison.ColumnMappings,
			Selection: &DatabaseSyncSelection{Selected: true, Revision: 1},
		},
	}
	if input.Comparison.Source.Table == "" || input.Comparison.Target.Table == "" {
		return plan.Job, errors.New("请选择源表和目标表")
	}
	input.Comparison.Offset = 0
	input.Comparison.Limit = 1
	input.Comparison.Kind = ""
	comparison := DatabaseDataCompareResult{
		Source: input.Comparison.Source, Target: input.Comparison.Target,
		ComparisonMode: "full", Consistency: "independentRepeatableRead",
	}
	var operations []DatabaseSyncOperation
	var writer *databaseSyncPlanWriter
	if input.Mode == "difference" {
		plan.Version = 3
		if err := s.ensureDatabaseSyncBatches(); err != nil {
			return plan.Job, err
		}
		writer = &databaseSyncPlanWriter{service: s, plan: &plan, limit: databaseSyncBatchSize}
		defer writer.discardUnpublished()
	}
	var err error
	plan.SourceSignature, err = s.databaseSyncSignature(comparison.Source)
	if err != nil {
		return plan.Job, err
	}
	plan.TargetSignature, err = s.databaseSyncSignature(comparison.Target)
	if err != nil {
		return plan.Job, err
	}
	if plan.SourceSignature == plan.TargetSignature && comparison.Source.Database == comparison.Target.Database &&
		comparison.Source.Schema == comparison.Target.Schema && comparison.Source.Table == comparison.Target.Table {
		return plan.Job, errors.New("请选择不同的源表和目标表")
	}
	err = s.withDatabaseComparison(ctx, comparison.Source, comparison.Target, func(ctx context.Context, source, target *sql.Tx, engine string) error {
		comparison.Engine = engine
		if input.toolScoped || included != nil && engine == DatabasePostgres && comparison.Source.Schema != "" && comparison.Target.Schema != "" {
			if err := pinDatabaseToolSync(ctx, source, target, engine, comparison.Source, comparison.Target, false); err != nil {
				return err
			}
		}
		switch input.Mode {
		case "schema", "full":
			return plan.previewWholeTable(ctx, source, target, &comparison)
		case "difference":
		default:
			return errors.New("同步方式无效")
		}
		observer := databaseCompareObserver{
			validate: func(from, to databaseCompareLayout, result *DatabaseDataCompareResult) error {
				if err := validateDatabaseSyncLayouts(plan.Job.Delete, from, to, result); err != nil {
					return err
				}
				plan.LayoutSignature = databaseSyncLayoutSignature(from, to)
				dialect := newDatabaseSyncDialect(engine, result.Target, result.KeyColumns, result.ColumnMappings, to.structure)
				plan.Job.Statements = dialect.previewStatements(plan.Job.Update, plan.Job.Delete)
				plan.Job.DDL = databaseSyncPreviewDDL(result.Engine, result.Target, from, to)
				var err error
				plan.SourceIdentity, err = databaseSyncTableIdentity(ctx, source, result.Engine, result.Source)
				if err != nil {
					return err
				}
				plan.TargetIdentity, err = databaseSyncTableIdentity(ctx, target, result.Engine, result.Target)
				if err != nil {
					return err
				}
				if plan.SourceIdentity == plan.TargetIdentity {
					return errors.New("两个连接指向同一个数据库表")
				}
				return nil
			},
			observe: func(difference DatabaseRowDifference, from, to databaseCompareGroup) error {
				if included != nil && !included[difference.ID] {
					return nil
				}
				intent, size, rowBytes := plan.makeIntent(difference.Kind, from, to)
				if intent.Kind == "" {
					return nil
				}
				delete(included, difference.ID)
				intent.DisplayKey = databaseSyncDisplayValues(difference.Key, 512)
				if err := writer.add(ctx, intent, size, rowBytes); err != nil {
					return err
				}
				if len(operations) < len(plan.Intents) {
					operations = append(operations, DatabaseSyncOperation{
						Source: databaseSyncDisplayValues(difference.Source, 512),
						Target: databaseSyncDisplayValues(difference.Target, 512),
					})
				}
				return nil
			},
		}
		return compareDatabaseData(ctx, source, target, input.Comparison, &comparison, &observer)
	})
	if err != nil {
		return plan.Job, err
	}
	plan.Job.Source, plan.Job.Target, plan.Job.Engine = comparison.Source, comparison.Target, comparison.Engine
	plan.Job.Summary = comparison.Summary
	plan.Job.ComparisonFingerprint = comparison.Fingerprint
	plan.Job.ComparisonChanged = input.ComparisonFingerprint != "" && input.ComparisonFingerprint != comparison.Fingerprint
	if plan.Job.ComparisonChanged {
		plan.Job.Selection.Selected = false
	} else if input.Selected != nil {
		plan.Job.Selection.Selected = *input.Selected
	}
	plan.Input.Comparison.Kind = ""
	plan.Job.Warnings = append(plan.Job.Warnings, comparison.Warnings...)
	plan.Input.Comparison.Source, plan.Input.Comparison.Target = comparison.Source, comparison.Target
	plan.Input.Comparison.KeyColumns, plan.Input.Comparison.ColumnMappings = comparison.KeyColumns, comparison.ColumnMappings
	plan.Input.Comparison.Offset, plan.Input.Comparison.Limit = 0, 1
	if comparison.ComparisonMode != "full" {
		plan.Job.Status = "blocked"
	}
	if input.IncludedDifferenceIDs != nil {
		if plan.Job.ComparisonChanged || len(included) != 0 || plan.Job.Status != "ready" {
			return plan.Job, errors.New("比较范围、行版本或所选差异已变化，请返回对比页重新审批")
		}
	}
	if writer != nil {
		if err := writer.flush(ctx); err != nil {
			return plan.Job, err
		}
		if len(input.ExcludedDifferenceIDs) != 0 && !plan.Job.ComparisonChanged && plan.Job.Status == "ready" {
			if err := s.setDatabaseSyncExclusions(ctx, &plan, input.ExcludedDifferenceIDs, true); err != nil {
				return plan.Job, err
			}
		}
		if len(plan.Job.Batches) == 0 && plan.Job.Status == "ready" {
			plan.Job.Status = "complete"
			plan.Job.Remaining = &comparison.Summary
		}
		plan.Job.Progress = &DatabaseSyncProgress{Phase: plan.Job.Status, TotalRows: plan.Job.Planned.rows(), TotalBatches: len(plan.Job.Batches)}
	}
	plan.Job.KeyColumns, plan.Job.ColumnMappings = comparison.KeyColumns, comparison.ColumnMappings
	plan.Input.ExcludedDifferenceIDs = nil
	plan.Input.Selected = nil
	if err := s.saveDatabaseSync(plan); err != nil {
		return plan.Job, err
	}
	if writer != nil {
		writer.published = true
	}
	job := plan.view()
	for i, operation := range operations {
		job.Operations[i].Source = operation.Source
		job.Operations[i].Target = operation.Target
	}
	return job, nil
}

func databaseSyncDisplayValues(values []*string, remaining int) []*string {
	var result []*string
	for _, value := range values {
		if remaining <= 0 || len(result) == 24 {
			truncated := "…"
			return append(result, &truncated)
		}
		if value != nil && len(*value) > remaining {
			end := remaining
			for end > 0 && !utf8.RuneStart((*value)[end]) {
				end--
			}
			short := (*value)[:end] + "…"
			return append(result, &short)
		}
		if value != nil {
			remaining -= len(*value)
		}
		result = append(result, value)
	}
	return result
}

func (plan *databaseSyncRecord) rebuildDataBatches() {
	plan.Job.Batches = nil
	plan.Job.Planned = DatabaseSyncCounts{Conflicts: plan.Job.Planned.Conflicts}
	for start := 0; start < len(plan.Intents); start += databaseSyncBatchSize {
		batch := DatabaseSyncBatch{Number: len(plan.Job.Batches) + 1, Status: "pending"}
		for _, item := range plan.Intents[start:min(start+databaseSyncBatchSize, len(plan.Intents))] {
			batch.add(item.Kind)
			plan.Job.Planned.add(item.Kind)
		}
		plan.Job.Batches = append(plan.Job.Batches, batch)
	}
}

func (c *DatabaseSyncCounts) add(kind string) {
	switch kind {
	case "sourceOnly":
		c.Inserts++
	case "targetOnly":
		c.Deletes++
	case "changed":
		c.Updates++
	default:
		c.Conflicts++
	}
}

func (c DatabaseSyncCounts) rows() int {
	return c.Inserts + c.Updates + c.Deletes
}

func (plan *databaseSyncRecord) makeIntent(kind string, from, to databaseCompareGroup) (databaseSyncIntent, int, int64) {
	switch kind {
	case "sourceOnly":
	case "targetOnly":
		if !plan.Job.Delete {
			return databaseSyncIntent{}, 0, 0
		}
	case "changed":
		if !plan.Job.Update {
			return databaseSyncIntent{}, 0, 0
		}
	default:
		plan.Job.Planned.add(kind)
		return databaseSyncIntent{}, 0, 0
	}
	key := from.row.fullKey
	if kind == "targetOnly" {
		key = to.row.fullKey
	}
	keyBytes := 0
	for _, part := range key {
		keyBytes += len(part)
	}
	if keyBytes > databaseSyncMaxKeyBytes {
		plan.Job.Planned.Conflicts++
		return databaseSyncIntent{}, 0, 0
	}
	var sourceBytes, targetBytes int64
	for _, value := range from.row.values {
		sourceBytes += int64(value.size)
	}
	for _, value := range to.row.values {
		targetBytes += int64(value.size)
	}
	// Bound both the persisted plan and the payload read at each endpoint.
	planBytes := keyBytes*2 + (len(from.row.values)+len(to.row.values))*180 + 1200
	return databaseSyncIntent{
		Kind: kind, Bytes: max(sourceBytes, targetBytes), Key: key, Source: databaseSyncDigest(from.row.values), Target: databaseSyncDigest(to.row.values),
	}, planBytes, max(sourceBytes, targetBytes)
}

func databaseSyncDigest(values []databaseComparedValue) []databaseSyncValueDigest {
	if values == nil {
		return nil
	}
	result := make([]databaseSyncValueDigest, len(values))
	for i, value := range values {
		result[i] = databaseSyncValueDigest{Hash: value.hash, Null: value.null}
	}
	return result
}

func validateDatabaseSyncLayouts(deleteRows bool, from, to databaseCompareLayout, result *DatabaseDataCompareResult) error {
	if from.bestEffort || to.bestEffort {
		return errors.New("同步需要支持一致性读取和事务写入的表")
	}
	if len(result.ColumnMappings) == 0 {
		return errors.New("请选择要同步的列")
	}
	sourceKeys, targetKeys := mappingNames(result.KeyColumns)
	fromColumns, toColumns := mappingNames(result.ColumnMappings)
	if !databaseSyncSafeKey(from.structure, sourceKeys) || !databaseSyncSafeKey(to.structure, targetKeys) {
		return errors.New("同步匹配键必须是两端非空的主键或唯一键")
	}
	for i, key := range sourceKeys {
		position := slices.Index(fromColumns, key)
		if position < 0 || toColumns[position] != targetKeys[i] {
			return errors.New("同步列必须包含两端匹配键的同一映射")
		}
	}
	if deleteRows && len(toColumns) != len(to.structure.Columns) {
		return errors.New("镜像删除需要比较目标表的全部列")
	}
	sourceMetadata, targetMetadata := comparisonColumnMap(from.structure.Columns), comparisonColumnMap(to.structure.Columns)
	for i, name := range fromColumns {
		if sourceMetadata[name].Type != targetMetadata[toColumns[i]].Type {
			return fmt.Errorf("同步列 %q 与 %q 的类型不同", name, toColumns[i])
		}
	}
	return nil
}

func mappingNames(mappings []DatabaseCompareMapping) ([]string, []string) {
	source, target := make([]string, len(mappings)), make([]string, len(mappings))
	for i, mapping := range mappings {
		source[i], target[i] = mapping.Source, mapping.Target
	}
	return source, target
}

func databaseSyncSafeKey(structure DatabaseTableStructure, columns []string) bool {
	columns = slices.Clone(columns)
	slices.Sort(columns)
	available := comparisonColumnMap(structure.Columns)
	for _, index := range structure.Indexes {
		if !index.orderable || !index.Unique {
			continue
		}
		candidate := slices.Clone(index.Columns)
		slices.Sort(candidate)
		if !slices.Equal(columns, candidate) {
			continue
		}
		if !slices.ContainsFunc(candidate, func(name string) bool { return available[name].Name == "" || available[name].Nullable }) {
			return true
		}
	}
	return false
}

func databaseSyncLayoutSignature(from, to databaseCompareLayout) [32]byte {
	type signedColumn struct {
		Column    DatabaseColumn
		Collation string
	}
	snapshot := func(layout databaseCompareLayout) []signedColumn {
		columns := make([]signedColumn, 0, len(layout.structure.Columns))
		for _, column := range layout.structure.Columns {
			columns = append(columns, signedColumn{Column: column, Collation: layout.metadata[column.Name].collation})
		}
		return columns
	}
	return databaseSyncFingerprint([]any{snapshot(from), snapshot(to), from.structure.Indexes, to.structure.Indexes})
}

func (s *Service) databaseSyncSignature(endpoint DatabaseCompareEndpoint) ([32]byte, error) {
	ws, err := s.getDatabaseWorkspace(endpoint.WorkspaceID)
	if err != nil {
		return [32]byte{}, err
	}
	ws.database.mu.Lock()
	defer ws.database.mu.Unlock()
	session := ws.database.sessions[endpoint.ConnectionID]
	if session == nil || session.ctx.Err() != nil {
		return [32]byte{}, errors.New("数据库尚未连接")
	}
	profile := session.profile
	profile.HasPassword = false
	profile.Name = ""
	return databaseSyncFingerprint(profile), nil
}

func databaseSyncFingerprint(value any) [32]byte {
	data, _ := json.Marshal(value)
	return sha256.Sum256(data)
}

func (s *Service) GetDatabaseSync(jobID string) (DatabaseSyncJob, error) {
	record, err := s.loadDatabaseSync(jobID)
	return record.view(), err
}

func (s *Service) saveDatabaseSync(record databaseSyncRecord) error {
	if _, err := s.db.SQL().Exec("CREATE TABLE IF NOT EXISTS database_sync_jobs (id TEXT PRIMARY KEY, payload BLOB NOT NULL)"); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = s.db.SQL().Exec("INSERT INTO database_sync_jobs (id,payload) VALUES (?,?) ON CONFLICT (id) DO UPDATE SET payload=excluded.payload", record.Job.ID, data)
	return err
}

func (s *Service) loadDatabaseSync(jobID string) (databaseSyncRecord, error) {
	var record databaseSyncRecord
	if _, err := uuid.Parse(jobID); err != nil {
		return record, errors.New("同步任务 ID 无效")
	}
	if _, err := s.db.SQL().Exec("CREATE TABLE IF NOT EXISTS database_sync_jobs (id TEXT PRIMARY KEY, payload BLOB NOT NULL)"); err != nil {
		return record, err
	}
	var data []byte
	err := s.db.SQL().QueryRow("SELECT payload FROM database_sync_jobs WHERE id=?", jobID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return record, errors.New("找不到同步任务")
	}
	if err != nil {
		return record, err
	}
	err = json.Unmarshal(data, &record)
	if err == nil && record.Version != 1 && record.Version != 2 && record.Version != 3 {
		err = errors.New("同步计划版本已变化，请重新预览")
	}
	return record, err
}

func databaseSyncQualified(engine string, endpoint DatabaseCompareEndpoint) string {
	return quoteDatabaseIdentifier(engine, endpoint.Schema) + "." + quoteDatabaseIdentifier(engine, endpoint.Table)
}

func databaseSyncSetUTC(ctx context.Context, tx *sql.Tx, engine string) error {
	if engine != DatabasePostgres {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "SET LOCAL DateStyle = 'ISO, YMD'")
	return err
}

func databaseSyncPlaceholder(engine, dataType string, position int) string {
	bind := dbPlaceholder(engine, position)
	if engine == DatabasePostgres && dataType != "bytea" {
		return "CAST(" + bind + " AS text)::" + dataType
	}
	return bind
}

func databaseSyncSQLValues(engine string, values [][]byte, columns []string, types map[string]string) []any {
	result := make([]any, len(values))
	for i, value := range values {
		if value == nil {
			continue
		}
		columnType := types[columns[i]]
		if columnType == "bytea" || strings.Contains(columnType, "binary") || strings.Contains(columnType, "blob") {
			result[i] = value
		} else {
			result[i] = string(value)
		}
	}
	return result
}
