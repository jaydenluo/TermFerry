package service

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestDatabaseReadOnlyTargets(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	const ws = directDatabaseWorkspaceID
	// No database server is needed. Exercise each service entry with live
	// session identities and an isolated pool that must never receive a write.
	if _, err := s.directDatabaseWorkspace.databaseContext(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"from", "to"} {
		life, cancel := context.WithCancel(ctx)
		pool, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		s.directDatabaseWorkspace.database.sessions[id] = &databaseSession{ctx: life, cancel: cancel,
			profile: DatabaseProfile{ID: id, Database: "db", Engine: DatabaseMySQL, ReadOnly: id == "to"},
			pools:   map[string]*sql.DB{"db": pool}}
	}
	denied := func(action string, err error) {
		t.Helper()
		if !errors.Is(err, errDatabaseProfileReadOnly) {
			t.Errorf("%s: expected read-only error, got %v", action, err)
		}
	}
	if _, _, _, err := s.databaseTargetSession(ws, "from", "db", true); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.databaseTargetSession(ws, "to", "db", false); err != nil {
		t.Fatal(err)
	}
	table := DatabaseTableInput{ConnectionID: "to", Database: "db", Table: "orders"}
	denied("edit", s.UpdateDatabaseCells(ctx, ws, DatabaseBatchEditInput{DatabaseTableInput: table}))
	_, err = s.ApplyDatabaseDesign(ctx, ws, DatabaseDesignInput{DatabaseTableInput: table})
	denied("design", err)
	_, err = s.ImportDatabaseData(ctx, ws, "", DatabaseImportInput{DatabaseTableInput: table}, "apply")
	denied("import", err)
	for _, action := range []string{"begin", "execute", "commit"} {
		_, err = s.RunDatabaseQuery(ctx, ws, DatabaseQueryInput{ConnectionID: "to", Database: "db", TransactionID: "tx", TransactionAction: action})
		denied("transaction "+action, err)
	}
	rule := DatabaseCleanupInput{Database: "db"}
	_, err = s.RunDatabaseCleanup(ctx, ws, "to", "", rule, nil)
	denied("cleanup", err)
	denied("schedule", s.ScheduleDatabaseCleanup(ctx, ws, "to", "", rule, "03:00"))
	_, err = s.RestoreDatabaseBackup(ctx, ws, "to", DatabaseRestoreInput{Path: filepath.Join(t.TempDir(), "example.tfbackup"), PreviewToken: "apply"})
	denied("restore", err)
	_, err = s.TransferDorisTable(ctx, ws, "to", DorisTransferInput{})
	denied("doris", err)
	source := DatabaseCompareEndpoint{WorkspaceID: ws, ConnectionID: "from", Database: "db", Table: "orders"}
	target := source
	target.ConnectionID = "to"
	_, err = s.InitializeDatabaseCDC(ctx, DatabaseCDCInput{Source: source, Target: target})
	denied("cdc", err)
	_, err = s.databaseCrossOpen(ctx, &databaseCrossRecord{Result: DatabaseCrossResult{Source: source, Target: target}}, false)
	denied("cross", err)
	record := databaseSyncRecord{Version: 3, Job: DatabaseSyncJob{ID: uuid.NewString(), Source: source, Target: target, Status: "ready"}}
	record.SourceSignature, err = s.databaseSyncSignature(source)
	if err != nil {
		t.Fatal(err)
	}
	record.TargetSignature, err = s.databaseSyncSignature(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveDatabaseSync(record); err != nil {
		t.Fatal(err)
	}
	job, err := s.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: record.Job.ID})
	if err != nil || job.Status != "paused" || job.Error != errDatabaseProfileReadOnly.Error() {
		t.Fatalf("sync: status %s error %q %v", job.Status, job.Error, err)
	}
}
