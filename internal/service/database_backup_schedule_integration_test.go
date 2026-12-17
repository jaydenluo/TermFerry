//go:build backup_schedule

package service

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/model"
)

// go test -tags backup_schedule ./internal/service -run TestScheduledPostgres -v
// Requires local PostgreSQL tools and OpenSSH. Never reads an external DSN.
func TestScheduledPostgres(t *testing.T) {
	dir := t.TempDir()
	port := func() int {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = nativeDatabaseEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", name, err, out)
		}
	}
	pgPort := port()
	data := filepath.Join(dir, "pgdata")
	const password = "fixture-pass-local"
	pwfile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwfile, []byte(password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("initdb", "-D", data, "-U", "fixture", "-A", "scram-sha-256", "--pwfile="+pwfile, "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-o", "-h 127.0.0.1 -p "+strconv.Itoa(pgPort)+" -c unix_socket_directories=''", "-w", "start")
	defer run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop")
	for _, transport := range []string{"direct", "tcp"} {
		t.Run(transport, func(t *testing.T) {
			ctx := context.Background()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			ws, serverID := directDatabaseWorkspaceID, ""
			var rotate func()
			if transport == "tcp" {
				u, err := user.Current()
				if err != nil {
					t.Fatal(err)
				}
				sshPort := port()
				key := filepath.Join(dir, "login")
				run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key)
				var daemon *exec.Cmd
				stop := func() {
					if daemon != nil {
						_ = daemon.Process.Kill()
						_ = daemon.Wait()
						daemon = nil
					}
				}
				defer stop()
				start := func(name string) {
					stop()
					host := filepath.Join(dir, name)
					run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", host)
					config := fmt.Sprintf(`ListenAddress 127.0.0.1
Port %d
HostKey %s
AuthorizedKeysFile %s.pub
PidFile %s/sshd.pid
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
AuthenticationMethods publickey
AllowUsers %s
AllowTcpForwarding local
PermitOpen 127.0.0.1:%d
ForceCommand internal-sftp
Subsystem sftp internal-sftp
`, sshPort, host, key, dir, u.Username, pgPort)
					path := filepath.Join(dir, "sshd_config")
					if err := os.WriteFile(path, []byte(config), 0600); err != nil {
						t.Fatal(err)
					}
					daemon = exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", path)
					daemon.Stderr = os.Stderr
					if err := daemon.Start(); err != nil {
						t.Fatal(err)
					}
					for range 100 {
						c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), time.Second)
						if err == nil {
							c.Close()
							return
						}
						time.Sleep(30 * time.Millisecond)
					}
					t.Fatal("sshd failed to start")
				}
				start("original")
				rotate = func() { start("replacement") }
				srv, err := svc.AddServer(ServerInput{Alias: "schedule", Host: "127.0.0.1", Port: sshPort, User: u.Username, Connection: &model.ConnectionSettings{AuthMode: "key", PrivateKeyPath: key}})
				if err != nil {
					t.Fatal(err)
				}
				serverID = srv.ID
				opened, err := svc.OpenWorkspaceSession(srv.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				ws = opened.WorkspaceID
			}
			profile, err := svc.CreateDatabaseProfile(serverID, DatabaseConnectionInput{Profile: DatabaseProfile{
				Name: "scheduled", Engine: DatabasePostgres, Transport: transport, Host: "127.0.0.1", Port: pgPort, Username: "fixture", Database: "postgres",
			}, Password: password, RememberPassword: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.OpenDatabaseConnection(ctx, ws, profile.ID, ""); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(ws, profile.ID, "postgres")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec("CREATE TABLE marker_" + transport + " (id int primary key)"); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2032, 1, 31, 7, 0, 0, 0, time.Local)
			_, err = svc.saveDatabaseBackupPresetAt(at.Add(-time.Minute), ws, DatabaseBackupPreset{
				Name: "fixture", ProfileID: profile.ID, Directory: dir, Frequency: "custom", DailyAt: "07:00,07:01,07:02",
				RetentionMode: "count", RetentionValue: 1,
				Input: DatabaseBackupInput{Database: "postgres", Schema: "public", Tables: []string{"marker_" + transport}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(svc.settings.Get("database_backup_presets", ""), password) {
				t.Fatal("preset contains password")
			}
			tick := func(i int, mode, want string) {
				t.Helper()
				for range 2 {
					if err := svc.runScheduledDatabaseBackups(ctx, at.Add(time.Duration(i)*time.Minute)); err != nil {
						t.Fatal(err)
					}
				}
				jobs, err := svc.ListDatabaseBackupJobs()
				if err != nil || len(jobs) != i+1 || jobs[0].SessionMode != mode {
					t.Fatalf("jobs: %+v %v", jobs, err)
				}
				j := jobs[0]
				if want != "" {
					if j.Status != "failed" || !strings.Contains(j.Error, want) || strings.Contains(j.Error, password) {
						t.Fatalf("failure: %+v", j)
					}
					t.Log(j.Error)
					assertArchives(t, svc, jobs[1].Path)
				} else {
					manifest, err := svc.VerifyDatabaseBackup(ctx, j.Path)
					if err != nil || j.Status != "succeeded" || filepath.Dir(j.Path) != dir || len(manifest.Files) != 1 || len(manifest.Objects) == 0 {
						t.Fatalf("verify: %+v %v", j, err)
					}
					t.Log(mode, j.ScheduledAt, manifest.Files[0].SHA256)
					if i == 1 {
						assertScheduledRetention(t, jobs)
					}
				}
			}
			tick(0, "reused", "")
			if err := pool.Ping(); err != nil {
				t.Fatal(err)
			}
			if err := svc.CloseDatabaseConnection(ws, profile.ID); err != nil {
				t.Fatal(err)
			}
			if rotate != nil {
				if err := svc.CloseWorkspace(ws); err != nil {
					t.Fatal(err)
				}
			}
			tick(1, "temporary", "")
			if rotate != nil {
				// Older daily presets identified only the database profile. A
				// previously trusted key can be pinned without an interactive login.
				records, revision, err := svc.databaseBackupPresets()
				if err != nil || len(records) != 1 {
					t.Fatal(err)
				}
				original := *records[0].SSH
				records[0].SSH, records[0].ServerID = nil, ""
				records[0].Frequency, records[0].DailyAt, records[0].NextRun = "", "07:02", ""
				if err := svc.writeDatabaseBackupPresets(records, revision); err != nil {
					t.Fatal(err)
				}
				address := net.JoinHostPort(original.Host, strconv.Itoa(original.Port))
				if err := svc.VerifyHostKey(address, original.HostKey, func() (bool, error) { return true, nil }); err != nil {
					t.Fatal(err)
				}
				tick(2, "temporary", "")
				records, _, err = svc.databaseBackupPresets()
				if err != nil || records[0].SSH == nil || records[0].SSH.HostKey != original.HostKey || records[0].ServerID != serverID {
					t.Fatalf("legacy SSH identity missing: %+v %v", records, err)
				}
				rotate()
				at = at.AddDate(0, 0, 1).Add(-time.Minute)
				tick(3, "temporary", "指纹")
			} else {
				if _, err := svc.UpdateSavedDatabaseProfile("", DatabaseConnectionInput{Profile: profile}); err != nil {
					t.Fatal(err)
				}
				tick(2, "temporary", "缺少数据库密码")
			}
			if len(svc.workspaces) != 0 {
				t.Fatal("leaked workspace")
			}
		})
	}
}

// MySQL 8 is optional. Only the private, loopback-only instance below is used.
func TestScheduledMySQL(t *testing.T) {
	server, err := exec.LookPath("mysqld")
	if err != nil {
		server = "/opt/homebrew/opt/mysql@8.0/bin/mysqld"
		if _, err := os.Stat(server); err != nil {
			t.Skip("requires a local MySQL 8 server")
		}
	}
	dir := t.TempDir()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	data := filepath.Join(dir, "db")
	init := exec.Command(server, "--no-defaults", "--datadir="+data, "--initialize-insecure")
	init.Env = nativeDatabaseEnv()
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("init: %v %s", err, out)
	}
	seed := filepath.Join(dir, "seed.sql")
	const sql = "ALTER USER 'root'@'localhost' IDENTIFIED BY 'local-fixture-pass';\nCREATE DATABASE fixture;\nCREATE TABLE fixture.marker (id INT PRIMARY KEY);\nINSERT INTO fixture.marker VALUES (31);\n"
	if err := os.WriteFile(seed, []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(server, "--no-defaults", "--datadir="+data, "--bind-address=127.0.0.1", "--port="+strconv.Itoa(port), "--mysqlx=OFF", "--socket="+filepath.Join(dir, "m.sock"), "--pid-file="+filepath.Join(dir, "m.pid"), "--init-file="+seed)
	cmd.Env = nativeDatabaseEnv()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	p, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{
		Name: "MySQL", Engine: DatabaseMySQL, Host: "127.0.0.1", Transport: "direct", Port: port, Username: "root", Database: "fixture",
	}, Password: "local-fixture-pass", RememberPassword: true})
	if err != nil {
		t.Fatal(err)
	}
	const ws = directDatabaseWorkspaceID
	for range 100 {
		if _, err = svc.OpenDatabaseConnection(ctx, ws, p.ID, ""); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2032, 2, 29, 7, 0, 0, 0, time.Local)
	_, err = svc.saveDatabaseBackupPresetAt(at.Add(-time.Minute), ws, DatabaseBackupPreset{
		Name: "month end", ProfileID: p.ID, Directory: dir, Frequency: "monthly", ScheduleDay: 31, DailyAt: "07:00",
		RetentionMode: "count", RetentionValue: 1,
		Input: DatabaseBackupInput{Database: "fixture", Tables: []string{"marker"}, ToolPath: filepath.Join(filepath.Dir(server), "mysqldump")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, mode := range []string{"reused", "temporary"} {
		if i == 1 {
			if err := svc.CloseDatabaseConnection(ws, p.ID); err != nil {
				t.Fatal(err)
			}
			at = at.AddDate(0, 0, 31)
		}
		if err := svc.runScheduledDatabaseBackups(ctx, at); err != nil {
			t.Fatal(err)
		}
		jobs, err := svc.ListDatabaseBackupJobs()
		if err != nil || len(jobs) != i+1 || jobs[0].SessionMode != mode || jobs[0].Status != "succeeded" {
			t.Fatalf("jobs: %+v %v", jobs, err)
		}
		m, err := svc.VerifyDatabaseBackup(ctx, jobs[0].Path)
		if err != nil || len(m.Files) != 1 || len(m.Objects) != 1 || m.Objects[0].Name != "marker" || filepath.Dir(jobs[0].Path) != dir {
			t.Fatalf("archive: %+v %v", m, err)
		}
		t.Log(mode, jobs[0].ScheduledAt, m.Files[0].SHA256)
		if i == 1 {
			assertScheduledRetention(t, jobs)
		}
	}
}

func assertScheduledRetention(t *testing.T, jobs []DatabaseBackupJob) {
	t.Helper()
	report := jobs[0].Retention
	if report == nil || report.Error != "" || report.Removed != 1 || jobs[1].CleanupState != "removed" || jobs[1].CleanupBy != jobs[0].ID {
		t.Fatalf("scheduled cleanup: %+v, previous job: %+v", report, jobs[1])
	}
	assertExpired(t, jobs[1].Path)
	t.Logf("scheduled retention: %+v", report)
}
