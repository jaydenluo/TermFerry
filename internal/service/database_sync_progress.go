package service

import (
	"context"
	"database/sql"
	"time"
)

type DatabaseSyncProgress struct {
	Phase           string   `json:"phase"`
	TotalRows       int      `json:"totalRows"`
	CompletedRows   int      `json:"completedRows"`
	TotalBatches    int      `json:"totalBatches"`
	CheckedBatches  int      `json:"checkedBatches"`
	DoneBatches     int      `json:"doneBatches"`
	BatchRows       int      `json:"batchRows"`
	Concurrency     int      `json:"concurrency"`
	PeakConcurrency int      `json:"peakConcurrency"`
	RowsPerSecond   float64  `json:"rowsPerSecond"`
	BytesPerSecond  float64  `json:"bytesPerSecond"`
	ETASeconds      *float64 `json:"etaSeconds,omitempty"`
}

type databaseSyncCheck struct {
	index  int
	status string
	err    error
}

func (s *Service) runDatabaseSyncPlan(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord) (DatabaseSyncJob, error) {
	job := &record.Job
	progress := &DatabaseSyncProgress{Phase: "checking", TotalRows: job.Planned.rows(), TotalBatches: len(job.Batches), Concurrency: 1}
	job.Progress = progress
	excluded := databaseSyncExclusionSet(job.Selection.Excluded)
	for _, batch := range job.Batches {
		if databaseSyncFinished(batch.Status) {
			progress.DoneBatches++
			progress.CompletedRows += batch.DatabaseSyncCounts.rows()
		} else {
			progress.CompletedRows += len(batch.Recovered)
			for id := range batch.Recovered {
				excluded[id] = true
			}
		}
	}
	progress.CheckedBatches = progress.DoneBatches
	finish := func(status string, err error) (DatabaseSyncJob, error) {
		if status == "stale" {
			job.NeedsPreview = true
			status = "paused"
		}
		job.Status, progress.Phase, progress.Concurrency, progress.ETASeconds = status, status, 0, nil
		if err != nil {
			job.Error = err.Error()
		}
		return record.view(), s.saveDatabaseSync(*record)
	}

	// Only validation runs in parallel. Preserve ordered target writes for
	// triggers, constraints and commit recovery.
	if err := s.saveDatabaseSync(*record); err != nil {
		return record.view(), err
	}
	concurrency := 1
	lastSave := time.Now()
	for index := 0; index < len(job.Batches); {
		if err := ctx.Err(); err != nil {
			return finish("paused", err)
		}
		checks := make([]int, 0, concurrency)
		var bytes int64
		for index < len(job.Batches) && len(checks) < concurrency {
			batch := job.Batches[index]
			if !databaseSyncFinished(batch.Status) {
				// A latency sample from narrow rows must not schedule a wide
				// batch alongside another worker when the payload changes.
				if len(checks) != 0 && (bytes > 4<<20 || batch.Bytes > 4<<20 || bytes+batch.Bytes > databaseSyncMaxPlanBytes) {
					break
				}
				checks = append(checks, index)
				bytes += batch.Bytes
			}
			index++
		}
		if len(checks) == 0 {
			continue
		}
		start := time.Now()
		results := make(chan databaseSyncCheck, len(checks))
		for _, check := range checks {
			go func() {
				batch := job.Batches[check]
				checkCommit := batch.Status == "applying" || batch.Status == "unknown"
				intents, err := s.databaseSyncIntents(ctx, record, check)
				status := batch.Status
				if err == nil {
					selected := databaseSyncSelected(intents, excluded)
					status = "validated"
					if len(selected) != 0 {
						status, err = applyDatabaseSyncBatch(ctx, source, target, record, selected, checkCommit, nil)
					}
				}
				results <- databaseSyncCheck{index: check, status: status, err: err}
			}()
		}
		var verified []int
		var failure *databaseSyncCheck
		for range checks {
			result := <-results
			if result.status == "verified" {
				verified = append(verified, result.index)
			}
			if result.err != nil && (failure == nil || result.index < failure.index) {
				failure = &result
			}
		}
		for _, i := range verified {
			b := &job.Batches[i]
			b.Status, b.Error = "verified", ""
			job.Failures = nil
			progress.DoneBatches++
			progress.CompletedRows += b.DatabaseSyncCounts.rows() - len(b.Recovered)
		}
		if failure != nil {
			batch := &job.Batches[failure.index]
			batch.Status, batch.Error = failure.status, failure.err.Error()
			return finish(databaseSyncJobStatus(failure.status), failure.err)
		}
		progress.CheckedBatches += len(checks)
		progress.Concurrency = len(checks)
		progress.PeakConcurrency = max(progress.PeakConcurrency, len(checks))
		concurrency = databaseSyncCheckParallelism(time.Since(start), bytes/int64(len(checks)), source, target)
		if time.Since(lastSave) >= time.Second {
			if err := s.saveDatabaseSync(*record); err != nil {
				return record.view(), err
			}
			lastSave = time.Now()
		}
	}

	progress.Phase, progress.Concurrency = "writing", 1
	if err := s.saveDatabaseSync(*record); err != nil {
		return record.view(), err
	}
	start := time.Now()
	initialRows := progress.CompletedRows
	var writtenBytes int64
	for index := range job.Batches {
		batch := &job.Batches[index]
		if databaseSyncFinished(batch.Status) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return finish("paused", err)
		}
		intents, err := s.databaseSyncIntents(ctx, record, index)
		if err != nil {
			return finish("paused", err)
		}
		selected := databaseSyncSelected(intents, excluded)
		progress.BatchRows = len(selected)
		status := "skipped"
		if len(selected) != 0 {
			checkCommit := batch.Status == "applying" || batch.Status == "unknown"
			status, err = applyDatabaseSyncBatch(ctx, source, target, record, selected, checkCommit, func() error {
				batch.Status, batch.Error = "applying", ""
				return s.saveDatabaseSync(*record)
			})
		}
		batch.Status = status
		batch.Error = ""
		if err != nil {
			batch.Error = err.Error()
			return finish(databaseSyncJobStatus(status), err)
		}
		job.Failures = nil
		progress.DoneBatches++
		progress.CompletedRows += len(selected)
		if status == "committed" {
			for _, intent := range selected {
				writtenBytes += intent.Bytes
			}
		}
		seconds := time.Since(start).Seconds()
		progress.RowsPerSecond = float64(progress.CompletedRows-initialRows) / seconds
		progress.BytesPerSecond = float64(writtenBytes) / seconds
		if progress.RowsPerSecond > 0 && progress.CompletedRows > initialRows && progress.CompletedRows < progress.TotalRows {
			remaining := float64(progress.TotalRows-progress.CompletedRows) / progress.RowsPerSecond
			progress.ETASeconds = &remaining
		} else {
			progress.ETASeconds = nil
		}
		if err := s.saveDatabaseSync(*record); err != nil {
			return record.view(), err
		}
	}
	progress.Phase, progress.ETASeconds = "verifying", nil
	if err := s.saveDatabaseSync(*record); err != nil {
		return record.view(), err
	}
	return s.reviewDatabaseSync(ctx, record, true)
}

func databaseSyncJobStatus(batchStatus string) string {
	switch batchStatus {
	case "conflict", "failed", "stale":
		return batchStatus
	default:
		return "paused"
	}
}

func databaseSyncCheckParallelism(duration time.Duration, bytes int64, source, target *sql.DB) int {
	if duration < 50*time.Millisecond || bytes > 4<<20 || source.Stats().InUse > 0 || target.Stats().InUse > 0 {
		return 1
	}
	sourceLimit, targetLimit := source.Stats().MaxOpenConnections, target.Stats().MaxOpenConnections
	if source == target && sourceLimit > 0 && sourceLimit < 4 {
		return 1
	}
	if sourceLimit == 1 || targetLimit == 1 {
		return 1
	}
	return 2
}
