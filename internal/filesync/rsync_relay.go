package filesync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// rsyncRelay lets OpenSSH reach only rsync sessions on an already authenticated
// SSH connection. Its temporary key is never sent to the remote host.
func rsyncRelay(ctx context.Context, remote RsyncEndpoint) (RsyncEndpoint, string, func(), error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return remote, "", nil, err
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return remote, "", nil, err
	}
	directory, err := os.MkdirTemp("", "termferry-rsync-*")
	if err != nil {
		return remote, "", nil, err
	}
	remove := func() { _ = os.RemoveAll(directory) }
	key, err := ssh.MarshalPrivateKey(private, "termferry temporary rsync relay")
	if err != nil {
		remove()
		return remote, "", nil, err
	}
	identity := filepath.Join(directory, "identity")
	if err = os.WriteFile(identity, pem.EncodeToMemory(key), 0600); err != nil {
		remove()
		return remote, "", nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		remove()
		return remote, "", nil, err
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	var mu sync.Mutex
	clients := map[net.Conn]bool{}
	closed := false
	cleanup := func() {
		mu.Lock()
		closed = true
		_ = listener.Close()
		for client := range clients {
			_ = client.Close()
		}
		mu.Unlock()
		remove()
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if closed {
				_ = client.Close()
				mu.Unlock()
				return
			}
			clients[client] = true
			mu.Unlock()
			go func() {
				defer func() { _ = client.Close(); mu.Lock(); delete(clients, client); mu.Unlock() }()
				_ = client.SetDeadline(time.Now().Add(10 * time.Second))
				conn, channels, requests, err := ssh.NewServerConn(client, config)
				if err != nil {
					return
				}
				_ = client.SetDeadline(time.Time{})
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "session" {
						_ = channel.Reject(ssh.Prohibited, "rsync sessions only")
						continue
					}
					stream, requests, err := channel.Accept()
					if err != nil {
						continue
					}
					go relayRsyncSession(ctx, remote.Conn, stream, requests)
				}
			}()
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	remote.Host, remote.Port, remote.PublicKey = "127.0.0.1", address.Port, signer.PublicKey()
	return remote, identity, cleanup, nil
}

func relayRsyncSession(ctx context.Context, remote *ssh.Client, stream ssh.Channel, requests <-chan *ssh.Request) {
	defer stream.Close()
	for request := range requests {
		var payload struct{ Command string }
		if request.Type != "exec" || ssh.Unmarshal(request.Payload, &payload) != nil || !strings.HasPrefix(payload.Command, "rsync --server ") {
			_ = request.Reply(false, nil)
			continue
		}
		session, err := remote.NewSession()
		if err != nil {
			_ = request.Reply(false, nil)
			return
		}
		defer session.Close()
		stop := context.AfterFunc(ctx, func() { _ = session.Close() })
		defer stop()
		input, err := session.StdinPipe()
		if err != nil {
			_ = request.Reply(false, nil)
			return
		}
		go func() { defer input.Close(); _, _ = io.Copy(input, stream) }()
		session.Stdout, session.Stderr = stream, stream.Stderr()
		_ = request.Reply(true, nil)
		var status uint32
		if err := session.Run(payload.Command); err != nil {
			status = 1
			if exit, ok := err.(*ssh.ExitError); ok {
				status = uint32(exit.ExitStatus())
			}
		}
		_ = stream.CloseWrite()
		_, _ = stream.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}
