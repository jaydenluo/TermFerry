package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

type databaseSyncPlanWriter struct {
	service     *Service
	plan        *databaseSyncRecord
	intents     []databaseSyncIntent
	batch       DatabaseSyncBatch
	limit       int
	planBytes   int
	sampleBytes int
	published   bool
}

func (s *Service) ensureDatabaseSyncBatches() error {
	_, err := s.db.SQL().Exec(`CREATE TABLE IF NOT EXISTS database_sync_plan_batches (
		job_id TEXT NOT NULL, number INTEGER NOT NULL, payload BLOB NOT NULL,
		PRIMARY KEY (job_id, number)) WITHOUT ROWID`)
	return err
}

func (writer *databaseSyncPlanWriter) add(ctx context.Context, intent databaseSyncIntent, size int, rowBytes int64) error {
	if len(writer.intents) > 0 && (len(writer.intents) >= writer.limit ||
		writer.planBytes+size > databaseSyncMaxPlanBytes || writer.batch.Bytes+rowBytes > databaseSyncMaxPlanBytes) {
		if err := writer.flush(ctx); err != nil {
			return err
		}
	}
	intent.Batch = len(writer.plan.Job.Batches) + 1
	stored := intent
	stored.DisplayKey = nil
	writer.intents = append(writer.intents, stored)
	writer.batch.add(intent.Kind)
	writer.planBytes += size
	writer.batch.Bytes += rowBytes
	if writer.plan.Job.Planned.rows() == len(writer.plan.Intents) &&
		len(writer.plan.Intents) < databaseSyncMaxRows && writer.sampleBytes+size <= 2<<20 {
		sample := intent
		sample.Source, sample.Target = nil, nil
		writer.plan.Intents = append(writer.plan.Intents, sample)
		writer.sampleBytes += size
	}
	writer.plan.Job.Planned.add(intent.Kind)
	return nil
}

func (writer *databaseSyncPlanWriter) flush(ctx context.Context) error {
	if len(writer.intents) == 0 {
		return nil
	}
	payload, err := json.Marshal(writer.intents)
	if err != nil {
		return err
	}
	writer.batch.Number = len(writer.plan.Job.Batches) + 1
	writer.batch.Status = "pending"
	_, err = writer.service.db.SQL().ExecContext(ctx,
		"INSERT INTO database_sync_plan_batches (job_id,number,payload) VALUES (?,?,?)",
		writer.plan.Job.ID, writer.batch.Number, payload)
	if err != nil {
		return err
	}
	writer.plan.Job.Batches = append(writer.plan.Job.Batches, writer.batch)
	// Aim for 4 MiB per batch based on the last observed rows. Leave room to
	// grow on narrow rows, and always enforce the hard boundaries in add.
	if writer.batch.Number >= 2 || writer.batch.Bytes >= 4<<20 {
		width := max(1, (writer.batch.Bytes+int64(len(writer.intents))-1)/int64(len(writer.intents)))
		writer.limit = int(min(int64(databaseSyncMaxRows), max(1, (4<<20)/width), int64(writer.limit*2)))
	}
	writer.intents, writer.batch, writer.planBytes = nil, DatabaseSyncBatch{}, 0
	return nil
}

func (writer *databaseSyncPlanWriter) discardUnpublished() {
	if !writer.published && len(writer.plan.Job.Batches) != 0 {
		_, _ = writer.service.db.SQL().Exec("DELETE FROM database_sync_plan_batches WHERE job_id=?", writer.plan.Job.ID)
	}
}

func (s *Service) databaseSyncIntents(ctx context.Context, record *databaseSyncRecord, index int) ([]databaseSyncIntent, error) {
	if record.Version < 3 {
		return record.Intents[index*databaseSyncBatchSize : min((index+1)*databaseSyncBatchSize, len(record.Intents))], nil
	}
	var payload []byte
	err := s.db.SQL().QueryRowContext(ctx, "SELECT payload FROM database_sync_plan_batches WHERE job_id=? AND number=?",
		record.Job.ID, index+1).Scan(&payload)
	if err != nil {
		return nil, err
	}
	var intents []databaseSyncIntent
	err = json.Unmarshal(payload, &intents)
	return intents, err
}

// The immutable plan stays on disk. Check selection changes a batch at a time.
func (s *Service) setDatabaseSyncExclusions(ctx context.Context, record *databaseSyncRecord, excluded []string, handoff bool) error {
	if record.Version < 3 {
		return record.setExcluded(excluded)
	}
	if slices.Equal(excluded, record.Job.Selection.Excluded) {
		return nil
	}
	wanted := make(map[string]bool, len(excluded))
	for _, id := range excluded {
		if wanted[id] {
			return errors.New("同步计划中的操作选择无效")
		}
		wanted[id] = true
	}
	previous := databaseSyncExclusionSet(record.Job.Selection.Excluded)
	matched := make([]string, 0, len(wanted))
	batches := slices.Clone(record.Job.Batches)
	planned := DatabaseSyncCounts{Conflicts: record.Job.Planned.Conflicts}
	for index := range batches {
		intents, err := s.databaseSyncIntents(ctx, record, index)
		if err != nil {
			return err
		}
		counts := DatabaseSyncCounts{}
		for _, intent := range intents {
			id := intent.id()
			if (!record.canEditBatch(index) || batches[index].Recovered[id] != "") && wanted[id] != previous[id] {
				return errors.New("无法调整已经提交或正在核对的批次")
			}
			if wanted[id] {
				matched = append(matched, id)
				continue
			}
			counts.add(intent.Kind)
			planned.add(intent.Kind)
		}
		batches[index].DatabaseSyncCounts = counts
	}
	if !handoff && len(matched) != len(wanted) {
		return errors.New("同步计划中的操作选择无效")
	}
	record.Job.Batches, record.Job.Planned = batches, planned
	record.Job.Selection.Excluded = matched
	if record.Job.Progress != nil {
		record.Job.Progress.TotalRows = planned.rows()
	}
	return nil
}

func databaseSyncExclusionSet(ids []string) map[string]bool {
	result := make(map[string]bool, len(ids))
	for _, id := range ids {
		result[id] = true
	}
	return result
}

func databaseSyncKeyString(parts [][]byte) string {
	var key strings.Builder
	for _, part := range parts {
		// A separator alone is ambiguous for text and binary composite keys.
		key.WriteString(strconv.Itoa(len(part)))
		key.WriteByte(':')
		key.Write(part)
	}
	return key.String()
}
