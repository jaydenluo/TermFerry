package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestDialRetriesEarlyHandshakeClosure(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) != "test-password" {
				return nil, errors.New("invalid test password")
			}
			return nil, nil
		},
	}
	config.AddHostKey(signer)

	for _, tc := range []struct {
		name      string
		dropFirst bool
		fail      error
		attempts  int32
	}{
		{name: "recovers after EOF", dropFirst: true, attempts: 2},
		{name: "authentication failure returns immediately", fail: ErrAuthFailed, attempts: 1},
		{name: "host key mismatch returns immediately", fail: ErrHostKeyMismatch, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			var count atomic.Int32
			go func() {
				for {
					raw, err := listener.Accept()
					if err != nil {
						return
					}
					if count.Add(1) == 1 && tc.dropFirst {
						_ = raw.Close()
						continue
					}
					go func() {
						defer raw.Close()
						conn, channels, requests, err := ssh.NewServerConn(raw, config)
						if err != nil {
							return
						}
						defer conn.Close()
						go ssh.DiscardRequests(requests)
						for channel := range channels {
							_ = channel.Reject(ssh.Prohibited, "test server")
						}
					}()
				}
			}()
			target := Target{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "test", Password: "test-password"}
			opts := Options{Timeout: 3 * time.Second, ExpectedHostKey: Fingerprint(signer.PublicKey()), RetryEarlyHandshake: true}
			if tc.fail == ErrAuthFailed {
				target.Password = "wrong-password"
			}
			if tc.fail == ErrHostKeyMismatch {
				opts.ExpectedHostKey = "different-key"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var steps []string
			opts.Progress = func(stage string) { steps = append(steps, stage) }
			client, fingerprint, err := DialContext(ctx, target, opts)
			expected := []string{"network", "handshake", "hostkey"}
			if tc.fail != ErrHostKeyMismatch {
				expected = append(expected, "auth")
			}
			if tc.dropFirst {
				expected = append([]string{"network", "handshake"}, expected...)
			}
			if !slices.Equal(steps, expected) {
				t.Errorf("connection steps %v, want %v", steps, expected)
			}
			if client != nil {
				defer client.Close()
			}
			if !errors.Is(err, tc.fail) || count.Load() != tc.attempts {
				t.Fatalf("dial error = %v, attempts = %d", err, count.Load())
			}
			if tc.fail == nil && (client == nil || fingerprint != opts.ExpectedHostKey) {
				t.Fatalf("connection or verified fingerprint missing: %q", fingerprint)
			}
		})
	}
}

func TestDialContextCancelsPendingHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		cancel()
		_, _ = io.Copy(io.Discard, raw)
	}()
	target := Target{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "test"}
	client, _, err := DialContext(ctx, target, Options{Timeout: 5 * time.Second, RetryEarlyHandshake: true})
	if client != nil {
		client.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
