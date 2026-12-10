package filesync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// loopbackRsyncHost 运行本机 rsync，通过独立的 SSH 监听器模拟主机。
func loopbackRsyncHost(t *testing.T, bin, directory string, passwordOnly ...bool) RsyncEndpoint {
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
	var authentication []ssh.AuthMethod
	if len(passwordOnly) > 0 && passwordOnly[0] {
		config.NoClientAuth = false
		config.PasswordCallback = func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) != "app-only-password" {
				return nil, fmt.Errorf("invalid password")
			}
			return nil, nil
		}
		authentication = []ssh.AuthMethod{ssh.Password("app-only-password")}
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go serveRsyncTestConnection(client, config, bin)
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	client, err := ssh.Dial("tcp4", address.String(), &ssh.ClientConfig{
		User: "termferry", Auth: authentication, HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return RsyncEndpoint{Root: directory, Host: address.IP.String(), User: "termferry",
		Port: address.Port, PublicKey: signer.PublicKey(), Conn: client}
}

func serveRsyncTestConnection(client net.Conn, config *ssh.ServerConfig, bin string) {
	defer client.Close()
	conn, channels, requests, err := ssh.NewServerConn(client, config)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	for channel := range channels {
		if channel.ChannelType() != "session" {
			_ = channel.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		stream, requests, err := channel.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer stream.Close()
			for request := range requests {
				var payload struct{ Command string }
				if request.Type != "exec" || ssh.Unmarshal(request.Payload, &payload) != nil {
					_ = request.Reply(false, nil)
					continue
				}
				_ = request.Reply(true, nil)
				command := exec.Command("/bin/sh", "-c", payload.Command)
				command.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+":"+os.Getenv("PATH"))
				input, writer, err := os.Pipe()
				if err != nil {
					return
				}
				defer input.Close()
				go func() {
					defer writer.Close()
					_, _ = io.Copy(writer, stream)
				}()
				command.Stdin, command.Stdout, command.Stderr = input, stream, stream.Stderr()
				var status uint32
				if err := command.Run(); err != nil && (command.ProcessState == nil || !command.ProcessState.Success()) {
					status = 1
				}
				_ = stream.CloseWrite()
				_, _ = stream.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
				return
			}
		}()
	}
}

func TestRsyncStagedTransfers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote test fixture uses a POSIX shell")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bin, err := findRsync(ctx)
	if err != nil {
		t.Skip(err)
	}
	sourceDir, targetDir := t.TempDir(), t.TempDir()
	sourceHost := loopbackRsyncHost(t, bin, sourceDir)
	targetHost := loopbackRsyncHost(t, bin, targetDir)
	const file = "report ' [new].txt"
	content := bytes.Repeat([]byte("a sync report\n"), 512*1024)

	cases := []struct {
		name           string
		source, target RsyncEndpoint
		direct         bool
	}{
		{"local", RsyncEndpoint{Root: sourceDir}, RsyncEndpoint{Root: targetDir}, false},
		{"upload", RsyncEndpoint{Root: sourceDir}, targetHost, false},
		{"download", sourceHost, RsyncEndpoint{Root: targetDir}, false},
		{"direct", sourceHost, targetHost, true},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stage := "staged-" + strconv.Itoa(index)
			if err := os.Mkdir(filepath.Join(targetDir, stage), 0700); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{sourceDir, targetDir} {
				if err := os.WriteFile(filepath.Join(dir, file), content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			changed := bytes.Clone(content)
			copy(changed[len(changed)/2:], []byte("changes"))
			if err := os.WriteFile(filepath.Join(sourceDir, file), changed, 0600); err != nil {
				t.Fatal(err)
			}
			// Local rsync must use the authenticated connection even when the
			// original host is unreachable to a separate OpenSSH process.
			if !tc.direct {
				if tc.source.Conn != nil {
					tc.source.Host = "authenticated-only.invalid"
				}
				if tc.target.Conn != nil {
					tc.target.Host = "authenticated-only.invalid"
				}
			}
			transfer, cleanup, err := NewRsyncTransfer(ctx, tc.source, tc.target, tc.direct)
			defer cleanup()
			if err != nil {
				t.Fatal(err)
			}
			if err := transfer(ctx, file, stage+"/"+file, true); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(targetDir, stage, file))
			if err != nil || !bytes.Equal(data, changed) {
				t.Fatalf("staged copy mismatch (%d bytes): %v", len(data), err)
			}
			original, err := os.ReadFile(filepath.Join(targetDir, file))
			if err != nil || !bytes.Equal(original, content) {
				t.Fatalf("existing file changed: %v", err)
			}
		})
	}

	// 用同一组生产参数核实确实使用了旧文件的数据块。
	statDir := filepath.Join(targetDir, "delta stats")
	if err := os.Mkdir(statDir, 0700); err != nil {
		t.Fatal(err)
	}
	args := rsyncArgs(filepath.Join(sourceDir, file), statDir+"/", targetDir, true, false)
	output, err := exec.CommandContext(ctx, bin, append([]string{"--stats"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(output))
	}
	for _, line := range strings.Split(string(output), "\n") {
		if _, raw, ok := strings.Cut(line, "Matched data: "); ok {
			var matched int
			if _, err := fmt.Sscanf(strings.ReplaceAll(raw, ",", ""), "%d", &matched); err == nil && matched > len(content)/2 {
				t.Logf("reused %d of %d bytes", matched, len(content))
				return
			}
		}
	}
	t.Fatalf("delta transfer did not reuse most data: %s", output)
}

func TestRsyncUsesApplicationPasswordSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture requires POSIX shell")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bin, err := findRsync(ctx)
	if err != nil {
		t.Skip(err)
	}
	source, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "password-only.txt"), []byte("authenticated session"), 0600); err != nil {
		t.Fatal(err)
	}
	remote := loopbackRsyncHost(t, bin, target, true)
	// This host has no anonymous/key authentication. The password exists only in
	// the app's established ssh.Client and cannot be used by a separate OpenSSH.
	transfer, cleanup, err := NewRsyncTransfer(ctx, RsyncEndpoint{Root: source}, remote, false)
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	if err := transfer(ctx, "password-only.txt", "password-only.txt", false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(target, "password-only.txt"))
	if err != nil || string(got) != "authenticated session" {
		t.Fatalf("content = %q, %v", got, err)
	}
}
