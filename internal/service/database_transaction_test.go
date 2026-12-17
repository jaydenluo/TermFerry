//go:build database_transaction_fixture

package service

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run against dedicated disposable servers with the database binaries in PATH:
// go test -tags database_transaction_fixture ./internal/service -run TestDatabaseManualTransactions -v -count=1
func TestDatabaseManualTransactions(t *testing.T) {
	// Homebrew installs these versioned binaries outside the default PATH.
	t.Setenv("PATH", "/opt/homebrew/opt/mysql@8.0/bin:/opt/homebrew/opt/postgresql@18/bin:"+os.Getenv("PATH"))
	for _, engine := range []string{DatabaseMySQL, DatabasePostgres} {
		t.Run(engine, func(t *testing.T) {
			port, user, db := startManualTransactionFixture(t, engine)
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close() })
			ctx := context.Background()
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
				Name: "transaction fixture", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: db,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, directDatabaseWorkspaceID, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(directDatabaseWorkspaceID, profile.ID, db)
			if err != nil {
				t.Fatal(err)
			}
			ddl := "CREATE TABLE items (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)"
			if engine == DatabaseMySQL {
				ddl += " ENGINE=InnoDB"
			}
			if _, err := pool.Exec(ddl); err != nil {
				t.Fatal(err)
			}
			query := func(id, action, statement string) DatabaseQueryResult {
				t.Helper()
				r, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{
					ConnectionID: profile.ID, Database: db, TransactionID: id, TransactionAction: action, SQL: statement, Editor: true, To: len(statement), Limit: 20,
				})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			state := func(r DatabaseQueryResult, want string) {
				t.Helper()
				if r.TransactionState != want {
					t.Fatalf("state = %+v, want %s", r, want)
				}
			}
			affected := func(r DatabaseQueryResult, want int64) {
				t.Helper()
				state(r, "active")
				if r.TransactionError != "" || len(r.Results) != 1 || r.Results[0].Result.AffectedRows == nil || *r.Results[0].Result.AffectedRows != want {
					t.Fatalf("expected %d affected rows, got %+v", want, r)
				}
			}
			read := func(reader *sql.DB, statement string, want int) {
				t.Helper()
				var value int
				if err := reader.QueryRow(statement).Scan(&value); err != nil || value != want {
					t.Fatalf("%s = %d, %v; want %d", statement, value, err, want)
				}
			}
			ro, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, Database: db, SQL: "INSERT INTO items VALUES (1, 10)"})
			if err == nil {
				t.Fatalf("readonly accepted INSERT: %+v", ro)
			}
			read(pool, "SELECT count(*) FROM items", 0)
			state(query("a", "begin", ""), "active")
			state(query("b", "begin", ""), "active")
			affected(query("a", "execute", "INSERT INTO items VALUES (1, 10)"), 1)
			other := query("b", "execute", "SELECT count(*) FROM items")
			if len(other.Results) != 1 || len(other.Results[0].Result.Rows) != 1 || *other.Results[0].Result.Rows[0][0] != "0" {
				t.Fatalf("transaction isolation: %+v", other)
			}
			state(query("b", "rollback", ""), "idle")
			read(pool, "SELECT count(*) FROM items", 0)
			state(query("a", "commit", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 10)
			state(query("c", "begin", ""), "active")
			affected(query("c", "execute", "UPDATE items SET n=20 WHERE id=1"), 1)
			affected(query("c", "execute", "INSERT INTO items VALUES (2, 30)"), 1)
			affected(query("c", "execute", "DELETE FROM items WHERE id=1"), 1)
			state(query("c", "rollback", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 10)
			read(pool, "SELECT count(*) FROM items", 1)
			state(query("d", "begin", ""), "active")
			affected(query("d", "execute", "UPDATE items SET n=40 WHERE id=1"), 1)
			affected(query("d", "execute", "INSERT INTO items VALUES (2, 30)"), 1)
			affected(query("d", "execute", "DELETE FROM items WHERE id=2"), 1)
			if engine == DatabaseMySQL {
				for _, implicit := range []string{"CREATE TABLE implicit_commit (id INT)", "ALTER TABLE items ADD extra INT", "TRUNCATE TABLE items", "SET autocommit=1", "COMMIT", "LOCK TABLES items WRITE", "/*! COMMIT */"} {
					r := query("d", "execute", implicit)
					if r.TransactionError == "" || r.TransactionState != "active" {
						t.Fatalf("implicit commit not rejected: %s: %+v", implicit, r)
					}
					read(pool, "SELECT n FROM items WHERE id=1", 10)
				}
			}
			state(query("d", "commit", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 40)
			read(pool, "SELECT count(*) FROM items", 1)
			state(query("e", "begin", ""), "active")
			affected(query("e", "execute", "UPDATE items SET n=50 WHERE id=1"), 1)
			state(query("e", "execute", "INSERT INTO items VALUES (1, 99)"), "failed")
			if _, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, Database: db, TransactionID: "e", TransactionAction: "commit"}); err == nil {
				t.Fatal("commit permitted after statement error")
			}
			state(query("e", "rollback", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 40)
			state(query("f", "begin", ""), "active")
			affected(query("f", "execute", "UPDATE items SET n=60 WHERE id=1"), 1)
			statement := "SELECT CONNECTION_ID()"
			if engine == DatabasePostgres {
				statement = "SELECT pg_backend_pid()"
			}
			row := query("f", "execute", statement).Results[0].Result.Rows[0][0]
			kill := "KILL CONNECTION " + *row
			if engine == DatabasePostgres {
				kill = "SELECT pg_terminate_backend(" + *row + ")"
			}
			if _, err := pool.Exec(kill); err != nil {
				t.Fatal(err)
			}
			r := query("f", "commit", "")
			state(r, "unknown")
			if r.TransactionError == "" {
				t.Fatal("missing ambiguous commit warning")
			}
			if _, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, Database: db, TransactionID: "f", TransactionAction: "commit"}); err == nil {
				t.Fatal("repeated commit accepted")
			}
			state(query("f", "abandon", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 40)
			state(query("g", "begin", ""), "active")
			affected(query("g", "execute", "UPDATE items SET n=70 WHERE id=1"), 1)
			if _, err := svc.RunDatabaseQuery(ctx, directDatabaseWorkspaceID, DatabaseQueryInput{ConnectionID: profile.ID, Database: "other", TransactionID: "g", TransactionAction: "commit"}); err == nil {
				t.Fatal("cross-database commit accepted")
			}
			state(query("g", "rollback", ""), "idle")
			read(pool, "SELECT n FROM items WHERE id=1", 40)
			t.Log("read-only rejection; INSERT/UPDATE/DELETE commit and rollback; dedicated-session isolation; error recovery; disconnected commit unknown and repeat rejected")
		})
	}
}

func startManualTransactionFixture(t *testing.T, engine string) (int, string, string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) {
		t.Helper()
		if output, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
	}
	if engine == DatabasePostgres {
		run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
		run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "pg.log"), "-o", "-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
		t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
		return port, "fixture", "postgres"
	}
	run("mysqld", "--no-defaults", "--initialize-insecure", "--datadir="+data)
	// Keep the socket name short enough for macOS Unix socket limits.
	socketDir, err := os.MkdirTemp("/tmp", "tf-tx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "my.sock")
	log := filepath.Join(dir, "mysql.log")
	process := exec.Command("mysqld", "--no-defaults", "--datadir="+data, "--bind-address=127.0.0.1", "--port="+strconv.Itoa(port), "--socket="+socket, "--log-error="+log, "--mysqlx=OFF", "--skip-log-bin", "--pid-file="+filepath.Join(dir, "mysql.pid"))
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if out, err := exec.Command("mysql", "--no-defaults", "-h127.0.0.1", "-P"+strconv.Itoa(port), "-uroot", "-e", "CREATE DATABASE IF NOT EXISTS fixture").CombinedOutput(); err == nil {
			return port, "root", "fixture"
		} else if !strings.Contains(string(out), "Can't connect") && !strings.Contains(string(out), "Lost connection") {
			t.Logf("waiting for mysql: %v: %s", err, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	output, _ := os.ReadFile(log)
	t.Fatal(fmt.Sprintf("MySQL startup failed: %s", output))
	return 0, "", ""
}
