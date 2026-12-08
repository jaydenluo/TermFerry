package e2e

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/model"
	"termferry/internal/service"
)

// TestSavedServerRoute uses an OpenSSH jump host and a target reachable from that jump.
// The target fixture must enable keyboard-interactive authentication.
func TestSavedServerRoute(t *testing.T) {
	jumpAddress := os.Getenv("TERMFERRY_TEST_JUMP")
	targetHost := os.Getenv("TERMFERRY_TEST_TARGET")
	if jumpAddress == "" || targetHost == "" {
		t.Skip("未设置 TERMFERRY_TEST_JUMP 和 TERMFERRY_TEST_TARGET")
	}
	jumpHost, port, err := net.SplitHostPort(jumpAddress)
	if err != nil {
		t.Fatal(err)
	}
	jumpPort, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	requested := make(chan string, 4)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != jumpAddress {
			http.Error(w, "unexpected tunnel destination", http.StatusForbidden)
			return
		}
		requested <- r.Host
		upstream, err := net.DialTimeout("tcp", jumpAddress, time.Second)
		if err != nil {
			http.Error(w, "jump unavailable", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
			return
		}
		go func() {
			_, _ = io.Copy(upstream, rw)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
	}))
	defer proxy.Close()

	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	jump, err := svc.AddServer(service.ServerInput{
		Alias: "jump", Host: jumpHost, Port: jumpPort, User: "root",
		Connection: &model.ConnectionSettings{AuthMode: "ask"},
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := svc.AddServer(service.ServerInput{Alias: "target", Host: targetHost, Port: 22, User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	heartbeat := 50
	cfg := &model.ConnectionSettings{
		AuthMode: "interactive", JumpIDs: []string{jump.ID}, ProxyURL: proxy.URL,
		DefaultPath: "/tmp", StartupScript: "printf 'started:%s\\n' \"$PWD\"",
		TimeoutMS: 5000, HeartbeatMS: &heartbeat,
	}
	input := service.ServerInput{ID: target.ID, Alias: target.Alias, Host: target.Host, Port: target.Port, User: target.User, Connection: cfg}
	var hosts []string
	prompt := func(host, _ string, questions []string, _ []bool) ([]string, error) {
		if len(questions) == 0 {
			return nil, nil
		}
		if len(questions) != 1 {
			return nil, fmt.Errorf("unexpected questions: %v", questions)
		}
		hosts = append(hosts, host)
		return []string{"TestPass123!"}, nil
	}
	if err := svc.TestServerConnection(input, prompt); err != nil {
		t.Fatal(err)
	}
	original, err := svc.GetServer(target.ID)
	if err != nil || original.Connection.AuthMode != "" {
		t.Fatalf("test should leave the saved profile intact: %v", err)
	}
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	svc = reopened
	workspace, err := svc.OpenWorkspaceWithPrompt(target.ID, "", prompt)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.CloseWorkspace(workspace.WorkspaceID)
	if workspace.HomeDir != "/tmp" || workspace.AuthMethod != "交互认证" || len(hosts) != 4 {
		t.Fatalf("workspace or prompts: %+v, %v", workspace, hosts)
	}
	for index, host := range hosts {
		if !strings.HasPrefix(host, []string{"jump · ", "target · "}[index%2]) {
			t.Fatalf("unexpected prompt host: %s", host)
		}
	}
	if len(requested) != 2 {
		t.Fatalf("proxy expected 2 tunnels to jump host, got %d", len(requested))
	}

	id, err := svc.StartTerminal(workspace.WorkspaceID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	stream, ok := svc.GetTerminalStream(id)
	if !ok {
		t.Fatal("terminal stream unavailable")
	}
	// Send exit before reading to ensure the stream closes after initial output.
	if _, err := stream.Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(stream)
	if err != nil || !strings.Contains(string(out), "started:/tmp") {
		t.Fatalf("startup output: %q, %v", out, err)
	}
}
