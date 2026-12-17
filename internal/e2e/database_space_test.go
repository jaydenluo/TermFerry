package e2e

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseSpaceThroughSSH(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	workspace := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			password := os.Getenv("TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_PASSWORD")
			profile, err := svc.SaveDatabaseProfile(workspace.WorkspaceID, service.DatabaseConnectionInput{Profile: service.DatabaseProfile{
				Name: "Space fixture", Engine: engine, Transport: "tcp", Host: "127.0.0.1", Username: "termferry", Database: "termferry",
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, workspace.WorkspaceID, profile.ID, password); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(workspace.WorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			create := []string{`CREATE TABLE tf_space (id int PRIMARY KEY, content varchar(128)) PARTITION BY RANGE (id)
				(PARTITION tf_space_first VALUES LESS THAN (10), PARTITION tf_space_second VALUES LESS THAN MAXVALUE)`}
			schema := ""
			if engine == service.DatabasePostgres {
				schema = "public"
				create = []string{
					`CREATE TABLE tf_space (id int PRIMARY KEY, content varchar(128)) PARTITION BY RANGE (id)`,
					`CREATE TABLE tf_space_first PARTITION OF tf_space FOR VALUES FROM (0) TO (10)`,
					`CREATE TABLE tf_space_second PARTITION OF tf_space FOR VALUES FROM (10) TO (100)`,
				}
			}
			for _, query := range append(create, `INSERT INTO tf_space VALUES (1, 'one'), (12, 'twelve')`) {
				if _, err := pool.ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			input := service.DatabaseSpaceInput{Database: "termferry", Schema: schema, Table: "tf_space"}
			first, err := svc.ReadDatabaseSpace(ctx, workspace.WorkspaceID, profile.ID, input)
			if err != nil || len(first.Objects) != 2 || first.VisibleCount != 2 || first.Truncated || first.VisibleTotalBytes == nil || *first.VisibleTotalBytes == 0 || len(first.Samples) != 1 {
				t.Fatalf("initial partition snapshot: %+v, %v", first, err)
			}
			var exactSum int64
			for _, object := range first.Objects {
				if object.Kind != "partition" || !strings.HasSuffix(object.Parent, "tf_space") || object.TotalBytes == nil || object.IndexBytes == nil {
					t.Fatalf("partition object: %+v", object)
				}
				exactSum += *object.TotalBytes
				if engine == service.DatabaseMySQL && (!object.Estimate || object.FreeBytes == nil) {
					t.Fatalf("MySQL estimate and free space absent: %+v", object)
				}
			}
			if *first.VisibleTotalBytes != exactSum || first.Estimate != (engine == service.DatabaseMySQL) {
				t.Fatalf("partition size double-count or wrong estimation status: %+v", first)
			}
			second, err := svc.ReadDatabaseSpace(ctx, workspace.WorkspaceID, profile.ID, input)
			if err != nil || len(second.Samples) != 2 || !second.Samples[0].Time.Equal(first.CollectedAt) || !second.CollectedAt.After(first.CollectedAt) {
				t.Fatalf("persistent local samples: %+v, %v", second, err)
			}
			if engine == service.DatabasePostgres {
				database, err := svc.ReadDatabaseSpace(ctx, workspace.WorkspaceID, profile.ID, service.DatabaseSpaceInput{})
				if err != nil || database.DatabaseBytes == nil || *database.DatabaseBytes < exactSum || database.Coverage != "known" {
					t.Fatalf("PostgreSQL database and scope metrics: %+v, %v", database, err)
				}
			}
		})
	}
}

func TestDatabaseDorisSpaceThroughSSH(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST") == "" {
		t.Skip("run the Doris fixture to enable this integration test")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	workspace := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	profile := externalDorisProfile(t, svc, workspace)
	// Doris 3.0.8 collects tablet sizes every 60 seconds by default.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, _, _, err := svc.DatabaseSession(workspace.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE DATABASE IF NOT EXISTS tf_space_doris`,
		`CREATE TABLE tf_space_doris.events (id INT NOT NULL, title VARCHAR(64)) DUPLICATE KEY(id)
			PARTITION BY RANGE(id) (PARTITION tf_first VALUES LESS THAN (10), PARTITION tf_second VALUES LESS THAN (20))
			DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ("replication_num" = "1")`,
		`INSERT INTO tf_space_doris.events VALUES (1, 'first'), (11, 'second')`,
	} {
		for {
			_, err := pool.ExecContext(ctx, statement)
			if err == nil {
				break
			}
			if !strings.Contains(err.Error(), "available backend num is 0") || ctx.Err() != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
		}
	}
	// SHOW DATA reports backend metrics asynchronously after the rows become queryable.
	inputScope := service.DatabaseSpaceInput{Database: "tf_space_doris"}
	for {
		summary, err := svc.ReadDatabaseSpace(ctx, workspace.WorkspaceID, profile.ID, inputScope)
		if err != nil || len(summary.Objects) != 1 || summary.Objects[0].Name != "events" || summary.Objects[0].ReplicaCount == nil || summary.VisibleTotalBytes == nil || !summary.Estimate || summary.DatabaseBytes == nil || summary.RemoteBytes == nil || summary.RecycleBytes == nil {
			t.Fatalf("Doris table and replica statistics: %+v, %v", summary, err)
		}
		if *summary.Objects[0].ReplicaCount >= 2 && *summary.VisibleTotalBytes > 0 {
			if len(summary.Daily) != 1 || len(summary.Tables) != 1 || *summary.Tables[0].TotalBytes != *summary.Objects[0].TotalBytes || *summary.Daily[0].TotalBytes != *summary.VisibleTotalBytes || summary.LogBytes != nil || summary.FreeBytes != nil {
				t.Fatalf("Doris replica size or missing metrics: %+v", summary)
			}
			t.Logf("Doris SHOW DATA: %d bytes, %d replicas", *summary.VisibleTotalBytes, *summary.Objects[0].ReplicaCount)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Doris still reports %d replicas and %d bytes: %v", *summary.Objects[0].ReplicaCount, *summary.VisibleTotalBytes, ctx.Err())
		case <-time.After(time.Second):
		}
	}
	detail, err := svc.ReadDatabaseSpace(ctx, workspace.WorkspaceID, profile.ID, service.DatabaseSpaceInput{Database: "tf_space_doris", Table: "events"})
	if err != nil || len(detail.Objects) < 2 || detail.VisibleTotalBytes == nil {
		t.Fatalf("Doris partition statistics: %+v, %v", detail, err)
	}
	for _, row := range detail.Objects[:2] {
		if row.Kind != "partition" || row.TotalBytes == nil || row.ReplicaCount == nil || *row.ReplicaCount != 1 {
			t.Fatalf("Doris partition metrics: %+v", row)
		}
	}
	sum := *detail.Objects[0].TotalBytes + *detail.Objects[1].TotalBytes
	if len(detail.Tables) != 1 || detail.Tables[0].Table != "events" || *detail.Tables[0].TotalBytes != sum || *detail.VisibleTotalBytes != sum || len(detail.Daily) != 1 || *detail.Daily[0].TotalBytes != sum || detail.Tables[0].GrowthBytes != nil {
		t.Fatalf("Doris overlapping partition and index statistics: %+v", detail)
	}
	t.Logf("Doris partitions: %d bytes, %d index rows excluded", sum, len(detail.Objects)-2)
	input := service.DatabaseCleanupInput{Database: "tf_space_doris", Table: "events", Action: "partition", Partition: "tf_first", MaxRows: 10, BatchSize: 1}
	cleanupCtx, stopCleanup := context.WithTimeout(context.Background(), 45*time.Second)
	defer stopCleanup()
	preview, err := svc.PreviewDatabaseCleanup(cleanupCtx, workspace.WorkspaceID, profile.ID, input)
	if err != nil || preview.Bounds == "" || strings.Contains(preview.Statement, "FORCE") {
		t.Fatalf("Doris partition cleanup preview: %+v, %v", preview, err)
	}
	result, err := svc.RunDatabaseCleanup(cleanupCtx, workspace.WorkspaceID, profile.ID, preview.Version, input, nil)
	if err != nil || result.Status != "complete" || result.DroppedPartitions != 1 || result.Recovery != "background" {
		t.Fatalf("Doris partition cleanup result: %+v, %v", result, err)
	}
	var count int
	if err := pool.QueryRowContext(cleanupCtx, "SELECT COUNT(*) FROM tf_space_doris.events").Scan(&count); err != nil || count != 1 {
		t.Fatalf("Doris retained partition rows %d: %v", count, err)
	}
}
