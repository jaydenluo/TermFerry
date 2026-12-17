package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"termferry/internal/service"
)

func externalDorisProfile(t *testing.T, svc *service.Service, ws *service.WorkspaceInfo) service.DatabaseProfile {
	t.Helper()
	host := os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST")
	if host == "" {
		t.Skip("run the Doris fixture to enable this integration test")
	}
	profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{
			Name: "Doris fixture", Engine: service.DatabaseDoris, Transport: "tcp", Host: host,
			Username: "root", DorisHTTPURL: os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HTTP_URL"),
			DorisBackendURLs: os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_BACKEND_URL"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(context.Background(), ws.WorkspaceID, profile.ID, ""); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestDatabaseDorisTableModelsAndTransfer(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST") == "" {
		t.Skip("run the Doris fixture to enable this integration test")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	profile := externalDorisProfile(t, svc, ws)
	ctx := context.Background()
	doris, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	const database = "termferry_transfer"
	if _, err := doris.ExecContext(ctx, "CREATE DATABASE "+database); err != nil {
		t.Fatal(err)
	}
	const restoreDatabase = "termferry_doris_restore"
	if _, err := doris.ExecContext(ctx, "CREATE DATABASE "+restoreDatabase); err != nil {
		t.Fatal(err)
	}
	mysqlProfile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{
		Profile: service.DatabaseProfile{
			Name: "Doris source fixture", Engine: service.DatabaseMySQL, Transport: "docker",
			ContainerID: os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_DOCKER_ID"), Username: "termferry", Database: "termferry",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, mysqlProfile.ID, os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_PASSWORD")); err != nil {
		t.Fatal(err)
	}
	mysql, _, _, err := svc.DatabaseSession(ws.WorkspaceID, mysqlProfile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ExecContext(ctx, "CREATE TABLE doris_source (id BIGINT, amount BIGINT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ExecContext(ctx, "INSERT INTO doris_source VALUES (1,10),(2,21)"); err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ExecContext(ctx, "CREATE TABLE doris_aggregate_source AS SELECT * FROM doris_source"); err != nil {
		t.Fatal(err)
	}
	if _, err := mysql.ExecContext(ctx, "INSERT INTO doris_aggregate_source VALUES (1,4)"); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"unique", "duplicate", "aggregate"} {
		t.Run(model, func(t *testing.T) {
			amount := "BIGINT"
			if model == "aggregate" {
				amount += " SUM"
			}
			for _, name := range []string{model + "_mysql", model + "_doris"} {
				ddl := fmt.Sprintf(
					"CREATE TABLE %s.%s (id BIGINT NOT NULL, amount %s) ENGINE=OLAP %s KEY(id) PARTITION BY RANGE(id) (PARTITION p VALUES LESS THAN (100)) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')",
					database, name, amount, strings.ToUpper(model),
				)
				if _, err := doris.ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
			}
			meta, err := svc.GetDorisTable(ctx, ws.WorkspaceID, profile.ID, database, model+"_mysql")
			if err != nil || meta.Model != model || len(meta.Keys) != 1 || meta.Keys[0] != "id" || len(meta.Partitions) == 0 || meta.Distribution == "" {
				t.Fatalf("table metadata: %+v %v", meta, err)
			}
			probe, err := svc.ProbeDorisStreamLoad(ctx, ws.WorkspaceID, profile.ID, database, model+"_mysql")
			if err != nil || !probe.SQL || !probe.FE || !probe.BE {
				t.Fatalf("load probe: %+v %v", probe, err)
			}
			input := service.DorisTransferInput{
				Source: service.DatabaseCompareEndpoint{
					WorkspaceID: ws.WorkspaceID, ConnectionID: mysqlProfile.ID, Database: "termferry", Table: "doris_source",
				},
				Database: database, Table: model + "_mysql", BatchID: "mysql-import-" + model,
			}
			wantLoadRows, wantSum := int64(2), 31
			if model == "aggregate" {
				input.Source.Table = "doris_aggregate_source"
				wantLoadRows, wantSum = 3, 35
			}
			if model == "unique" {
				for _, bad := range []struct{ name, expr, hint string }{
					{"missing_partition", "100 AS id, 1 AS amount", "分区"},
					{"precision_loss", "1 AS id, 1.25 AS amount", "整数"},
					{"missing_bucket", "1 AS wrong_id, 1 AS amount", "分桶"},
				} {
					if _, err := mysql.ExecContext(ctx, "CREATE TABLE "+bad.name+" AS SELECT "+bad.expr); err != nil {
						t.Fatal(err)
					}
					attempt := input
					attempt.Source.Table = bad.name
					attempt.BatchID = bad.name
					if _, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, attempt); err == nil || !strings.Contains(err.Error(), bad.hint) {
						t.Fatalf("%s: %v", bad.name, err)
					}
				}
			}
			input.PreflightOnly = true
			preview, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input)
			if err != nil || preview.State != "READY" || preview.PreviewToken == "" || preview.ExpectedDigest == "" || preview.Mapping == "" || !strings.Contains(strings.ToLower(preview.Strategy), model) {
				t.Fatalf("preflight: %+v %v", preview, err)
			}
			if model == "aggregate" && !strings.Contains(preview.Strategy, "SUM") {
				t.Fatal(preview.Strategy)
			}
			input.PreflightOnly = false
			input.PreviewToken = "stale"
			if _, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input); err == nil {
				t.Fatal("stale preview accepted")
			}
			var before int
			if err := doris.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+database+"."+input.Table).Scan(&before); err != nil || before != 0 {
				t.Fatalf("preflight wrote %d rows: %v", before, err)
			}
			input.PreviewToken = preview.PreviewToken
			result, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input)
			if err != nil || result.State != "VISIBLE" || result.LoadedRows != wantLoadRows || result.ActualDigest != preview.ExpectedDigest {
				t.Fatalf("MySQL to Doris: %+v %v", result, err)
			}
			replayedSource, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input)
			if err != nil || replayedSource.Disposition != "already-visible" || replayedSource.ActualDigest != preview.ExpectedDigest {
				t.Fatalf("retry MySQL to Doris: %+v %v", replayedSource, err)
			}
			input.PreviewToken = ""
			input.Source = service.DatabaseCompareEndpoint{
				WorkspaceID: ws.WorkspaceID, ConnectionID: profile.ID, Database: database, Table: model + "_mysql",
			}
			input.Table, input.BatchID = model+"_doris", "doris-import-"+model
			result, err = svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input)
			if err != nil || result.State != "VISIBLE" || result.LoadedRows != 2 {
				t.Fatalf("Doris to Doris: %+v %v", result, err)
			}
			replay, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, input)
			if err != nil || replay.State != "VISIBLE" || replay.Disposition != "already-visible" || replay.Label != result.Label {
				t.Fatalf("tagged retry: %+v %v", replay, err)
			}
			var count, sum int
			if err := doris.QueryRowContext(ctx, "SELECT COUNT(*), SUM(amount) FROM "+database+"."+input.Table).Scan(&count, &sum); err != nil || count != 2 || sum != wantSum {
				t.Fatalf("verified table %s rows=%d sum=%d: %v", model, count, sum, err)
			}
			path := filepath.Join(t.TempDir(), model+".tfbackup")
			backup, err := svc.CreateDatabaseBackup(ctx, ws.WorkspaceID, profile.ID, service.DatabaseBackupInput{
				Path: path, Database: database, Tables: []string{input.Table},
			}, nil)
			if err != nil || backup.Manifest.DorisRows != 2 || backup.Manifest.DorisTable == nil {
				t.Fatalf("create local Doris backup: %+v %v", backup, err)
			}
			if _, err := svc.VerifyDatabaseBackup(ctx, path); err != nil {
				t.Fatal(err)
			}
			restore := service.DatabaseRestoreInput{Path: path, Database: restoreDatabase}
			for range 2 {
				preview, err := svc.PreviewDatabaseRestore(ctx, ws.WorkspaceID, profile.ID, restore)
				if err != nil || !preview.Ready {
					t.Fatalf("Doris restore preview: %+v %v", preview, err)
				}
				restore.PreviewToken = preview.PreviewToken
				restored, err := svc.RestoreDatabaseBackup(ctx, ws.WorkspaceID, profile.ID, restore)
				if err != nil || !restored.Verified {
					t.Fatalf("restore local Doris backup: %+v %v", restored, err)
				}
				restoredTable, err := svc.GetDorisTable(ctx, ws.WorkspaceID, profile.ID, restoreDatabase, input.Table)
				if err != nil || restoredTable.Model != model || len(restoredTable.Partitions) != 1 {
					t.Fatalf("restored table model and partitions: %+v %v", restoredTable, err)
				}
			}
			if err := os.Truncate(filepath.Join(path, backup.Manifest.Files[0].Name), 1); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.VerifyDatabaseBackup(ctx, path); err == nil {
				t.Fatal("corrupt Doris archive passed verification")
			}
		})
	}
}

func TestDatabaseDorisShardedTransfer(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST") == "" {
		t.Skip("requires isolated Doris fixture")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ws := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	profile := externalDorisProfile(t, svc, ws)
	db, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const database = "termferry_shards"
	exec := func(t *testing.T, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, "CREATE DATABASE "+database)
	for _, model := range []string{"duplicate", "aggregate", "unique", "wide"} {
		t.Run(model, func(t *testing.T) {
			table := "dst_" + model
			source := "src_" + model
			kind, value, op := "DUPLICATE", "BIGINT", ""
			selectSQL := "SELECT IF(number<50001,1,2),1 FROM numbers(\"number\"=\"50002\")"
			wantCount, wantSum := 50002, 50002
			sum := "SUM(amount)"
			switch model {
			case "unique":
				kind = "UNIQUE"
				selectSQL = "SELECT number,1 FROM numbers(\"number\"=\"50002\")"
			case "aggregate":
				kind, op, wantCount = "AGGREGATE", " SUM", 2
			case "wide":
				value = "STRING"
				selectSQL = "SELECT number,REPEAT('a',32768) FROM numbers(\"number\"=\"513\")"
				wantCount, wantSum = 513, 513*32768
				sum = "SUM(LENGTH(amount))"
			}
			exec(t, fmt.Sprintf("CREATE TABLE %s.%s (id BIGINT NOT NULL,amount %s NOT NULL) ENGINE=OLAP DUPLICATE KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')", database, source, value))
			exec(t, "INSERT INTO "+database+"."+source+" "+selectSQL)
			exec(t, fmt.Sprintf("CREATE TABLE %s.%s (id BIGINT NOT NULL,amount %s%s NOT NULL) ENGINE=OLAP %s KEY(id) PARTITION BY RANGE(id) (PARTITION p1 VALUES LESS THAN (2), PARTITION p2 VALUES LESS THAN (50002)) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')", database, table, value, op, kind))
			in := service.DorisTransferInput{Database: database, Table: table, BatchID: "shards-" + model, Source: service.DatabaseCompareEndpoint{WorkspaceID: ws.WorkspaceID, ConnectionID: profile.ID, Database: database, Table: source}, PreflightOnly: true}
			preview, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, in)
			if err != nil || preview.State != "READY" || len(preview.Shards) != 2 || preview.Shards[0].Label == preview.Shards[1].Label {
				t.Fatalf("preview %+v %v", preview, err)
			}
			in.PreflightOnly = false
			in.PreviewToken = preview.PreviewToken
			for attempt := range 2 {
				result, err := svc.TransferDorisTable(ctx, ws.WorkspaceID, profile.ID, in)
				if err != nil || result.State != "VISIBLE" || result.ActualDigest != preview.ExpectedDigest || attempt == 1 && result.Disposition != "already-visible" {
					t.Fatalf("attempt %d %+v %v", attempt, result, err)
				}
				var count, total int
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*),"+sum+" FROM "+database+"."+table).Scan(&count, &total); err != nil || count != wantCount || total != wantSum {
					t.Fatalf("attempt %d count=%d total=%d %v", attempt, count, total, err)
				}
			}
		})
	}
}
