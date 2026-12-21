package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
)

type DatabaseSyncSelection struct {
	Revision int      `json:"revision"`
	Selected bool     `json:"selected"`
	Excluded []string `json:"excluded"`
}

type DatabaseSyncSelectionInput struct {
	JobID string `json:"jobId"`
	DatabaseSyncSelection
}

type DatabaseSyncOperation struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Key      []*string `json:"key"`
	Source   []*string `json:"source,omitempty"`
	Target   []*string `json:"target,omitempty"`
	Editable bool      `json:"editable"`
}

func (intent databaseSyncIntent) id() string {
	digest := databaseSyncFingerprint([]any{intent.Kind, intent.Key})
	return hex.EncodeToString(digest[:])
}

func (record databaseSyncRecord) needsPreview() bool {
	return record.Job.NeedsPreview || record.Job.Status == "conflict" || (record.Job.Mode == "difference" && record.Job.Selection == nil && record.Job.Status != "complete")
}

func (record databaseSyncRecord) view() DatabaseSyncJob {
	job := record.Job
	if job.Mode == "difference" {
		if record.Input.IncludedDifferenceIDs != nil {
			job.IncludedDifferenceIDs = *record.Input.IncludedDifferenceIDs
		}
		comparison := record.Input.Comparison
		if job.ComparisonFingerprint != "" {
			comparison.KeyColumns, comparison.ColumnMappings = job.RequestedKeys, job.RequestedFields
		}
		job.Comparison = &comparison
	}
	job.NeedsPreview = record.needsPreview()
	if job.NeedsPreview && job.Mode == "difference" && job.Selection == nil {
		job.Delete = false
		if job.Status != "conflict" {
			job.Status = "blocked"
			job.Error = "旧同步作业缺少逐行选择，请重新预览"
		}
	}
	job.Pending = DatabaseSyncCounts{}
	for _, batch := range job.Batches {
		if !databaseSyncFinished(batch.Status) {
			for _, kind := range batch.Recovered {
				switch kind {
				case "sourceOnly":
					job.Pending.Inserts--
				case "changed":
					job.Pending.Updates--
				case "targetOnly":
					job.Pending.Deletes--
				}
			}
			job.Pending.Inserts += batch.Inserts
			job.Pending.Updates += batch.Updates
			job.Pending.Deletes += batch.Deletes
			job.Pending.DDL += batch.DDL
		}
	}
	if job.Selection != nil {
		job.Operations = make([]DatabaseSyncOperation, 0, len(record.Intents))
		for i, intent := range record.Intents {
			index := i / databaseSyncBatchSize
			if record.Version >= 3 {
				index = intent.Batch - 1
			}
			job.Operations = append(job.Operations, DatabaseSyncOperation{
				ID: intent.id(), Kind: intent.Kind, Key: intent.DisplayKey,
				Editable: record.canEditBatch(index) && record.Job.Batches[index].Recovered[intent.id()] == "",
			})
		}
	}
	return job
}

func (record databaseSyncRecord) canEditSelection() bool {
	if len(record.Job.RetryIDs) > 0 || record.Job.Selection == nil || record.needsPreview() {
		return false
	}
	switch record.Job.Status {
	case "ready", "running", "paused", "failed":
		return true
	default:
		return false
	}
}

func (record databaseSyncRecord) canEditBatch(index int) bool {
	if !record.canEditSelection() {
		return false
	}
	status := record.Job.Batches[index].Status
	return status == "pending" || status == "failed"
}

func (s *Service) GetDatabaseSyncGroup(jobID string) ([]DatabaseSyncJob, error) {
	anchor, err := s.loadDatabaseSync(jobID)
	if err != nil {
		return nil, err
	}
	if anchor.Input.GroupID == "" {
		return []DatabaseSyncJob{anchor.view()}, nil
	}
	rows, err := s.db.SQL().Query(`SELECT payload FROM database_sync_jobs
		WHERE json_extract(CAST(payload AS TEXT), '$.Input.groupId')=? ORDER BY rowid`, anchor.Input.GroupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []DatabaseSyncJob
	for rows.Next() {
		var data []byte
		var record databaseSyncRecord
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &record); err != nil {
			return nil, err
		}
		jobs = append(jobs, record.view())
	}
	return jobs, rows.Err()
}

func (s *Service) SaveDatabaseSyncSelection(input DatabaseSyncSelectionInput) (DatabaseSyncJob, error) {
	lockKey := s.dataDir + ":" + input.JobID
	if _, running := runningDatabaseSyncJobs.LoadOrStore(lockKey, struct{}{}); running {
		return DatabaseSyncJob{}, errors.New("同步任务正在运行")
	}
	defer runningDatabaseSyncJobs.Delete(lockKey)
	record, err := s.loadDatabaseSync(input.JobID)
	if err != nil {
		return DatabaseSyncJob{}, err
	}
	if !record.canEditSelection() {
		return record.view(), errors.New("当前同步作业无法调整选择")
	}
	selection := record.Job.Selection
	if input.Revision != selection.Revision {
		return record.view(), errors.New("同步选择已变化，请重新读取作业")
	}
	if err := s.setDatabaseSyncExclusions(context.Background(), &record, input.Excluded, false); err != nil {
		return record.view(), err
	}
	record.Job.Review = nil
	record.Job.Failures = slices.DeleteFunc(record.Job.Failures, func(f DatabaseSyncFailure) bool { return slices.Contains(input.Excluded, f.ID) })
	selection.Selected = input.Selected
	if input.Selected {
		record.Job.ComparisonChanged = false
	}
	selection.Revision++
	return record.view(), s.saveDatabaseSync(record)
}

func (record *databaseSyncRecord) setExcluded(excluded []string) error {
	selection := record.Job.Selection
	next := make(map[string]bool, len(excluded))
	for _, id := range excluded {
		if next[id] {
			return errors.New("同步计划中的操作选择无效")
		}
		next[id] = true
	}
	counts := make([]DatabaseSyncCounts, len(record.Job.Batches))
	for i, intent := range record.Intents {
		id, index := intent.id(), i/databaseSyncBatchSize
		if !record.canEditBatch(index) && next[id] != slices.Contains(selection.Excluded, id) {
			return errors.New("无法调整已经提交或正在核对的批次")
		}
		if next[id] {
			delete(next, id)
		} else {
			counts[index].add(intent.Kind)
		}
	}
	if len(next) != 0 {
		return errors.New("同步计划中的操作选择无效")
	}
	selection.Excluded = excluded
	if record.Job.Mode == "difference" {
		record.Job.Planned = DatabaseSyncCounts{Conflicts: record.Job.Planned.Conflicts}
		for i, count := range counts {
			record.Job.Batches[i].DatabaseSyncCounts = count
			record.Job.Planned.Inserts += count.Inserts
			record.Job.Planned.Updates += count.Updates
			record.Job.Planned.Deletes += count.Deletes
		}
	}
	return nil
}

func databaseSyncSelected(intents []databaseSyncIntent, excluded map[string]bool) []databaseSyncIntent {
	if len(excluded) == 0 {
		return intents
	}
	selected := make([]databaseSyncIntent, 0, len(intents))
	for _, intent := range intents {
		if !excluded[intent.id()] {
			selected = append(selected, intent)
		}
	}
	return selected
}
