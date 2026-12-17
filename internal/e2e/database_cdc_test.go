package e2e

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"termferry/internal/service"
)

func TestDatabaseCDCMySQL(t *testing.T) {
	sourceID := os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_DOCKER_ID")
	if sourceID == "" {
		t.Skip("Run tests/fixtures/database/run.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	root := func(statement string) {
		t.Helper()
		command := exec.CommandContext(ctx, "docker", "exec", sourceID, "mysql", "-uroot", "-ptermferry-fixture-only-root", "-e", statement)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("configure isolated CDC MySQL fixture: %v / %s", err, output)
		}
	}
	root("GRANT RELOAD, REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO 'termferry'@'%'")

	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	first := openDatabaseFixture(t, svc, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	second, err := svc.OpenWorkspaceSession(first.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(second.WorkspaceID) })
	password := os.Getenv("TERMFERRY_DATABASE_E2E_MYSQL_PASSWORD")
	open := func(ws *service.WorkspaceInfo, name, transport, container string) (service.DatabaseCompareEndpoint, *sql.DB) {
		t.Helper()
		profile, err := svc.SaveDatabaseProfile(ws.WorkspaceID, service.DatabaseConnectionInput{
			Profile: service.DatabaseProfile{
				Name: name, Engine: service.DatabaseMySQL, Transport: transport, ContainerID: container,
				Host: "127.0.0.1", Username: "termferry", Database: "termferry",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.OpenDatabaseConnection(ctx, ws.WorkspaceID, profile.ID, password); err != nil {
			t.Fatal(err)
		}
		db, _, _, err := svc.DatabaseSession(ws.WorkspaceID, profile.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return service.DatabaseCompareEndpoint{
			WorkspaceID: ws.WorkspaceID, ConnectionID: profile.ID, Database: "termferry", Schema: "termferry", Table: "tf_cdc",
		}, db
	}
	source, sourcePool := open(first, "CDC source", "docker", sourceID)
	target, targetPool := open(second, "CDC target", "tcp", "")
	run := func(db *sql.DB, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s / %v", statement, err)
			}
		}
	}
	for _, db := range []*sql.DB{sourcePool, targetPool} {
		run(db, "CREATE TABLE tf_cdc (id BIGINT PRIMARY KEY, note VARCHAR(40), amount DECIMAL(10,3), raw BLOB) ENGINE=InnoDB")
	}
	run(sourcePool, "INSERT INTO tf_cdc VALUES(1,'seed',1.000,X'00FF'),(2,'remove',2.100,NULL)")
	result, err := svc.InitializeDatabaseCDC(ctx, service.DatabaseCDCInput{Source: source, Target: target})
	if err != nil || result.Status != "ready" || result.SnapshotRows != 2 || result.File == "" || result.Position == 0 {
		t.Fatalf("initialize: %+v / %v", result, err)
	}
	jobID := result.ID
	run(sourcePool, "UPDATE tf_cdc SET note='changed',amount=123.456 WHERE id=1", "DELETE FROM tf_cdc WHERE id=2", "INSERT INTO tf_cdc VALUES(3,'new',0.001,NULL)")
	result, err = svc.PollDatabaseCDC(ctx, service.DatabaseCDCPollInput{ID: jobID, MaxTransactions: 1, WaitSeconds: 5})
	if err != nil || result.Status != "ready" || result.AppliedTransactions != 1 {
		t.Fatalf("first transaction: %+v / %v", result, err)
	}
	if err := svc.CloseWorkspace(first.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	reopened, err := svc.OpenWorkspaceSession(first.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseWorkspace(reopened.WorkspaceID) })
	if _, err := svc.OpenDatabaseConnection(ctx, reopened.WorkspaceID, source.ConnectionID, password); err != nil {
		t.Fatal(err)
	}
	source.WorkspaceID = reopened.WorkspaceID
	sourcePool, _, _, err = svc.DatabaseSession(reopened.WorkspaceID, source.ConnectionID, "")
	if err != nil {
		t.Fatal(err)
	}
	poll := service.DatabaseCDCPollInput{ID: jobID, SourceWorkspaceID: reopened.WorkspaceID, MaxTransactions: 2, WaitSeconds: 5}
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "ready" || result.AppliedRows != 3 || result.AppliedTransactions != 3 {
		t.Fatalf("resume inserts updates deletes: %+v / %v", result, err)
	}
	poll.WaitSeconds = 1
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "ready" || result.AppliedRows != 3 {
		t.Fatalf("already applied rows remained stable: %+v / %v", result, err)
	}
	var notes string
	if err := targetPool.QueryRowContext(ctx, "SELECT GROUP_CONCAT(CONCAT(id,':',note,':',amount) ORDER BY id) FROM tf_cdc").Scan(&notes); err != nil ||
		notes != "1:changed:123.456,3:new:0.001" {
		t.Fatalf("target values: %s / %v", notes, err)
	}
	run(targetPool, "UPDATE tf_cdc SET note='target changed' WHERE id=1")
	run(sourcePool, "UPDATE tf_cdc SET note='source changed' WHERE id=1")
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "conflict" || result.AppliedRows != 3 {
		t.Fatalf("external target change: %+v / %v", result, err)
	}
	run(targetPool, "UPDATE tf_cdc SET note='changed' WHERE id=1")
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "ready" || result.AppliedRows != 4 {
		t.Fatalf("recover after target conflict: %+v / %v", result, err)
	}
	run(sourcePool, "ALTER TABLE tf_cdc ADD COLUMN note2 INT")
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "reinitialize" || !strings.Contains(result.Error, "结构") {
		t.Fatalf("changed schema: %+v / %v", result, err)
	}
	root("FLUSH BINARY LOGS; PURGE BINARY LOGS BEFORE NOW() + INTERVAL 1 SECOND")
	result, err = svc.PollDatabaseCDC(ctx, poll)
	if err != nil || result.Status != "reinitialize" || !strings.Contains(result.Error, "过期") {
		t.Fatalf("expired log position: %+v / %v", result, err)
	}
}
