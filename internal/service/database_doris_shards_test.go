package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestDorisShardBounds(t *testing.T) {
	for _, tc := range []struct {
		name                string
		count, width, parts int
	}{
		{"rows", 50001, 1, 2}, {"wide", 2, 9 << 20, 2}, {"exact", 1, dorisMaxBatchBytes - 10, 1}, {"oversize", 1, dorisMaxBatchBytes - 9, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := map[string]any{"v": strings.Repeat("a", tc.width)}
			rows := make([]map[string]any, tc.count)
			for i := range rows {
				rows[i] = row
			}
			snapshot, err := stageDorisRows(context.Background(), DorisTable{Model: "duplicate", Columns: []DorisColumn{{Name: "v"}}}, DorisStreamLoadInput{Columns: []string{"v"}, Rows: rows})
			if tc.parts == 0 {
				if err == nil || !strings.Contains(err.Error(), "第 1 行") {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer snapshot.close()
			if len(snapshot.parts) != tc.parts {
				t.Fatal(snapshot.parts)
			}
			next := 1
			for i, p := range snapshot.parts {
				data, err := snapshot.payload(i)
				if err != nil || p.First != next || p.Last-p.First >= 50000 || len(data) > dorisMaxBatchBytes || dorisDigest(data) != p.Digest {
					t.Fatal(p, err)
				}
				next = p.Last + 1
			}
			if next != tc.count+1 {
				t.Fatal(next)
			}
		})
	}
}

func TestDorisShardKeysAndPartitions(t *testing.T) {
	meta := DorisTable{Model: "duplicate", Database: "main", Name: "items", Keys: []string{"id"}, Columns: []DorisColumn{{Name: "id", Type: "BIGINT", IsKey: true}, {Name: "v", Type: "BIGINT"}}, DDL: "  `v` BIGINT SUM NOT NULL,\nPARTITION BY RANGE(`id`) (PARTITION a VALUES LESS THAN (2), PARTITION b VALUES LESS THAN (3))", Distribution: "DISTRIBUTED BY HASH(`id`) BUCKETS 1", Partitions: []map[string]any{{"PartitionName": "a"}, {"PartitionName": "b"}}}
	ctx := context.Background()
	rows := make([]map[string]any, 50002)
	for i := range rows {
		rows[i] = map[string]any{"id": 1, "v": 1}
	}
	rows[50001] = map[string]any{"id": 2, "v": 5}
	input := DorisStreamLoadInput{Rows: rows, Columns: []string{"id", "v"}, transfer: &DorisTransferInput{}}
	for _, model := range []string{"duplicate", "aggregate"} {
		t.Run(model, func(t *testing.T) {
			meta.Model = model
			snapshot, err := stageDorisRows(ctx, meta, input)
			if err != nil {
				t.Fatal(err)
			}
			defer snapshot.close()
			if len(snapshot.parts) != 2 || snapshot.parts[1].First != 50001 {
				t.Fatal(snapshot.parts)
			}
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec("CREATE TABLE items(id INTEGER,v INTEGER)"); err != nil {
				t.Fatal(err)
			}
			plan := snapshot.plan
			want, err := plan.predict(ctx, db, snapshot, 0)
			if err != nil {
				t.Fatal(err)
			}
			prefix := "WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<50000) INSERT INTO items SELECT 1,1 FROM seq"
			suffix := "INSERT INTO items VALUES(1,1),(2,5)"
			if model == "aggregate" {
				prefix = "INSERT INTO items VALUES(1,50000)"
				suffix = "UPDATE items SET v=v+1; INSERT INTO items VALUES(2,5)"
			}
			if _, err = db.Exec(prefix); err != nil {
				t.Fatal(err)
			}
			got, err := plan.predict(ctx, db, snapshot, 1)
			if err != nil || got != want {
				t.Fatalf("resume %s want %s: %v", got, want, err)
			}
			if _, err = db.Exec(suffix); err != nil {
				t.Fatal(err)
			}
			if err = plan.verify(ctx, db, &DorisStreamLoadResult{ExpectedDigest: want}); err != nil {
				t.Fatal(err)
			}
		})
	}
	rows[50001]["id"] = 3
	if _, err := stageDorisRows(ctx, meta, input); err == nil || !strings.Contains(err.Error(), "分区") {
		t.Fatal(err)
	}
	meta.Model = "unique"
	for i := 0; i < 50000; i++ {
		rows[i]["id"] = i - 50000
	}
	rows[50000]["id"] = "-050000"
	if _, err := stageDorisRows(ctx, meta, input); err == nil || !strings.Contains(err.Error(), "50001 行 Unique Key") {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stageDorisRows(canceled, meta, input); err != context.Canceled {
		t.Fatal(err)
	}
}
