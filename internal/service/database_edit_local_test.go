package service

import (
	"context"
	"database/sql"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// go test ./internal/service -run '^TestEditDatabaseCellIntegration$/(postgres|mysql)$' -v -args -cell-edit-local
// Set -cell-edit-mysql-bin when mysqld isn't on PATH.
var localCellEdit = flag.Bool("cell-edit-local", false, "start disposable PostgreSQL and MySQL instances for cell edits")
var cellEditMySQLBin = flag.String("cell-edit-mysql-bin", "", "MySQL server binary directory")

func startCellEditFixture(t *testing.T, engine string) int {
	t.Helper()
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
	}
	data := filepath.Join(dir, "data")
	if engine == DatabasePostgres {
		run("initdb", "-D", data, "-U", "termferry", "-A", "trust", "--no-sync", "-E", "UTF8")
		run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o",
			"-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
		t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
		run("createdb", "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "termferry", "termferry")
		return port
	}
	server := filepath.Join(*cellEditMySQLBin, "mysqld")
	run(server, "--no-defaults", "--initialize-insecure", "--datadir="+data)
	initFile := filepath.Join(dir, "init.sql")
	if err := os.WriteFile(initFile, []byte("ALTER USER 'root'@'localhost' IDENTIFIED BY 'fixture-local-only';\nCREATE DATABASE termferry;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(server, "--no-defaults", "--datadir="+data, "--bind-address=127.0.0.1", "--port="+strconv.Itoa(port),
		"--mysqlx=OFF", "--socket=mysql.sock", "--init-file="+initFile, "--secure-file-priv=NULL")
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		select {
		case err := <-done:
			t.Fatalf("mysqld exited: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), time.Second)
		if err == nil {
			conn.Close()
			return port
		}
	}
	t.Fatal("mysqld did not start")
	return 0
}

// Wait until the last INSERT has reached the server before cancelling. These
// lock views are inspected only in the disposable, single-test instances.
func cancelCellEditAppend(t *testing.T, ctx context.Context, pool *sql.DB, engine, table string, submit func(context.Context) error) {
	t.Helper()
	blocker, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, "INSERT INTO "+table+" (code) VALUES ('excel-100')"); err != nil {
		t.Fatal(err)
	}
	waitSQL := "SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'INSERT INTO %'"
	if engine == DatabaseMySQL {
		waitSQL = "SELECT COUNT(*) FROM performance_schema.data_lock_waits"
	}
	pending, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- submit(pending) }()
	for {
		var waiting int
		if err := pool.QueryRowContext(pending, waitSQL).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("expected blocked final insert, got %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled append succeeded")
	}
}
