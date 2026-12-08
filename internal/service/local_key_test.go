package service

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

func TestServerLocalPrivateKey(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyFile, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "local key")
	if err := os.WriteFile(path, pem.EncodeToMemory(keyFile), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sshx.ValidatePrivateKeyFile(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pub", ssh.MarshalAuthorizedKey(signer.PublicKey()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sshx.ValidatePrivateKeyFile(path + ".pub"); err == nil {
		t.Fatal("accepted a public key file")
	}

	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
			return nil, fmt.Errorf("unexpected client key")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	checkHandshake := func(input ServerInput) {
		t.Helper()
		result := make(chan error, 1)
		go func() {
			raw, err := listener.Accept()
			if err != nil {
				result <- err
				return
			}
			defer raw.Close()
			_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
			conn, _, _, err := ssh.NewServerConn(raw, config)
			if err == nil {
				defer conn.Close()
			}
			result <- err
		}()
		if err := svc.TestServerConnection(input, nil); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}

	input := ServerInput{
		Alias: "local-key", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "test",
		Connection: &model.ConnectionSettings{AuthMode: "key", PrivateKeyPath: path, TimeoutMS: 5000},
	}
	checkHandshake(input)
	saved, err := svc.AddServer(input)
	if err != nil {
		t.Fatal(err)
	}
	// 只传服务器 ID 和基本地址，确认测试读取已保存的私钥路径。
	input.ID, input.Connection = saved.ID, nil
	checkHandshake(input)

	input.Connection = &model.ConnectionSettings{AuthMode: "key", TimeoutMS: 5000}
	input.PrivateKeyText = string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	if err := svc.UpdateServer(input); err == nil {
		t.Fatal("accepted a pasted public key")
	}
	input.PrivateKeyText = string(pem.EncodeToMemory(keyFile))
	checkHandshake(input)
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	savedProfile, err := svc.GetServer(input.ID)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := savedProfile.Connection.PrivateKeyPath
	if filepath.Dir(keyPath) != svc.keyDir || savedProfile.Connection.KeyID != "" {
		t.Fatal("pasted key was not saved as a local file")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("pasted key file is accessible to other users: %v", info.Mode())
	}
	input.PrivateKeyText, input.Connection = "", nil
	checkHandshake(input)
}
