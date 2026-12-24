package service

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"termferry/internal/filesync"
	"termferry/internal/model"
	"termferry/internal/sshx"
)

func TestFileSyncSelectedUploadBackupRestoresAfterRestart(t *testing.T) {
	data, source, target := t.TempDir(), t.TempDir(), t.TempDir()
	put := func(root, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	assertRemote := func(name, want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", name, data, err, want)
		}
	}
	put(source, "app.conf", "local")
	put(source, "unselected.conf", "local-unselected")
	put(target, "app.conf", "remote")
	put(target, "unselected.conf", "remote-unselected")
	port, hostKey := fileSyncSFTPFixture(t)
	svc, err := New(data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	server, err := svc.AddServer(ServerInput{
		Alias: "sync fixture", Host: "127.0.0.1", User: "fixture", Port: port,
		Connection: &model.ConnectionSettings{AuthMode: "ask"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.HostKeyFingerprint = hostKey
	if err := svc.servers.UpdateStatus(server); err != nil {
		t.Fatal(err)
	}
	task, err := svc.SaveFileSyncTask(filesync.Task{
		Left: filesync.Endpoint{Path: source}, Right: filesync.Endpoint{ServerID: server.ID, Path: filepath.ToSlash(target)},
		Direction: "right", Policy: "update", BackupBeforeOverwrite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(_, _ string, _ []string, _ []bool) ([]string, error) { return []string{"fixture"}, nil }
	started, err := svc.StartFileSyncFiles(task, []string{"app.conf"}, prompt)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		progress := svc.FileSyncProgress()
		if progress.State != "running" || time.Now().After(deadline) {
			if progress.State != "success" || progress.Completed != 1 || progress.UploadFiles != 1 {
				t.Fatalf("progress = %+v", progress)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertRemote("app.conf", "local")
	assertRemote("unselected.conf", "remote-unselected")
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(data)
	if err != nil {
		t.Fatal(err)
	}
	svc = reopened
	backups, err := svc.ListFileSyncBackups(task.ID)
	if err != nil || len(backups) != 1 || backups[0].RunID != started.ID || backups[0].Path != "app.conf" {
		t.Fatalf("backup history = %+v, %v", backups, err)
	}
	if err := svc.RestoreFileSyncBackup(task, backups[0].ID, prompt); err != nil {
		t.Fatal(err)
	}
	assertRemote("app.conf", "remote")
	assertRemote("unselected.conf", "remote-unselected")
}

func fileSyncSFTPFixture(t *testing.T) (int, string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var clients sync.WaitGroup
		defer clients.Wait()
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			clients.Go(func() {
				defer raw.Close()
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					clients.Go(func() { serveFileSyncSFTP(channel) })
				}
			})
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return listener.Addr().(*net.TCPAddr).Port, sshx.Fingerprint(signer.PublicKey())
}

func serveFileSyncSFTP(incoming ssh.NewChannel) {
	if incoming.ChannelType() != "session" {
		_ = incoming.Reject(ssh.UnknownChannelType, "SFTP fixture")
		return
	}
	channel, requests, err := incoming.Accept()
	if err != nil {
		return
	}
	defer channel.Close()
	for request := range requests {
		var subsystem struct{ Name string }
		if request.Type != "subsystem" || ssh.Unmarshal(request.Payload, &subsystem) != nil || subsystem.Name != "sftp" {
			_ = request.Reply(false, nil)
			continue
		}
		_ = request.Reply(true, nil)
		server, err := sftp.NewServer(channel)
		if err == nil {
			defer server.Close()
			_ = server.Serve()
		}
		return
	}
}
