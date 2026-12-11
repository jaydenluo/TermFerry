package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

func TestProbeServerLatency(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	open, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	go func() {
		conn, err := open.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Simulate a proxy accepting TCP immediately while the server replies later.
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(conn, "test banner\r\nSSH-2.0-TestSSH\r\n")
	}()
	closed, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	_ = closed.Close()

	reachable, err := svc.AddServer(ServerInput{Alias: "reachable", Host: "127.0.0.1", Port: open.Addr().(*net.TCPAddr).Port, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	unreachable, err := svc.AddServer(ServerInput{Alias: "unreachable", Host: "127.0.0.1", Port: closedPort, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	results, err := svc.ProbeServerLatency([]string{reachable.ID, unreachable.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].ServerID != reachable.ID || results[0].Error != "" ||
		results[1].ServerID != unreachable.ID || results[1].Error == "" {
		t.Fatalf("unexpected probe results: %+v", results)
	}
	if results[0].Millis < 90 {
		t.Fatalf("probe measured only TCP establishment: %+v", results[0])
	}
}

func TestProbeServerLatencyRejectsNonSSH(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
	}()
	server, err := svc.AddServer(ServerInput{Alias: "nonssh", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	results, err := svc.ProbeServerLatency([]string{server.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("accepted non SSH service: %+v", results)
	}
}

func TestProbeServerLatencyThroughProxyAndJump(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.vault = make(proxyTestVault)

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(metadata ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if metadata.User() != "jump" || string(password) != "jump-secret" {
				return nil, fmt.Errorf("unexpected jump credentials")
			}
			return nil, nil
		},
	}
	config.AddHostKey(signer)
	targetConfig := &ssh.ServerConfig{
		PasswordCallback: func(metadata ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if metadata.User() != "any" || string(password) != "target-secret" {
				return nil, fmt.Errorf("unexpected target credentials")
			}
			return nil, nil
		},
	}
	targetConfig.AddHostKey(signer)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "jump.invalid:22" ||
			r.Header.Get("Proxy-Authorization") != "Basic cHJveHk6c2VjcmV0" {
			http.Error(w, "unexpected proxy request", http.StatusForbidden)
			return
		}
		raw, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
			return
		}
		conn, channels, requests, err := ssh.NewServerConn(raw, config)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(requests)
		for channel := range channels {
			var destination struct {
				Host       string
				Port       uint32
				OriginHost string
				OriginPort uint32
			}
			if channel.ChannelType() != "direct-tcpip" || ssh.Unmarshal(channel.ExtraData(), &destination) != nil ||
				destination.Host != "target.invalid" || destination.Port != 22 {
				_ = channel.Reject(ssh.Prohibited, "unexpected target")
				continue
			}
			tunnel, requests, err := channel.Accept()
			if err != nil {
				return
			}
			defer tunnel.Close()
			go ssh.DiscardRequests(requests)
			time.Sleep(100 * time.Millisecond)
			client, server := net.Pipe()
			defer client.Close()
			go func() {
				defer server.Close()
				_ = server.SetDeadline(time.Now().Add(3 * time.Second))
				sshConn, channels, requests, err := ssh.NewServerConn(server, targetConfig)
				if err != nil {
					return
				}
				defer sshConn.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "test server")
				}
			}()
			go func() {
				defer client.Close()
				_, _ = io.Copy(client, tunnel)
			}()
			_, _ = io.Copy(tunnel, client)
			return
		}
	}))
	defer proxy.Close()

	jump, err := svc.AddServer(ServerInput{Alias: "jump", Host: "jump.invalid", Port: 22, User: "jump",
		Password: "jump-secret", RememberPassword: true,
		Connection: &model.ConnectionSettings{AuthMode: "password"}})
	if err != nil {
		t.Fatal(err)
	}
	jump.HostKeyFingerprint = sshx.Fingerprint(signer.PublicKey())
	if err := svc.servers.UpdateStatus(jump); err != nil {
		t.Fatal(err)
	}
	target, err := svc.AddServer(ServerInput{Alias: "target", Host: "target.invalid", Port: 22, User: "any",
		Connection: &model.ConnectionSettings{AuthMode: "ask", JumpIDs: []string{jump.ID},
			ProxyURL: strings.Replace(proxy.URL, "http://", "http://proxy:secret@", 1)}})
	if err != nil {
		t.Fatal(err)
	}
	results, err := svc.ProbeServerLatency([]string{target.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Error != "" || results[0].Millis < 90 {
		t.Fatalf("expected probe through authenticated proxy and jump to the target banner: %+v", results)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	timings, err := svc.TestServerConnectionContext(ctx, ServerInput{
		ID: target.ID, Alias: target.Alias, Host: target.Host, Port: target.Port, User: target.User,
		Password: "target-secret",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(timings.Stages) != 3 || timings.Stages[0].Stage != "proxy" ||
		timings.Stages[0].Address != strings.TrimPrefix(proxy.URL, "http://") ||
		timings.Stages[1].Stage != "jump" || timings.Stages[1].Hop != 1 || timings.Stages[1].Address != "jump.invalid:22" ||
		timings.Stages[2].Stage != "target" || timings.Stages[2].Millis < 90 ||
		timings.TotalMillis < timings.Stages[2].Millis {
		t.Fatalf("unexpected connection test timings: %+v", timings)
	}
}
