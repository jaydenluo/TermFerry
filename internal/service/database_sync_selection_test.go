package service

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestDatabaseSyncSelectionRestoresGroup(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()

	group := uuid.NewString()
	keys := []DatabaseCompareMapping{{Source: "id", Target: "target_id"}}
	fields := []DatabaseCompareMapping{{Source: "payload", Target: "content"}}
	var records []databaseSyncRecord
	for i := range 2 {
		record := databaseSyncRecord{
			Version: 2, Input: DatabaseSyncInput{GroupID: group},
			Job: DatabaseSyncJob{
				ID: uuid.NewString(), Mode: "difference", Status: "ready", Delete: true,
				Target: DatabaseCompareEndpoint{Table: fmt.Sprintf("table_%d", i)}, RequestedKeys: keys, RequestedFields: fields,
				Selection: &DatabaseSyncSelection{Selected: true, Revision: 1},
			},
		}
		for _, kind := range []string{"sourceOnly", "changed", "targetOnly"} {
			for _, key := range []string{"a", "b"} {
				record.Intents = append(record.Intents, databaseSyncIntent{Kind: kind, Key: [][]byte{[]byte(key)}, DisplayKey: []*string{&key}})
			}
		}
		record.rebuildDataBatches()
		if err := svc.saveDatabaseSync(record); err != nil {
			t.Fatal(err)
		}
		input := DatabaseSyncSelectionInput{JobID: record.Job.ID, DatabaseSyncSelection: DatabaseSyncSelection{
			Selected: i == 0, Revision: 1, Excluded: []string{record.Intents[i].id(), record.Intents[i+2].id(), record.Intents[i+4].id()},
		}}
		job, err := svc.SaveDatabaseSyncSelection(input)
		if err != nil {
			t.Fatal(err)
		}
		record.Job = job
		records = append(records, record)
	}

	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := svc.GetDatabaseSyncGroup(records[1].Job.ID)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("group restore: %d / %v", len(jobs), err)
	}
	for i, job := range jobs {
		if job.ID != records[i].Job.ID || job.Selection.Selected != (i == 0) ||
			!slices.Equal(job.Selection.Excluded, records[i].Job.Selection.Excluded) ||
			!slices.Equal(job.RequestedKeys, keys) || !slices.Equal(job.RequestedFields, fields) ||
			job.Pending != (DatabaseSyncCounts{Inserts: 1, Updates: 1, Deletes: 1}) ||
			job.Operations[i].ID != records[i].Intents[i].id() || !job.Operations[i].Editable {
			t.Fatalf("restore table %d: %+v", i, job)
		}
	}
	job := jobs[1]
	input := DatabaseSyncSelectionInput{JobID: job.ID, DatabaseSyncSelection: DatabaseSyncSelection{
		Selected: true, Revision: job.Selection.Revision, Excluded: job.Selection.Excluded[1:],
	}}
	updated, err := svc.SaveDatabaseSyncSelection(input)
	if err != nil || !updated.Selection.Selected || updated.Pending != (DatabaseSyncCounts{Inserts: 2, Updates: 1, Deletes: 1}) {
		t.Fatalf("edit restored selection: %+v / %v", updated, err)
	}
	if _, err := svc.SaveDatabaseSyncSelection(input); err == nil {
		t.Fatal("accepted a stale selection revision")
	}
}

func TestDatabaseSyncSelectionLegacyAndCommittedBatches(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	record := databaseSyncRecord{Version: 1, Job: DatabaseSyncJob{ID: uuid.NewString(), Status: "ready", Mode: "difference", Delete: true}}
	if err := svc.saveDatabaseSync(record); err != nil {
		t.Fatal(err)
	}
	job, err := svc.RunDatabaseSync(context.Background(), DatabaseSyncRunInput{JobID: record.Job.ID})
	if err != nil || job.Status != "blocked" || !job.NeedsPreview || job.Delete {
		t.Fatalf("legacy job should require preview with deletion off: %+v / %v", job, err)
	}

	record.Version = 2
	record.Job.Status = "paused"
	record.Job.Selection = &DatabaseSyncSelection{Selected: true, Revision: 1}
	for i := range databaseSyncBatchSize + 2 {
		record.Intents = append(record.Intents, databaseSyncIntent{Kind: "sourceOnly", Key: [][]byte{[]byte(fmt.Sprint(i))}})
	}
	record.rebuildDataBatches()
	record.Job.Batches[0].Status = "committed"
	if err := svc.saveDatabaseSync(record); err != nil {
		t.Fatal(err)
	}
	input := DatabaseSyncSelectionInput{JobID: record.Job.ID, DatabaseSyncSelection: DatabaseSyncSelection{
		Selected: true, Revision: 1, Excluded: []string{record.Intents[0].id()},
	}}
	if _, err := svc.SaveDatabaseSyncSelection(input); err == nil {
		t.Fatal("committed operation was editable")
	}
	input.Excluded = []string{record.Intents[databaseSyncBatchSize].id()}
	job, err = svc.SaveDatabaseSyncSelection(input)
	if err != nil || job.Batches[0].Status != "committed" || job.Batches[0].Inserts != databaseSyncBatchSize ||
		job.Pending.Inserts != 1 || job.Operations[0].Editable || !job.Operations[databaseSyncBatchSize].Editable {
		t.Fatalf("adjust pending batch without reslicing committed journal: %+v / %v", job.Pending, err)
	}
}
