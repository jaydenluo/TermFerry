//go:build sync_large

package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

func TestDatabaseSyncLarge(t *testing.T) {
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			port, database, username := startLargeSyncFixture(t, engine)
			const delay = 25 * time.Millisecond
			sshPort, hostKey := startLargeSyncSSHFixture(t, port, delay)
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			server, err := svc.AddServer(ServerInput{Alias: "sync benchmark", Host: "127.0.0.1",
				Port: sshPort, User: "fixture", Connection: &model.ConnectionSettings{AuthMode: "password"}})
			if err != nil {
				t.Fatal(err)
			}
			server.HostKeyFingerprint = hostKey
			if err := svc.servers.UpdateStatus(server); err != nil {
				t.Fatal(err)
			}
			workspace, err := svc.OpenWorkspaceSession(server.ID, largeSyncSSHPassword)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.CloseWorkspace(workspace.WorkspaceID)
			open := func(serverID, workspaceID, transport string) (DatabaseCompareEndpoint, *sql.DB) {
				profile, err := svc.CreateDatabaseProfile(serverID, DatabaseConnectionInput{Profile: DatabaseProfile{
					Name: "fixture " + transport, Engine: engine, Transport: transport, Host: "127.0.0.1",
					Port: port, Username: username, Database: database,
				}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := svc.OpenDatabaseConnection(ctx, workspaceID, profile.ID, ""); err != nil {
					t.Fatal(err)
				}
				db, _, _, err := svc.DatabaseSession(workspaceID, profile.ID, database)
				if err != nil {
					t.Fatal(err)
				}
				schema := database
				if engine == DatabasePostgres {
					schema = "public"
				}
				return DatabaseCompareEndpoint{WorkspaceID: workspaceID, ConnectionID: profile.ID, Database: database, Schema: schema}, db
			}
			fast, db := open("", directDatabaseWorkspaceID, "direct")
			slow, _ := open(server.ID, workspace.WorkspaceID, "tcp")
			runSQL := func(stmt string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			preview := func(endpoint DatabaseCompareEndpoint, prefix string) DatabaseSyncJob {
				t.Helper()
				from, to := endpoint, endpoint
				from.Table, to.Table = prefix+"_source", prefix+"_target"
				job, err := svc.PreviewDatabaseSync(ctx, DatabaseSyncInput{
					Update: true, Delete: true, Comparison: DatabaseDataCompareInput{Source: from, Target: to},
				})
				if err != nil || job.Status != "ready" && job.Status != "complete" {
					t.Fatalf("preview status=%s: %v", job.Status, err)
				}
				return job
			}
			apply := func(job DatabaseSyncJob, rows int) DatabaseSyncJob {
				t.Helper()
				result, err := svc.RunDatabaseSync(ctx, DatabaseSyncRunInput{JobID: job.ID, SelectionRevision: job.Selection.Revision})
				remaining := result.Remaining
				if err != nil || result.Status != "complete" || remaining == nil ||
					remaining.SourceOnly+remaining.TargetOnly+remaining.Changed+remaining.NullKey+remaining.DuplicateKey+remaining.CollationConflict != 0 ||
					result.Progress.CompletedRows != rows {
					t.Fatalf("apply status=%s error=%q remaining=%+v progress=%+v: %v", result.Status, result.Error, result.Remaining, result.Progress, err)
				}
				return result
			}
			payload := "text"
			if engine == DatabaseMySQL {
				payload = "longtext"
			}
			for _, prefix := range []string{"edge", "million"} {
				for _, suffix := range []string{"source", "target"} {
					runSQL(fmt.Sprintf("CREATE TABLE %s_%s (a int NOT NULL, b int NOT NULL, payload %s, PRIMARY KEY(a,b))", prefix, suffix, payload))
				}
			}
			runSQL("INSERT INTO edge_source VALUES (1,1,repeat('x',9000000)),(1,2,repeat('y',9000000)),(2,1,'new'),(2,2,NULL),(3,1,'tail')")
			runSQL("INSERT INTO edge_target VALUES (1,2,repeat('z',9000000)),(2,1,'old'),(2,3,'delete')")
			edge := preview(fast, "edge")
			if len(edge.Batches) < 2 {
				t.Fatalf("wide rows did not cross the byte boundary: %+v", edge.Batches)
			}
			edgeResult := apply(edge, 6)
			if edgeResult.Progress.PeakConcurrency != 1 {
				t.Fatalf("wide-row validation must stay serial: %+v", edgeResult.Progress)
			}
			zero := preview(fast, "edge")
			if zero.Status != "complete" || zero.Progress.TotalRows != 0 || zero.Progress.ETASeconds != nil {
				t.Fatalf("zero difference progress: %+v", zero.Progress)
			}
			t.Logf("wide composite updates/inserts/deletes and final batch reconciled, then zero differences")
			// Preload a million rows and sync a change set larger
			// than both the initial batch and the former total plan row limit.
			if engine == DatabasePostgres {
				runSQL("INSERT INTO million_source SELECT i/10,i%10,md5(i::text) FROM generate_series(0,999999) AS i")
			} else {
				runSQL("CREATE TABLE digits (n int PRIMARY KEY)")
				runSQL("INSERT INTO digits VALUES (0),(1),(2),(3),(4),(5),(6),(7),(8),(9)")
				runSQL("INSERT INTO million_source SELECT a.n*10000+b.n*1000+c.n*100+d.n*10+e.n,f.n,md5(a.n*10000+b.n*1000+c.n*100+d.n*10+e.n) FROM digits a CROSS JOIN digits b CROSS JOIN digits c CROSS JOIN digits d CROSS JOIN digits e CROSS JOIN digits f")
			}
			runSQL("INSERT INTO million_target SELECT * FROM million_source WHERE a < 95000")
			runtime.GC()
			start := time.Now()
			stop := make(chan struct{})
			memory := make(chan uint64, 1)
			go func() {
				timer := time.NewTicker(20 * time.Millisecond)
				defer timer.Stop()
				var peak uint64
				for {
					var stats runtime.MemStats
					runtime.ReadMemStats(&stats)
					peak = max(peak, stats.HeapAlloc)
					select {
					case <-timer.C:
					case <-stop:
						memory <- peak
						return
					}
				}
			}()
			defer close(stop)
			job := preview(slow, "million")
			previewTime := time.Since(start)
			result := apply(job, 50000)
			elapsed := time.Since(start)
			if result.Progress.PeakConcurrency != 2 {
				t.Fatalf("delayed narrow-row validation did not use exactly two workers: %+v", result.Progress)
			}
			batches := make([]int, len(result.Batches))
			for i, batch := range result.Batches {
				batches[i] = batch.DatabaseSyncCounts.rows()
				if batches[i] > databaseSyncMaxRows || batch.Bytes > databaseSyncMaxPlanBytes || batch.Status != "committed" {
					t.Fatalf("invalid batch: %+v", batch)
				}
			}
			if len(batches) < 3 || batches[0] >= batches[len(batches)-2] || batches[len(batches)-1] >= databaseSyncMaxRows {
				t.Fatalf("expected growth and a partial final batch: %v", batches)
			}
			var count int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM million_target").Scan(&count); err != nil || count != 1000000 {
				t.Fatalf("target count=%d: %v", count, err)
			}
			stop <- struct{}{}
			peak := <-memory
			t.Logf("real %s over TermFerry SSH forwarding, request forwarding delay=%s, rows=%d, sync rows=%d, preview=%s, total=%s, write rows/s=%.1f, payload KiB/s=%.1f, sampled peak Go heap MiB=%.1f, peak validation concurrency=%d, batches=%v",
				engine, delay, count, result.Progress.CompletedRows, previewTime, elapsed,
				result.Progress.RowsPerSecond, result.Progress.BytesPerSecond/1024, float64(peak)/(1<<20), result.Progress.PeakConcurrency, batches)
		})
	}
}

func syncFixturePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func startLargeSyncFixture(t *testing.T, engine string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	port := syncFixturePort(t)
	data := filepath.Join(dir, "data")
	log := filepath.Join(dir, "engine.log")
	run := func(name string, args ...string) {
		t.Helper()
		if _, err := exec.LookPath(name); err != nil && engine == DatabaseMySQL && runtime.GOOS == "darwin" {
			name = filepath.Join("/opt/homebrew/opt/mysql@8.0/bin", name)
		}
		if result, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, result)
		}
	}
	if engine == DatabasePostgres {
		run("initdb", "-D", data, "-U", "fixture", "-A", "trust", "--no-sync", "-E", "UTF8")
		run("pg_ctl", "-D", data, "-l", log, "-o", "-h 127.0.0.1 -p "+strconv.Itoa(port)+" -c unix_socket_directories=''", "-w", "start")
		t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
		return port, "postgres", "fixture"
	}
	socket := filepath.Join(dir, "mysql.sock")
	run("mysqld", "--no-defaults", "--initialize-insecure", "--datadir="+data, "--log-error="+log)
	run("mysqld", "--no-defaults", "--datadir="+data, "--socket="+socket, "--bind-address=127.0.0.1",
		"--port="+strconv.Itoa(port), "--mysqlx=OFF", "--max-allowed-packet=64M", "--log-error="+log, "--daemonize")
	t.Cleanup(func() { run("mysqladmin", "--no-defaults", "--socket="+socket, "-uroot", "shutdown") })
	run("mysql", "--no-defaults", "--socket="+socket, "-uroot", "-e", "CREATE DATABASE c03_fixture")
	return port, "c03_fixture", "root"
}

const largeSyncSSHPassword = "temporary-sync-fixture"

// The listener serves only the test workspace, with in-memory SFTP and a
// forwarding allowlist containing only this test's database listener.
func startLargeSyncSSHFixture(t *testing.T, port int, delay time.Duration) (int, string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if conn.User() != "fixture" || string(password) != largeSyncSSHPassword {
			return nil, fmt.Errorf("invalid fixture credentials")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		conn, channels, requests, err := ssh.NewServerConn(raw, config)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(requests)
		var workers sync.WaitGroup
		for channel := range channels {
			workers.Go(func() { serveLargeSyncSSHChannel(channel, port, delay) })
		}
		workers.Wait()
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return listener.Addr().(*net.TCPAddr).Port, sshx.Fingerprint(signer.PublicKey())
}

func serveLargeSyncSSHChannel(incoming ssh.NewChannel, port int, delay time.Duration) {
	if incoming.ChannelType() == "session" {
		channel, requests, err := incoming.Accept()
		if err != nil {
			return
		}
		defer channel.Close()
		for req := range requests {
			var payload struct{ Subsystem string }
			if req.Type != "subsystem" || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Subsystem != "sftp" {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			server := sftp.NewRequestServer(channel, sftp.InMemHandler())
			defer server.Close()
			_ = server.Serve()
			return
		}
		return
	}

	var destination struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if incoming.ChannelType() != "direct-tcpip" || ssh.Unmarshal(incoming.ExtraData(), &destination) != nil ||
		destination.Host != "127.0.0.1" || destination.Port != uint32(port) {
		_ = incoming.Reject(ssh.Prohibited, "unexpected fixture destination")
		return
	}
	server, err := net.DialTimeout("tcp4", net.JoinHostPort(destination.Host, strconv.Itoa(port)), time.Second)
	if err != nil {
		_ = incoming.Reject(ssh.ConnectionFailed, "fixture database unavailable")
		return
	}
	defer server.Close()
	channel, requests, err := incoming.Accept()
	if err != nil {
		return
	}
	defer channel.Close()
	go ssh.DiscardRequests(requests)
	var reply sync.WaitGroup
	reply.Go(func() {
		_, _ = io.Copy(channel, server)
		_ = channel.Close()
	})
	_, _ = io.Copy(largeSyncDelayWriter{Writer: server, delay: delay}, channel)
	_ = server.Close()
	reply.Wait()
}

type largeSyncDelayWriter struct {
	io.Writer
	delay time.Duration
}

func (writer largeSyncDelayWriter) Write(data []byte) (int, error) {
	time.Sleep(writer.delay)
	return writer.Writer.Write(data)
}
