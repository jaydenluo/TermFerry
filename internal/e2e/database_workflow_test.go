package e2e

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/model"
	"termferry/internal/service"
)

func TestDatabaseCrossHostWorkflow(t *testing.T) {
	key := os.Getenv("TERMFERRY_DATABASE_WORKFLOW_SSH_KEY")
	if key == "" {
		t.Skip("run tests/fixtures/database/workflow.sh to enable the isolated cross-host fixture")
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	source := openWorkflowHost(t, svc, key, "SOURCE")
	target := openWorkflowHost(t, svc, key, "TARGET")
	for _, direction := range []struct{ from, to string }{
		{source.WorkspaceID, "TARGET"}, {target.WorkspaceID, "SOURCE"},
	} {
		ip := net.ParseIP(os.Getenv("TERMFERRY_DATABASE_WORKFLOW_" + direction.to + "_IP"))
		if ip == nil {
			t.Fatal("missing fixture container IP")
		}
		probe := `timeout 2 bash -c 'echo > /dev/tcp/` + ip.String() + `/22' >/dev/null 2>&1 && echo reachable || echo isolated`
		out, err := svc.RunRemoteCommand(direction.from, probe)
		if err != nil || strings.TrimSpace(out) != "isolated" {
			t.Fatalf("expected isolated SSH networks: %s %v", out, err)
		}
	}

	const password = "termferry-fixture-only"
	profileInfo := service.DatabaseProfile{Engine: service.DatabasePostgres, Database: "termferry", Username: "termferry"}
	left := profileInfo
	left.Name, left.Transport, left.ContainerID = "Source container", "docker", os.Getenv("TERMFERRY_DATABASE_WORKFLOW_SOURCE_DB")
	right := profileInfo
	right.Name, right.Transport, right.SocketPath = "Target socket", "unix", "/sockets/postgres/.s.PGSQL.5432"
	openDB := func(ws *service.WorkspaceInfo, input service.DatabaseProfile) (service.DatabaseProfile, *sql.DB) {
		t.Helper()
		p, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{Profile: input})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, p.ID, password); err != nil {
			t.Fatal(err)
		}
		pool, _, _, err := svc.DatabaseSession(ws.WorkspaceID, p.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return p, pool
	}
	leftProfile, leftPool := openDB(source, left)
	rightProfile, rightPool := openDB(target, right)
	run := func(db *sql.DB, statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, pool := range []*sql.DB{leftPool, rightPool} {
		run(pool, `CREATE TABLE workflow_events (id BIGINT PRIMARY KEY, created_at DATE NOT NULL, payload TEXT NOT NULL)`)
	}
	const rowCount = 1000
	run(leftPool, fmt.Sprintf(`INSERT INTO workflow_events SELECT n, CASE WHEN n <= 10 THEN DATE '2020-01-01' ELSE DATE '2025-01-01' END, md5(n::text) FROM generate_series(1,%d) AS n`, rowCount))
	run(rightPool, `CREATE DATABASE termferry_workflow_restore`)
	from := service.DatabaseCompareEndpoint{WorkspaceID: source.WorkspaceID, ConnectionID: leftProfile.ID, Database: "termferry", Schema: "public", Table: "workflow_events"}
	to := service.DatabaseCompareEndpoint{WorkspaceID: target.WorkspaceID, ConnectionID: rightProfile.ID, Database: "termferry", Schema: "public", Table: "workflow_events"}

	browse, err := svc.ListDatabaseCatalog(ctx, from.WorkspaceID, service.DatabaseCatalogInput{ConnectionID: from.ConnectionID, Database: from.Database, Schema: from.Schema})
	if err != nil || len(browse.Tables) != 1 || browse.Tables[0].Name != from.Table {
		t.Fatalf("browse source table: %+v %v", browse, err)
	}
	comparison := service.DatabaseDataCompareInput{Source: from, Target: to, Limit: 5}
	started := time.Now()
	difference, err := svc.CompareDatabaseData(ctx, comparison)
	if err != nil || difference.Summary.SourceOnly != rowCount || !difference.HasMore {
		t.Fatalf("cross-host compare: %+v %v", difference, err)
	}
	t.Logf("read and compared %d rows in %s", rowCount, time.Since(started))

	plan, err := svc.PreviewDatabaseSync(ctx, service.DatabaseSyncInput{Comparison: comparison, Mode: "full"})
	if err != nil || plan.Status != "ready" || plan.Planned.Inserts != rowCount {
		t.Fatalf("cross-host sync plan: %+v %v", plan, err)
	}
	started = time.Now()
	operation, interrupt := context.WithCancel(ctx)
	interrupt()
	_, _ = svc.RunDatabaseSync(operation, service.DatabaseSyncRunInput{JobID: plan.ID, SourceWorkspaceID: from.WorkspaceID, TargetWorkspaceID: to.WorkspaceID})
	if err := svc.CloseWorkspace(from.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	newSource, err := svc.OpenWorkspaceSession(source.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(newSource.WorkspaceID) })
	if _, err := svc.OpenDatabaseConnection(ctx, newSource.WorkspaceID, from.ConnectionID, password); err != nil {
		t.Fatal(err)
	}
	from.WorkspaceID = newSource.WorkspaceID
	comparison.Source = from
	backOnline := time.Since(started)
	startSync := time.Now()
	result, err := svc.RunDatabaseSync(ctx, service.DatabaseSyncRunInput{JobID: plan.ID, SourceWorkspaceID: from.WorkspaceID, TargetWorkspaceID: to.WorkspaceID})
	if err != nil || result.Status != "complete" {
		t.Fatalf("cross-host sync after SSH reconnect: %+v %v", result, err)
	}
	t.Logf("restored source SSH session in %s and synchronized %d rows in %s", backOnline, rowCount, time.Since(startSync))
	started = time.Now()
	verified, err := svc.CompareDatabaseData(ctx, comparison)
	if err != nil || verified.Summary.Equal != rowCount || len(verified.Differences) != 0 {
		t.Fatalf("cross-host sync verification: %+v %v", verified, err)
	}
	t.Logf("verified %d synchronized rows in %s", rowCount, time.Since(started))

	archive := filepath.Join(t.TempDir(), "workflow.tfbackup")
	cleanup := service.DatabaseCleanupInput{Database: to.Database, Schema: to.Schema, Table: to.Table, Action: "delete",
		Column: "created_at", End: "2021-01-01", MaxRows: 50, BatchSize: 5, Backup: &service.DatabaseBackupInput{Path: archive}}
	preview, err := svc.PreviewDatabaseCleanup(ctx, to.WorkspaceID, to.ConnectionID, cleanup)
	if err != nil || preview.ExpectedRows != 10 || preview.BackupPath != archive {
		t.Fatalf("cross-host workflow cleanup preview: %+v %v", preview, err)
	}
	started = time.Now()
	cleaned, err := svc.RunDatabaseCleanup(ctx, to.WorkspaceID, to.ConnectionID, preview.Version, cleanup, nil)
	if err != nil || cleaned.Status != "complete" || cleaned.DeletedRows != 10 || cleaned.CommittedBatches != 2 || cleaned.BackupPath != archive {
		t.Fatalf("backup before cleanup: %+v %v", cleaned, err)
	}
	t.Logf("local backup and two cleanup batches completed in %s", time.Since(started))
	manifest, err := svc.VerifyDatabaseBackup(ctx, archive)
	if err != nil || len(manifest.Files) != 1 || manifest.Files[0].Size == 0 {
		t.Fatalf("local archive verification: %+v %v", manifest, err)
	}
	fixtureRestore := service.DatabaseRestoreInput{Path: archive, Database: "termferry_workflow_restore"}
	restorePreview, err := svc.PreviewDatabaseRestore(ctx, to.WorkspaceID, to.ConnectionID, fixtureRestore)
	if err != nil || !restorePreview.Ready {
		t.Fatalf("trial restore preview: %+v %v", restorePreview, err)
	}
	started = time.Now()
	fixtureRestore.PreviewToken = restorePreview.PreviewToken
	restored, err := svc.RestoreDatabaseBackup(ctx, to.WorkspaceID, to.ConnectionID, fixtureRestore)
	if err != nil || !restored.Verified {
		t.Fatalf("trial restore: %+v %v", restored, err)
	}
	check, _, _, err := svc.DatabaseSession(to.WorkspaceID, to.ConnectionID, fixtureRestore.Database)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		db     *sql.DB
		wanted int
	}{{rightPool, rowCount - 10}, {check, rowCount}} {
		var count int
		if err := test.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM workflow_events").Scan(&count); err != nil || count != test.wanted {
			t.Fatalf("expected %d rows, got %d: %v", test.wanted, count, err)
		}
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("restored archive of %d bytes in %s, Go heap currently %d bytes", manifest.Files[0].Size, time.Since(started), mem.HeapAlloc)
	if os.Getenv("TERMFERRY_DATABASE_WORKFLOW_LARGE") == "1" {
		t.Run("million rows at injected SSH latency", func(t *testing.T) {
			testWorkflowLarge(t, svc, from, to)
		})
	}
}

func testWorkflowLarge(t *testing.T, svc *service.Service, from, to service.DatabaseCompareEndpoint) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	const count = 1000000
	from.Table, to.Table = "workflow_large", "workflow_large"
	for _, endpoint := range []service.DatabaseCompareEndpoint{from, to} {
		pool, _, _, err := svc.DatabaseSession(endpoint.WorkspaceID, endpoint.ConnectionID, endpoint.Database)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, `CREATE TABLE workflow_large (id BIGINT PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if endpoint == from {
			if _, err := pool.ExecContext(ctx, `INSERT INTO workflow_large SELECT n, md5(n::text) FROM generate_series(1,1000000) AS n`); err != nil {
				t.Fatal(err)
			}
		}
	}
	var peak atomic.Uint64
	record := func() {
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		for current := peak.Load(); mem.HeapAlloc > current && !peak.CompareAndSwap(current, mem.HeapAlloc); current = peak.Load() {
		}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				record()
			}
		}
	}()
	defer close(done)
	started := time.Now()
	difference, err := svc.CompareDatabaseData(ctx, service.DatabaseDataCompareInput{Source: from, Target: to, Limit: 5})
	if err != nil || difference.Summary.SourceOnly != count || len(difference.Differences) != 5 || !difference.HasMore {
		t.Fatalf("large cross-host comparison: %+v %v", difference, err)
	}
	elapsed := time.Since(started)
	t.Logf("compared %d rows under 30ms egress delay per SSH host in %s at %.0f rows/s, sampled peak Go heap %d bytes", count, elapsed, count/elapsed.Seconds(), peak.Load())
	archive := filepath.Join(t.TempDir(), "large.tfbackup")
	started = time.Now()
	_, err = svc.CreateDatabaseBackup(ctx, from.WorkspaceID, from.ConnectionID, service.DatabaseBackupInput{Path: archive,
		Database: from.Database, Schema: from.Schema, Tables: []string{from.Table}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	elapsed = time.Since(started)
	verifyStart := time.Now()
	manifest, err := svc.VerifyDatabaseBackup(ctx, archive)
	if err != nil || len(manifest.Files) != 1 || manifest.Files[0].Size == 0 {
		t.Fatalf("large local archive verification: %+v %v", manifest, err)
	}
	t.Logf("backed up %d rows to %d bytes in %s (%.0f rows/s) and verified archive in %s, sampled peak Go heap %d bytes", count, manifest.Files[0].Size,
		elapsed, count/elapsed.Seconds(), time.Since(verifyStart), peak.Load())
}

func openWorkflowHost(t *testing.T, svc *service.Service, key, direction string) *service.WorkspaceInfo {
	t.Helper()
	port, err := strconv.Atoi(os.Getenv("TERMFERRY_DATABASE_WORKFLOW_" + direction + "_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := svc.AddServer(service.ServerInput{Alias: strings.ToLower(direction), Host: "127.0.0.1", Port: port, User: "root",
		Connection: &model.ConnectionSettings{AuthMode: "key", PrivateKeyPath: key}})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := svc.OpenWorkspaceSession(server.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(workspace.WorkspaceID) })
	return workspace
}
