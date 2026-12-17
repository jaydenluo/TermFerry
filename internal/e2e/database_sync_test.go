package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseWorkspaceDataSync(t *testing.T) {
	dataDir := t.TempDir()
	svc, err := service.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	source := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	target, err := svc.OpenWorkspaceSession(source.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(target.WorkspaceID) })

	for _, engine := range []string{service.DatabaseMySQL, service.DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			input := service.DatabaseConnectionInput{
				Profile:  service.DatabaseProfile{Name: "Sync " + engine, Engine: engine, Transport: "tcp", Host: "127.0.0.1", Username: "termferry", Database: "termferry"},
				Password: os.Getenv("TERMFERRY_DATABASE_E2E_" + strings.ToUpper(engine) + "_PASSWORD"),
			}
			profile, err := svc.SaveDatabaseProfile(source.WorkspaceID, input)
			if err != nil {
				t.Fatal(err)
			}
			for _, ws := range []*service.WorkspaceInfo{source, target} {
				if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, input.Password); err != nil {
					t.Fatal(err)
				}
			}
			pool, _, _, err := svc.DatabaseSession(source.WorkspaceID, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}

			schema := "public"
			if engine == service.DatabaseMySQL {
				schema = "termferry"
			}
			from := service.DatabaseCompareEndpoint{WorkspaceID: source.WorkspaceID, ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_sync_from"}
			to := service.DatabaseCompareEndpoint{WorkspaceID: target.WorkspaceID, ConnectionID: profile.ID, Database: "termferry", Schema: schema, Table: "tf_sync_to"}
			left, right := schema+"."+from.Table, schema+"."+to.Table
			exec := func(statement string) {
				t.Helper()
				if _, err := pool.ExecContext(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			binaryType := "bytea"
			binaryValue := "'\\x00ff'::bytea"
			if engine == service.DatabaseMySQL {
				binaryType, binaryValue = "BLOB", "X'00ff'"
			}
			for _, table := range []string{left, right} {
				exec("CREATE TABLE " + table + " (segment INT, id INT, payload VARCHAR(30), precision_value DECIMAL(20,5), raw " + binaryType + ", PRIMARY KEY(segment,id))")
			}
			exec("ALTER TABLE " + left + " ADD COLUMN pending_value INTEGER NULL")
			exec("INSERT INTO " + left + " (segment,id,payload,precision_value,raw) VALUES (1,1,'same',1,NULL),(1,2,'new',123456789012345.00001," + binaryValue + "),(2,3,'updated',3,NULL)")
			exec("INSERT INTO " + right + " VALUES (1,1,'same',1,NULL),(2,3,'old',3,NULL),(1,4,'target only',0,NULL)")
			rule := savedDatabaseMapping(t, ctx, svc, "difference", from, to, false, nil)
			if len(rule.Keys) != 2 || rule.Keys[0].Source != "segment" || rule.Keys[1].Source != "id" {
				t.Fatalf("compound key order: %+v", rule.Keys)
			}
			comparison := service.DatabaseDataCompareInput{Source: from, Target: to, KeyColumns: rule.Keys, ColumnMappings: rule.Fields}
			preview, err := svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, MappingStamp: rule.Stamp})
			if err != nil || preview.Planned != (service.DatabaseSyncCounts{Inserts: 1}) || len(preview.Statements) != 1 ||
				len(preview.DDL) != 1 || !strings.Contains(preview.DDL[0], "pending_value") {
				t.Fatalf("inserts-only preview: %+v / %v", preview, err)
			}
			comparison.KeyColumns, comparison.ColumnMappings = nil, nil
			exec("UPDATE " + left + " SET payload='after preview' WHERE segment=1 AND id=2")
			conflict, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: preview.ID})
			if err != nil || conflict.Status != "conflict" || conflict.Batches[0].Status != "conflict" {
				t.Fatalf("source conflict: %+v / %v", conflict, err)
			}
			exec("UPDATE " + left + " SET payload='new' WHERE segment=1 AND id=2")
			preview, err = svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Update: true, Delete: true})
			if err != nil || preview.Planned != (service.DatabaseSyncCounts{Inserts: 1, Updates: 1, Deletes: 1}) || len(preview.Statements) != 3 {
				t.Fatalf("full preview: %+v / %v", preview, err)
			}
			if len(preview.Operations) != 3 || len(preview.KeyColumns) != 2 {
				t.Fatalf("preview did not return reviewable operations: %+v", preview)
			}
			deleteIndex := slices.IndexFunc(preview.Operations, func(row service.DatabaseSyncOperation) bool { return row.Kind == "targetOnly" })
			if deleteIndex < 0 {
				t.Fatal("delete operation missing from preview")
			}
			persisted, err := svc.GetDatabaseSync(preview.ID)
			if err != nil || len(persisted.Operations) != 3 || persisted.Operations[deleteIndex].ID != preview.Operations[deleteIndex].ID {
				t.Fatalf("stable operations were not restored: %v / %v", persisted.Operations, err)
			}
			for _, operation := range persisted.Operations {
				if len(operation.Source) != 0 || len(operation.Target) != 0 {
					t.Fatal("row contents must not be persisted in the job")
				}
			}
			selectedResult, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: preview.ID, ExcludeOperations: []int{deleteIndex}})
			if err != nil || selectedResult.Status != "complete" || selectedResult.Planned.Deletes != 0 ||
				selectedResult.Remaining == nil || selectedResult.Remaining.TargetOnly != 1 {
				t.Fatalf("excluded delete must remain as a difference: %+v / %v", selectedResult, err)
			}
			exec("DELETE FROM " + right + " WHERE segment=1 AND id=2")
			exec("UPDATE " + right + " SET payload='old' WHERE segment=2 AND id=3")
			preview, err = svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Update: true, Delete: true})
			if err != nil {
				t.Fatal(err)
			}

			result, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: preview.ID})
			if err != nil || result.Status != "complete" || result.Batches[0].Status != "committed" || result.Remaining == nil ||
				*result.Remaining != (service.DatabaseDataDiffSummary{Equal: 3}) {
				t.Fatalf("replicated rows and read-back: %+v / %v", result, err)
			}

			markDatabaseSyncUnknown(t, dataDir, preview.ID)
			fresh, err := svc.OpenWorkspaceSession(target.ServerID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.CloseWorkspace(fresh.WorkspaceID) })
			if _, err := svc.OpenDatabaseConnection(ctx, fresh.WorkspaceID, profile.ID, input.Password); err != nil {
				t.Fatal(err)
			}
			result, err = svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: preview.ID, TargetWorkspaceID: fresh.WorkspaceID})
			if err != nil || result.Status != "complete" || result.Batches[0].Status != "verified" {
				t.Fatalf("reconciled confirmed target after a lost commit response: %+v / %v", result, err)
			}
			exec("UPDATE " + right + " SET payload='external' WHERE segment=1 AND id=2")
			markDatabaseSyncUnknown(t, dataDir, preview.ID)
			result, err = svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: preview.ID})
			if err != nil || result.Status != "paused" || result.Batches[0].Status != "unknown" {
				t.Fatalf("ambiguous target must remain paused: %+v / %v", result, err)
			}
			var value string
			if err := pool.QueryRowContext(ctx, "SELECT payload FROM "+right+" WHERE segment=1 AND id=2").Scan(&value); err != nil || value != "external" {
				t.Fatalf("changed target row was overwritten: %q / %v", value, err)
			}
			assertDatabaseSyncModes(t, ctx, svc, pool, engine, from, to)
			assertDatabaseSyncDDLFailure(t, ctx, svc, pool, engine, from, to)
			exec("ALTER TABLE " + right + " ADD COLUMN mapping_changed INT")
			assertStaleDatabaseMapping(t, ctx, svc, from, to)
			exec("ALTER TABLE " + right + " DROP COLUMN mapping_changed")
			savedDatabaseMapping(t, ctx, svc, "difference", from, to, false, nil)
			exec("DROP TABLE " + right)
			// MySQL reports CREATE_TIME with second resolution.
			time.Sleep(time.Second)
			exec("CREATE TABLE " + right + " (segment INT, id INT, payload VARCHAR(30), precision_value DECIMAL(20,5), raw " + binaryType + ", PRIMARY KEY(segment,id))")
			assertStaleDatabaseMapping(t, ctx, svc, from, to)
		})
	}
}

func assertDatabaseSyncModes(t *testing.T, ctx context.Context, svc *service.Service, pool *sql.DB, engine string, from, to service.DatabaseCompareEndpoint) {
	t.Helper()
	from.Table, to.Table = "tf_sync_modes_from", "tf_sync_modes_to"
	left, right := from.Schema+"."+from.Table, to.Schema+"."+to.Table
	for _, command := range []string{
		"CREATE TABLE " + left + " (amount INT NOT NULL, detail VARCHAR(100), memo VARCHAR(40))",
		"CREATE TABLE " + right + " (amount INT NOT NULL)",
		"INSERT INTO " + left + " (amount, detail, memo) VALUES (7,'A',NULL),(7,'A',NULL),(8,'',NULL),(9,NULL,'M')",
	} {
		if _, err := pool.ExecContext(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
	comparison := service.DatabaseDataCompareInput{Source: from, Target: to}
	plan, err := svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Mode: "schema"})
	if err != nil || plan.Planned.DDL != 2 || len(plan.DDL) != 2 {
		t.Fatalf("DDL preview: %+v / %v", plan, err)
	}
	result, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: plan.ID})
	if err != nil || result.Status != "complete" || result.Batches[0].Status != "committed" || result.Batches[1].Status != "committed" {
		t.Fatalf("DDL apply: %+v / %v", result, err)
	}
	if _, err := pool.ExecContext(ctx, "SELECT detail, memo FROM "+right); err != nil {
		t.Fatalf("new columns missing: %v", err)
	}
	plan, err = svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Mode: "full"})
	if err != nil || plan.Planned.Inserts != 4 || len(plan.Batches) != 1 {
		t.Fatalf("full migration preview: %+v / %v", plan, err)
	}
	if _, err := pool.ExecContext(ctx, "INSERT INTO "+right+" (amount) VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	result, err = svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: plan.ID})
	if err != nil || result.Status != "conflict" || result.Batches[0].Status != "conflict" {
		t.Fatalf("full migration into changed target: %+v / %v", result, err)
	}
	if _, err := pool.ExecContext(ctx, "DELETE FROM "+right+" WHERE amount=42"); err != nil {
		t.Fatal(err)
	}
	plan, err = svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Mode: "full"})
	if err != nil {
		t.Fatal(err)
	}
	result, err = svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: plan.ID})
	if err != nil || result.Status != "complete" || result.Batches[0].Status != "committed" || result.Remaining == nil || result.Remaining.Equal != 4 {
		t.Fatalf("full staged migration (%s): %+v / %v", engine, result, err)
	}
	var duplicates int
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+right+" WHERE amount=7 AND detail='A'").Scan(&duplicates); err != nil || duplicates != 2 {
		t.Fatalf("keyless duplicate rows changed during staging: %d, %v", duplicates, err)
	}
}

func assertDatabaseSyncDDLFailure(t *testing.T, ctx context.Context, svc *service.Service, pool *sql.DB, engine string, from, to service.DatabaseCompareEndpoint) {
	t.Helper()
	from.Table, to.Table = "tf_sync_ddl_from", "tf_sync_ddl_to"
	left, right := from.Schema+"."+from.Table, to.Schema+"."+to.Table
	limit := 1600
	if engine == service.DatabaseMySQL {
		limit = 1017
	}
	columns := make([]string, limit-1)
	for i := range columns {
		columns[i] = "f" + strconv.Itoa(i) + " SMALLINT"
	}
	for _, command := range []string{
		"CREATE TABLE " + left + " (new_column_a SMALLINT, new_column_b SMALLINT)",
		"CREATE TABLE " + right + " (" + strings.Join(columns, ", ") + ")",
	} {
		if _, err := pool.ExecContext(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: service.DatabaseDataCompareInput{Source: from, Target: to}, Mode: "schema"})
	if err != nil || plan.Planned.DDL != 2 {
		t.Fatalf("DDL failure fixture preview: %+v / %v", plan, err)
	}
	job, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: plan.ID})
	if err != nil || job.Status != "failed" || job.Batches[1].Status != "failed" || job.Batches[1].Error == "" {
		t.Fatalf("DDL failure report: %+v / %v", job, err)
	}
	firstStatus := "pending"
	if engine == service.DatabaseMySQL {
		firstStatus = "committed"
	}
	if job.Batches[0].Status != firstStatus {
		t.Fatalf("first DDL step %s, expected %s", job.Batches[0].Status, firstStatus)
	}
	_, columnErr := pool.ExecContext(ctx, "SELECT new_column_a FROM "+right)
	if (columnErr == nil) != (engine == service.DatabaseMySQL) {
		t.Fatalf("failed DDL actual target: %v", columnErr)
	}
}

func markDatabaseSyncUnknown(t *testing.T, dataDir, id string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "skmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Set up the exact journal state left if the application exits after the remote commit.
	var raw []byte
	if err := db.QueryRow("SELECT payload FROM database_sync_jobs WHERE id=?", id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	var job service.DatabaseSyncJob
	if err := json.Unmarshal(record["Job"], &job); err != nil {
		t.Fatal(err)
	}
	job.Status, job.Batches[0].Status = "paused", "applying"
	record["Job"], err = json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE database_sync_jobs SET payload=? WHERE id=?", raw, id); err != nil {
		t.Fatal(err)
	}
}
