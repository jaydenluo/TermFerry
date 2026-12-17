package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDatabaseSyncBatchBoundaries(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.ensureDatabaseSyncBatches(); err != nil {
		t.Fatal(err)
	}
	record := &databaseSyncRecord{Version: 3, Job: DatabaseSyncJob{
		ID: uuid.NewString(), Mode: "difference", Status: "ready",
		Selection: &DatabaseSyncSelection{Selected: true, Revision: 1},
	}}
	writer := databaseSyncPlanWriter{service: svc, plan: record, limit: databaseSyncBatchSize}
	ctx := context.Background()
	const total = 7203
	for i := range total {
		width := int64(32)
		if i == 7200 || i == 7201 {
			width = 9 << 20
		}
		intent := databaseSyncIntent{Kind: "sourceOnly", Bytes: width,
			Key: [][]byte{[]byte(strconv.Itoa(i / 10)), []byte(strconv.Itoa(i % 10))}}
		if err := writer.add(ctx, intent, 1600, width); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.flush(ctx); err != nil {
		t.Fatal(err)
	}
	count, largest := 0, 0
	var last string
	for i, batch := range record.Job.Batches {
		intents, err := svc.databaseSyncIntents(ctx, record, i)
		if err != nil || batch.Bytes > databaseSyncMaxPlanBytes || len(intents) != batch.Inserts || len(intents) == 0 {
			t.Fatalf("batch %d: %+v, intents=%d, err=%v", i, batch, len(intents), err)
		}
		largest = max(largest, len(intents))
		for _, item := range intents {
			if item.Batch != i+1 || string(item.Key[0]) != strconv.Itoa(count/10) || string(item.Key[1]) != strconv.Itoa(count%10) {
				t.Fatalf("unexpected key at %d: %q in batch %d", count, item.Key, item.Batch)
			}
			count++
			last = item.id()
		}
	}
	if count != total || largest != databaseSyncMaxRows || len(record.Intents) >= count {
		t.Fatalf("planned %d rows, largest batch %d, sample %d", count, largest, len(record.Intents))
	}
	if err := svc.setDatabaseSyncExclusions(ctx, record, []string{last}, false); err != nil || record.Job.Planned.Inserts != total-1 {
		t.Fatalf("exclude last key outside preview: %+v, %v", record.Job.Planned, err)
	}
	writer.discardUnpublished()
	var remaining int
	if err := svc.db.SQL().QueryRow("SELECT count(*) FROM database_sync_plan_batches WHERE job_id=?", record.Job.ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("abandoned preview retained %d batches: %v", remaining, err)
	}
}

func TestDatabaseSyncPreflightLoad(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	pool := svc.db.SQL()
	pool.SetMaxOpenConns(4)
	check := func(elapsed time.Duration, size int64, want int) {
		t.Helper()
		if got := databaseSyncCheckParallelism(elapsed, size, pool, pool); got != want {
			t.Fatalf("latency=%v, bytes=%d, pool=%+v: got %d workers, want %d", elapsed, size, pool.Stats(), got, want)
		}
	}
	check(time.Millisecond, 100, 1)
	check(time.Second, 100, 2)
	check(time.Second, 9<<20, 1)
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	check(time.Second, 100, 1)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	check(time.Second, 100, 2)
	pool.SetMaxOpenConns(3)
	check(time.Second, 100, 1)
}

func TestDatabaseSyncCanceledSelectionScan(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	record := &databaseSyncRecord{Version: 3, Job: DatabaseSyncJob{
		Batches: []DatabaseSyncBatch{{Status: "pending"}}, Selection: &DatabaseSyncSelection{},
	}}
	if err := svc.setDatabaseSyncExclusions(ctx, record, []string{"excluded"}, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled preview selection scan, got %v", err)
	}
}
