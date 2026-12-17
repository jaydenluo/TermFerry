//go:build sync_postgres

package service

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Run with PostgreSQL tools on PATH and go test -tags sync_postgres ./internal/service -run TestDatabaseSyncSelectionPostgres -v.
func TestDatabaseSyncSelectionPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
	}
	data := filepath.Join(dir, "pgdata")
	run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o",
		"-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
	defer run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop")

	port, fault := syncDisconnectProxy(t, "127.0.0.1:"+strconv.Itoa(port))
	appDir := t.TempDir()
	svc, err := New(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	const ws = directDatabaseWorkspaceID
	profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "Sync selection fixture", Engine: DatabasePostgres, Transport: "direct", Host: "127.0.0.1",
		Port: port, Username: "fixture", Database: "postgres",
	}})
	if err != nil {
		t.Fatal(err)
	}
	var db *sql.DB
	connect := func() {
		t.Helper()
		if _, err := svc.OpenDatabaseConnection(ctx, ws, profile.ID, ""); err != nil {
			t.Fatal(err)
		}
		db, _, _, err = svc.DatabaseSession(ws, profile.ID, "postgres")
		if err != nil {
			t.Fatal(err)
		}
	}
	connect()
	restart := func() {
		t.Helper()
		if err := svc.Close(); err != nil {
			t.Fatal(err)
		}
		svc, err = New(appDir)
		if err != nil {
			t.Fatal(err)
		}
		connect()
	}
	execSQL := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	endpoint := func(table string) DatabaseCompareEndpoint {
		return DatabaseCompareEndpoint{WorkspaceID: ws, ConnectionID: profile.ID, Database: "postgres", Schema: "public", Table: table}
	}
	t.Run("comparison filters details and handoff", func(t *testing.T) {
		execSQL(`CREATE TABLE review_source (id int PRIMARY KEY, payload text, extra text);
			CREATE TABLE review_target (target_id int PRIMARY KEY, content text);
			INSERT INTO review_source SELECT n, 'new', 'source' FROM generate_series(1,52) n;
			INSERT INTO review_target VALUES (1, ''), (3, NULL), (99, 'delete');
			UPDATE review_source SET payload = NULL WHERE id = 1;
			UPDATE review_source SET payload = repeat('x',200000) WHERE id = 3`)
		input := DatabaseDataCompareInput{
			Source: endpoint("review_source"), Target: endpoint("review_target"),
			KeyColumns:     []DatabaseCompareMapping{{Source: "id", Target: "target_id"}},
			ColumnMappings: []DatabaseCompareMapping{{Source: "id", Target: "target_id"}, {Source: "payload", Target: "content"}},
			Limit:          50,
		}
		read := func(kind string, offset int) DatabaseDataCompareResult {
			t.Helper()
			request := input
			request.Kind, request.Offset = kind, offset
			result, err := svc.CompareDatabaseData(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		all := read("", 0)
		updates := read("changed", 0)
		adds := read("sourceOnly", 0)
		addLast := read("sourceOnly", 49)
		deletes := read("targetOnly", 0)
		if all.Summary != (DatabaseDataDiffSummary{SourceOnly: 50, Changed: 2, TargetOnly: 1}) ||
			all.Summary != updates.Summary || all.Fingerprint != adds.Fingerprint || all.Fingerprint != addLast.Fingerprint ||
			all.Fingerprint != deletes.Fingerprint || len(updates.Differences) != 2 || len(deletes.Differences) != 1 ||
			len(addLast.Differences) != 1 || addLast.Differences[0].ID != adds.Differences[49].ID || !all.HasMore {
			t.Fatalf("unexpected totals or pages: summary=%+v updates=%d deletes=%d last=%d", all.Summary,
				len(updates.Differences), len(deletes.Differences), len(addLast.Differences))
		}
		if a, b := updates.Differences[0], updates.Differences[1]; a.Source[1] != nil || a.Target[1] == nil ||
			*a.Target[1] != "" || !slices.Equal(a.Columns, []string{"payload"}) || b.Target[1] != nil ||
			len(b.SourceTruncated) != 2 || !b.SourceTruncated[1] ||
			!slices.Equal(updates.SourceOnlyColumns, []string{"extra"}) || len(a.SourceExtra) != 1 || *a.SourceExtra[0] != "source" {
			t.Fatal("expected distinct null, empty, truncated and source-only column values")
		}
		// Connect through a SELECT-only account and check that compare leaves both target data and local jobs untouched.
		execSQL(`CREATE ROLE reviewer LOGIN; GRANT SELECT ON review_source,review_target TO reviewer`)
		reader, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
			Name: "Read-only comparison fixture", Engine: DatabasePostgres, Transport: "direct", Host: "127.0.0.1",
			Port: port, Username: "reviewer", Database: "postgres",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = svc.OpenDatabaseConnection(ctx, ws, reader.ID, ""); err != nil {
			t.Fatal(err)
		}
		readOnly := input
		readOnly.Source.ConnectionID, readOnly.Target.ConnectionID = reader.ID, reader.ID
		if snapshot, err := svc.CompareDatabaseData(ctx, readOnly); err != nil || snapshot.Summary != all.Summary {
			t.Fatalf("SELECT-only compare: %+v, %v", snapshot.Summary, err)
		}
		var localJobs, targetRows int
		if err := svc.db.SQL().QueryRow("SELECT count(*) FROM sqlite_master WHERE name='database_sync_jobs'").Scan(&localJobs); err != nil || localJobs != 0 {
			t.Fatalf("compare created a local sync job store: %d, %v", localJobs, err)
		}
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM review_target").Scan(&targetRows); err != nil || targetRows != 3 {
			t.Fatalf("compare changed target: %d, %v", targetRows, err)
		}

		excluded := []string{all.Differences[0].ID, addLast.Differences[0].ID}
		request := DatabaseSyncInput{Comparison: input, Update: true, Delete: true,
			ComparisonFingerprint: all.Fingerprint, ExcludedDifferenceIDs: excluded}
		job, err := svc.PreviewDatabaseSync(ctx, request)
		if err != nil || job.ComparisonChanged || job.ComparisonFingerprint != all.Fingerprint || !job.Selection.Selected ||
			!slices.Equal(job.Selection.Excluded, excluded) || len(job.Operations) != 53 ||
			job.Pending != (DatabaseSyncCounts{Inserts: 49, Updates: 1, Deletes: 1}) ||
			!slices.Equal(job.Comparison.KeyColumns, input.KeyColumns) || !slices.Equal(job.Comparison.ColumnMappings, input.ColumnMappings) {
			t.Fatalf("handoff failed: selected=%v planned=%+v pending=%+v changed=%v err=%v", job.Selection, job.Planned, job.Pending, job.ComparisonChanged, err)
		}
		// Change a suffix beyond the display limit without changing the total or preview text.
		execSQL(`UPDATE review_source SET payload = payload || 'y' WHERE id=3`)
		latest, err := svc.PreviewDatabaseSync(ctx, request)
		if err != nil || !latest.ComparisonChanged || latest.ComparisonFingerprint == job.ComparisonFingerprint ||
			latest.Selection.Selected || latest.Summary != job.Summary {
			t.Fatalf("changed comparison was not deselected: %v, %v, %v", latest.ComparisonChanged, latest.Selection, err)
		}
		if _, err = svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: latest.ID, SelectionRevision: latest.Selection.Revision}); err == nil {
			t.Fatal("stale handoff ran without confirmation")
		}
		confirmed, err := svc.SaveDatabaseSyncSelection(DatabaseSyncSelectionInput{JobID: latest.ID,
			DatabaseSyncSelection: DatabaseSyncSelection{Revision: latest.Selection.Revision, Selected: true}})
		if err != nil || confirmed.ComparisonChanged || !confirmed.Selection.Selected {
			t.Fatalf("explicit selection did not confirm the new preview: %v, %v", confirmed.Selection, err)
		}

		execSQL(`CREATE TABLE conflicts_source AS SELECT * FROM review_source;
			INSERT INTO conflicts_source VALUES (1,'duplicate',''), (NULL,'null key','')`)
		input.Source = endpoint("conflicts_source")
		conflict := read("conflict", 0)
		if len(conflict.Differences) != 2 || conflict.Summary.DuplicateKey != 1 || conflict.Summary.NullKey != 1 ||
			conflict.Differences[0].Kind != "nullKey" || conflict.Differences[1].Kind != "duplicateKey" {
			t.Fatalf("conflict filter: %+v", conflict)
		}
	})
	preview := func(table, group string, remove bool) DatabaseSyncJob {
		t.Helper()
		job, err := svc.PreviewDatabaseSync(ctx, DatabaseSyncInput{GroupID: group, Update: true, Delete: remove,
			Comparison: DatabaseDataCompareInput{Source: endpoint(table + "_from"), Target: endpoint(table + "_to"),
				KeyColumns:     []DatabaseCompareMapping{{Source: "id", Target: "target_id"}},
				ColumnMappings: []DatabaseCompareMapping{{Source: "id", Target: "target_id"}, {Source: "payload", Target: "content"}},
			}})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	save := func(job DatabaseSyncJob, selected bool, excluded []string) DatabaseSyncJob {
		t.Helper()
		updated, err := svc.SaveDatabaseSyncSelection(DatabaseSyncSelectionInput{JobID: job.ID, DatabaseSyncSelection: DatabaseSyncSelection{
			Revision: job.Selection.Revision, Selected: selected, Excluded: excluded,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return updated
	}
	apply := func(job DatabaseSyncJob) DatabaseSyncJob {
		t.Helper()
		input := DatabaseSyncRunInput{JobID: job.ID}
		if job.Selection != nil {
			input.SelectionRevision = job.Selection.Revision
		}
		result, err := svc.RunDatabaseSync(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	create := func(name string) {
		t.Helper()
		execSQL("CREATE TABLE " + name + "_from (id int PRIMARY KEY, payload text)")
		execSQL("CREATE TABLE " + name + "_to (target_id int PRIMARY KEY, content text)")
	}
	execSQL("CREATE TABLE sync_audit (target_table text, kind text, row_id int)")
	execSQL(`CREATE FUNCTION audit_sync() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
	  INSERT INTO sync_audit VALUES (TG_TABLE_NAME, TG_OP, COALESCE(NEW.target_id, OLD.target_id));
	  RETURN COALESCE(NEW, OLD);
	END $$`)
	addAudit := func(name string) {
		execSQL("CREATE TRIGGER audit AFTER INSERT OR UPDATE OR DELETE ON " + name + "_to FOR EACH ROW EXECUTE FUNCTION audit_sync()")
	}
	assertAudit := func(name string, expected DatabaseSyncCounts) {
		t.Helper()
		var actual DatabaseSyncCounts
		err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE kind='INSERT'),
			count(*) FILTER (WHERE kind='UPDATE'), count(*) FILTER (WHERE kind='DELETE')
			FROM sync_audit WHERE target_table=$1`, name+"_to").Scan(&actual.Inserts, &actual.Updates, &actual.Deletes)
		if err != nil || actual != expected {
			t.Fatalf("%s audit writes = %+v, want %+v: %v", name, actual, expected, err)
		}
	}

	for mode, name := range []string{"cut_before", "cut_after"} {
		t.Run(name, func(t *testing.T) {
			create(name)
			execSQL("INSERT INTO " + name + "_from VALUES(1,'x')")
			addAudit(name)
			plan := preview(name, "", false)
			fault.Store(int32(mode + 1))
			interrupted := apply(plan)
			if fault.Load() != 0 || interrupted.Status != "paused" || interrupted.Batches[0].Status != "unknown" {
				t.Fatalf("disconnect: %+v", interrupted)
			}
			restart()
			assertAudit(name, DatabaseSyncCounts{Inserts: mode})
			got := apply(interrupted)
			if got.Status != "complete" || got.Batches[0].Status != []string{"committed", "verified"}[mode] {
				t.Fatalf("restart: %+v", got)
			}
			assertAudit(name, DatabaseSyncCounts{Inserts: 1})
		})
	}
	t.Run("retry subset and review", func(t *testing.T) {
		create("subset")
		execSQL("INSERT INTO subset_from VALUES(1,'one'),(2,'two'),(3,'three'),(4,'four')")
		addAudit("subset")
		plan := preview("subset", "", false)
		plan = save(plan, true, []string{plan.Operations[3].ID})
		execSQL("ALTER TABLE subset_to ADD CHECK(target_id>2)")
		failed := apply(plan)
		if len(failed.Failures) != 2 || failed.Failures[0].Key[0] != "1" || failed.Failures[1].Reason == "" {
			t.Fatalf("failures: %+v", failed.Failures)
		}
		restart()
		// One row now passes its check, but the other still rolls back the
		// entire retry. Both must remain individually retryable after restart.
		execSQL("ALTER TABLE subset_to DROP CONSTRAINT subset_to_target_id_check, ADD CONSTRAINT still_bad CHECK(target_id<>1)")
		both, err := svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: plan.ID, SelectionRevision: failed.Selection.Revision,
			RetryIDs: []string{failed.Failures[0].ID, failed.Failures[1].ID}})
		if err != nil || both.Status != "failed" || len(both.Failures) != 2 || both.Failures[1].ID != failed.Failures[1].ID {
			t.Fatalf("rolled-back retry: %+v %v", both.Failures, err)
		}
		assertAudit("subset", DatabaseSyncCounts{})
		restart()
		failed = both
		execSQL("ALTER TABLE subset_to DROP CONSTRAINT still_bad")
		retry := DatabaseSyncRunInput{JobID: plan.ID, SelectionRevision: failed.Selection.Revision, RetryIDs: []string{failed.Failures[1].ID}}
		fault.Store(2)
		got, err := svc.RunDatabaseSync(ctx, retry)
		if err != nil || got.Status != "paused" || got.Batches[0].Status != "unknown" || !slices.Equal(got.RetryIDs, retry.RetryIDs) {
			t.Fatalf("lost subset receipt: %+v %v", got, err)
		}
		restart()
		got = apply(got)
		if err != nil || got.Pending.Inserts != 2 || got.Status != "paused" {
			t.Fatalf("retry: %+v %v", got, err)
		}
		assertAudit("subset", DatabaseSyncCounts{Inserts: 1})
		var id int
		if err := db.QueryRow("SELECT target_id FROM subset_to").Scan(&id); err != nil || id != 2 {
			t.Fatal(id, err)
		}
		if _, err := svc.RunDatabaseSync(ctx, retry); err == nil {
			t.Fatal("stale retry")
		}
		restart()
		got = apply(got)
		if got.Status != "complete" || got.Review == nil || got.Review.Matched != 3 || got.Review.Skipped != 1 || got.Review.TargetRows != 3 {
			t.Fatalf("review: %+v %s", got.Review, got.Error)
		}
		assertAudit("subset", DatabaseSyncCounts{Inserts: 3})
		execSQL("UPDATE subset_to SET content='drift' WHERE target_id=1; DELETE FROM subset_to WHERE target_id=2")
		got, err = svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: plan.ID, ReviewOnly: true})
		if err != nil || got.Review.Conflicts != 1 || got.Review.Unfinished != 1 || got.Review.TargetRows != 2 || got.Review.SourceRows != 3 {
			t.Fatalf("drift: %+v %v", got.Review, err)
		}
	})
	t.Run("layout", func(t *testing.T) {
		create("layout")
		execSQL("INSERT INTO layout_from VALUES(1,'x')")
		addAudit("layout")
		plan := preview("layout", "", false)
		execSQL("ALTER TABLE layout_to ADD COLUMN extra text")
		got := apply(plan)
		if got.Status != "paused" || !got.NeedsPreview {
			t.Fatal(got.Status, got.Error)
		}
		assertAudit("layout", DatabaseSyncCounts{})
	})

	t.Run("checkpoint failure", func(t *testing.T) {
		create("checkpoint")
		execSQL("INSERT INTO checkpoint_from VALUES(1,'x')")
		addAudit("checkpoint")
		plan := preview("checkpoint", "", false)
		if _, err := svc.db.SQL().Exec(`CREATE TRIGGER fail_checkpoint BEFORE UPDATE ON database_sync_jobs
 WHEN json_extract(CAST(NEW.payload AS TEXT),'$.Job.batches[0].status')='committed'
 BEGIN SELECT RAISE(ABORT,'checkpoint failure'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: plan.ID}); err == nil {
			t.Fatal("checkpoint accepted")
		}
		restart()
		if _, err := svc.db.SQL().Exec("DROP TRIGGER fail_checkpoint"); err != nil {
			t.Fatal(err)
		}
		saved, err := svc.GetDatabaseSync(plan.ID)
		if err != nil || saved.Batches[0].Status != "applying" {
			t.Fatal(saved.Status, err)
		}
		got := apply(saved)
		if got.Batches[0].Status != "verified" || got.Status != "complete" {
			t.Fatal(got.Status, got.Error)
		}
		assertAudit("checkpoint", DatabaseSyncCounts{Inserts: 1})
	})
	t.Run("connection", func(t *testing.T) {
		create("connection")
		execSQL("INSERT INTO connection_from VALUES(1,'x')")
		addAudit("connection")
		plan := preview("connection", "", false)
		altered := profile
		altered.Host = "localhost"
		if _, err := svc.UpdateSavedDatabaseProfile("", DatabaseConnectionInput{Profile: altered}); err != nil {
			t.Fatal(err)
		}
		connect()
		got := apply(plan)
		if got.Status != "paused" || !got.NeedsPreview {
			t.Fatal(got.Status, got.Error)
		}
		assertAudit("connection", DatabaseSyncCounts{})
		if _, err := svc.UpdateSavedDatabaseProfile("", DatabaseConnectionInput{Profile: profile}); err != nil {
			t.Fatal(err)
		}
		connect()
	})

	group := uuid.NewString()
	var jobs []DatabaseSyncJob
	for index, name := range []string{"alpha", "beta"} {
		create(name)
		execSQL("INSERT INTO " + name + "_from VALUES (1,'new1'),(2,'new2'),(3,'new3'),(4,'new4')")
		execSQL("INSERT INTO " + name + "_to VALUES (3,'old3'),(4,'old4'),(5,'old5'),(6,'old6')")
		addAudit(name)
		job := preview(name, group, true)
		excluded := []string{job.Operations[index].ID, job.Operations[index+2].ID, job.Operations[index+4].ID}
		jobs = append(jobs, save(job, index == 0, excluded))
	}
	restart()
	restored, err := svc.GetDatabaseSyncGroup(jobs[1].ID)
	if err != nil || len(restored) != 2 {
		t.Fatalf("restore group: %d / %v", len(restored), err)
	}
	for i, job := range restored {
		if !slices.Equal(job.Selection.Excluded, jobs[i].Selection.Excluded) || job.Selection.Selected != (i == 0) ||
			!slices.Equal(job.RequestedFields, jobs[i].RequestedFields) || !slices.Equal(job.RequestedKeys, jobs[i].RequestedKeys) ||
			job.Pending != (DatabaseSyncCounts{Inserts: 1, Updates: 1, Deletes: 1}) || !job.Operations[0].Editable {
			t.Fatalf("restore %s selection and mapping: %+v", job.Target.Table, job)
		}
		for index, operation := range job.Operations {
			if operation.ID != jobs[i].Operations[index].ID || len(operation.Key) != 1 || len(operation.Source)+len(operation.Target) != 0 {
				t.Fatalf("restored operation %d: %+v", index, operation)
			}
		}
		if i == 1 {
			oldRevision := job.Selection.Revision
			job = save(job, true, job.Selection.Excluded[1:])
			if _, err := svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: job.ID, SelectionRevision: oldRevision}); err == nil {
				t.Fatal("stale confirmation revision was accepted")
			}
		}
		result := apply(job)
		if result.Status != "complete" || result.Pending != (DatabaseSyncCounts{}) {
			t.Fatalf("apply %s: %+v", job.Target.Table, result)
		}
		assertAudit([]string{"alpha", "beta"}[i], job.Pending)
	}
	for _, check := range []struct{ query, want string }{
		{"SELECT string_agg(row_id::text, ',' ORDER BY row_id) FROM sync_audit WHERE target_table='alpha_to'", "2,4,6"},
		{"SELECT string_agg(row_id::text, ',' ORDER BY row_id) FROM sync_audit WHERE target_table='beta_to'", "1,2,3,5"},
	} {
		var actual string
		if err := db.QueryRowContext(ctx, check.query).Scan(&actual); err != nil || actual != check.want {
			t.Fatalf("selected keys = %s, want %s: %v", actual, check.want, err)
		}
	}
	t.Log("two tables restored independently; audit INSERT/UPDATE/DELETE counts were 1/1/1 and 2/1/1")

	create("older")
	execSQL("INSERT INTO older_from VALUES (1,'new')")
	execSQL("INSERT INTO older_to VALUES (2,'old')")
	job := preview("older", "", true)
	record, err := svc.loadDatabaseSync(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.Version, record.Job.Selection = 1, nil
	if err := svc.saveDatabaseSync(record); err != nil {
		t.Fatal(err)
	}
	result := apply(DatabaseSyncJob{ID: job.ID})
	if !result.NeedsPreview || result.Delete || result.Status != "blocked" {
		t.Fatalf("legacy diff must be re-previewed: %+v", result)
	}
	job = preview("older", "", false)
	if job.Delete || job.Pending.Deletes != 0 || job.Pending.Inserts != 1 {
		t.Fatalf("delete opt-in must default off: %+v", job)
	}

	create("resume")
	execSQL(fmt.Sprintf("INSERT INTO resume_from SELECT i,'payload' FROM generate_series(1,%d) i", databaseSyncBatchSize+2))
	addAudit("resume")
	job = preview("resume", "", false)
	// Integer keys are compared by their encoded text. Select the actual last
	// operation so the stale row and injected failure are in the second batch.
	if len(job.Operations) != databaseSyncBatchSize+2 {
		t.Fatalf("unexpected operation count: %d", len(job.Operations))
	}
	lastID, err := strconv.Atoi(*job.Operations[len(job.Operations)-1].Key[0])
	if err != nil {
		t.Fatal(err)
	}
	execSQL(fmt.Sprintf("UPDATE resume_from SET payload='stale' WHERE id=%d", lastID))
	result = apply(job)
	if result.Status != "conflict" || !result.NeedsPreview || result.Batches[0].Status != "pending" {
		t.Fatalf("stale later batch must require another preview before writing: %+v", result)
	}
	assertAudit("resume", DatabaseSyncCounts{})
	job = preview("resume", "", false)
	execSQL(fmt.Sprintf("ALTER TABLE resume_to ADD CONSTRAINT fail_last_batch CHECK (target_id <> %d)", lastID))
	result = apply(job)
	if result.Status != "failed" || result.Batches[0].Status != "committed" || result.Batches[1].Status != "failed" {
		t.Fatalf("expected one committed and one failed batch: %+v", result)
	}
	assertAudit("resume", DatabaseSyncCounts{Inserts: 100})
	restart()
	job, err = svc.GetDatabaseSync(job.ID)
	if err != nil || job.Pending.Inserts != 2 || job.Operations[0].Editable || !job.Operations[101].Editable {
		t.Fatalf("resumed batch editability and counts: %v / %v", job.Pending, err)
	}
	job = save(job, true, []string{job.Operations[101].ID})
	execSQL("ALTER TABLE resume_to DROP CONSTRAINT fail_last_batch")
	result = apply(job)
	if result.Status != "complete" || result.Batches[0].Status != "committed" ||
		result.Batches[1].Status != "committed" || result.Batches[1].Inserts != 1 {
		t.Fatalf("resume with edited final batch: %+v", result)
	}
	assertAudit("resume", DatabaseSyncCounts{Inserts: 101})
	t.Log("legacy plan blocked, stale later batch wrote zero rows, committed 100-row batch skipped after restart")

	create("canceled")
	execSQL("INSERT INTO canceled_from VALUES (1,'resume')")
	addAudit("canceled")
	job = preview("canceled", "", false)
	canceled, stop := context.WithCancel(ctx)
	stop()
	result, err = svc.RunDatabaseSync(canceled, DatabaseSyncRunInput{JobID: job.ID})
	if err != nil || result.Status != "paused" || result.Progress.ETASeconds != nil {
		t.Fatalf("canceled sync did not retain a resumable plan: %+v / %v", result, err)
	}
	assertAudit("canceled", DatabaseSyncCounts{})
	result = apply(result)
	assertAudit("canceled", DatabaseSyncCounts{Inserts: 1})

	record, err = svc.loadDatabaseSync(result.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.Job.Status, record.Job.Batches[0].Status = "paused", "applying"
	if err := svc.saveDatabaseSync(record); err != nil {
		t.Fatal(err)
	}
	restart()
	result = apply(record.view())
	if result.Status != "complete" || result.Batches[0].Status != "verified" {
		t.Fatalf("commit reconciliation did not verify the journal: %+v", result)
	}
	assertAudit("canceled", DatabaseSyncCounts{Inserts: 1})
	t.Log("cancellation wrote zero rows, and reconciliation after restart did not repeat the committed insert")
}
