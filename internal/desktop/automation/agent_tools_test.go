package automation

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
)

func TestAppToolEntriesUseConnectedWorkspaceAndRevokeOnDisconnect(t *testing.T) {
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	port, fingerprint, disconnect := startToolSSHFixture(t)
	sshx.SetHostKeyVerifier(func(_ string, actual string) error {
		if actual != fingerprint {
			return errors.New("wrong fixture fingerprint")
		}
		return nil
	})
	defer sshx.SetHostKeyVerifier(nil)

	app := New(svc, t.Context, nil)
	server, err := svc.AddServer(service.ServerInput{
		Alias: "isolated fixture", Host: "127.0.0.1", Port: port, User: "fixture",
		Connection: &model.ConnectionSettings{AuthMode: "password"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := svc.OpenWorkspaceSession(server.ID, "test-password")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.CloseWorkspace(ws.WorkspaceID)
	files, err := svc.ListRemoteDir(ws.WorkspaceID, ws.HomeDir)
	if err != nil || len(files) != 1 || files[0].Name != "fixture.txt" {
		t.Fatalf("read-only SFTP fixture: %+v, %v", files, err)
	}
	spec := service.ToolResourceSpec{
		WorkspaceID: ws.WorkspaceID, ServerID: server.ID, Account: "fixture",
		Kind: service.ToolWorkspaceResource, ResourceID: ws.WorkspaceID,
	}

	type authorizedEntry struct {
		session *service.ToolSession
		request service.ToolRequest
	}
	var entries []authorizedEntry
	for _, open := range []func(string) (*service.ToolSession, error){app.openAgentToolSession, app.openMCPToolSession} {
		session, err := open("fixture-client")
		if err != nil {
			t.Fatal(err)
		}
		if visible, err := session.ListResources(); len(visible) != 0 || err != nil {
			t.Fatalf("connected workspace visible without a grant: %+v, %v", visible, err)
		}
		handle, err := svc.GrantToolResource(session, spec, service.ToolRule{ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		request := service.ToolRequest{Name: "workspace.info", Resource: handle, Arguments: json.RawMessage("{}")}
		forged := request
		forged.Arguments = json.RawMessage(`{"account":"other","mode":"autonomous"}`)
		if _, err := session.Start(t.Context(), forged); !errors.Is(err, service.ErrToolArguments) {
			t.Fatalf("invocation with forged arguments: %v", err)
		}
		call, err := session.Start(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		if result := <-call.Done; result.Status != service.ToolSucceeded || result.Source.ServerID != server.ID || result.Source.Account != "fixture" {
			t.Fatalf("unexpected result from connected workspace: %+v", result)
		}
		if !svc.RevokeToolResource(session, handle) {
			t.Fatal("explicit revocation failed")
		}
		if _, err := session.Start(t.Context(), request); !errors.Is(err, service.ErrToolDenied) {
			t.Fatalf("invocation after explicit revocation: %v", err)
		}
		request.Resource, err = svc.GrantToolResource(session, spec, service.ToolRule{ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, authorizedEntry{session, request})
	}
	for i, entry := range entries {
		if _, err := entry.session.Start(t.Context(), entries[1-i].request); !errors.Is(err, service.ErrToolDenied) {
			t.Fatalf("invocation with another entry's handle: %v", err)
		}
	}

	disconnect()
	deadline := time.Now().Add(3 * time.Second)
	for _, entry := range entries {
		for {
			visible, err := entry.session.ListResources()
			if err != nil {
				t.Fatal(err)
			}
			if len(visible) == 0 {
				break
			}
			if !time.Now().Before(deadline) {
				t.Fatal("disconnected workspace still visible")
			}
			time.Sleep(time.Millisecond)
		}
		if _, err := entry.session.Start(t.Context(), entry.request); !errors.Is(err, service.ErrToolDenied) {
			t.Fatalf("invocation after SSH disconnect: %v", err)
		}
	}
}

func startToolSSHFixture(t *testing.T) (int, string, func()) {
	return startToolSSHFixtureWithExec(t, "test-password", nil)
}

func startToolSSHFixtureWithExec(t *testing.T, passwordValue string, run func(string, ssh.Channel, string) uint32) (int, string, func()) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	server := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if conn.User() != "fixture" || string(password) != passwordValue {
				return nil, fmt.Errorf("unexpected SSH fixture credentials")
			}
			return nil, nil
		},
	}
	server.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "fixture.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		accepted <- raw
		defer raw.Close()
		conn, channels, requests, err := ssh.NewServerConn(raw, server)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			if incoming.ChannelType() != "session" {
				_ = incoming.Reject(ssh.UnknownChannelType, "test fixture only serves SFTP")
				continue
			}
			channel, requests, err := incoming.Accept()
			if err != nil {
				return
			}
			go func() {
				defer channel.Close()
				for request := range requests {
					if request.Type == "exec" && run != nil {
						var execRequest struct{ Command string }
						if ssh.Unmarshal(request.Payload, &execRequest) != nil {
							_ = request.Reply(false, nil)
							return
						}
						_ = request.Reply(true, nil)
						code := run(workdir, channel, execRequest.Command)
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
						return
					}
					var subsystem struct{ Name string }
					isSFTP := request.Type == "subsystem" && ssh.Unmarshal(request.Payload, &subsystem) == nil && subsystem.Name == "sftp"
					_ = request.Reply(isSFTP, nil)
					if isSFTP {
						files, err := sftp.NewServer(channel, sftp.ReadOnly(), sftp.WithServerWorkingDirectory(workdir))
						if err == nil {
							_ = files.Serve()
							_ = files.Close()
						}
						break
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, sshx.Fingerprint(signer.PublicKey()), func() { _ = (<-accepted).Close() }
}
