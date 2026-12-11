package e2e

import (
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/model"
	"termferry/internal/service"
	"termferry/internal/sshx"
)

func TestLinuxServerUsers(t *testing.T) {
	address := os.Getenv("TERMFERRY_TEST_USERS_SSH")
	if address == "" {
		t.Skip("需要独立的 Linux OpenSSH 测试容器")
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	server, err := svc.AddServer(service.ServerInput{Alias: "test", Host: host, Port: port, User: "root",
		Connection: &model.ConnectionSettings{AuthMode: "ask"}})
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.CreateKey(service.CreateKeyInput{Name: "test-user-key", Algorithm: string(model.AlgoED25519)})
	if err != nil {
		t.Fatal(err)
	}
	in := service.ServerUserInput{ServerID: server.ID, Username: fmt.Sprintf("tf_user_%x", time.Now().UnixNano()), KeyID: key.ID, Role: "standard", DisableForwarding: true}
	prompt := func(_, _ string, _ []string, _ []bool) ([]string, error) { return []string{"TestPass123!"}, nil }
	run := func(action string) []string {
		t.Helper()
		in.Action = action
		fingerprints, err := svc.ApplyServerUser(in, prompt)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return fingerprints
	}
	run("create")
	run("verify")
	if got := run("inspect"); len(got) != 1 || got[0] != key.Fingerprint {
		t.Fatalf("unexpected remote keys: %v", got)
	}
	run("default")
	metrics, err := svc.GetServerMonitors([]string{server.ID, "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != 2 || metrics[0].Sample == nil || metrics[0].Sample.MemoryTotal == 0 || len(metrics[0].Sample.CPUs) == 0 || metrics[1].Error == "" {
		t.Fatalf("unexpected server monitor results: %+v", metrics)
	}
	ws, err := svc.OpenWorkspaceWithPrompt(server.ID, "", prompt)
	if err != nil {
		t.Fatal(err)
	}
	if ws.User != in.Username {
		t.Fatalf("unexpected default login: %s", ws.User)
	}
	_ = svc.CloseWorkspace(ws.WorkspaceID)
	if err := svc.ClearDefaultServerUser(server.ID); err != nil {
		t.Fatal(err)
	}
	run("revoke")
	if got := run("inspect"); len(got) != 0 {
		t.Fatalf("key was not revoked: %v", got)
	}
	manager, err := sshx.Connect(sshx.Target{Host: host, Port: port, User: "root", Password: "TestPass123!", Timeout: 5 * time.Second},
		sshx.Options{AuthMethod: sshx.AuthPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	// Simulate a key installed outside TermFerry with its own options and comment.
	authorization := "no-port-forwarding " + strings.Join(strings.Fields(key.PublicKey)[:2], " ") + " installed by admin"
	writeExisting := func() {
		t.Helper()
		command := fmt.Sprintf("printf '%%s\\n' '%s' >> /home/%s/.ssh/authorized_keys", authorization, in.Username)
		if out, code, err := manager.RunExit(command); err != nil || code != 0 {
			t.Fatalf("write existing authorization: %s, %v", out, err)
		}
	}
	writeExisting()
	run("revoke-existing")
	if got := run("inspect"); len(got) != 0 {
		t.Fatalf("external key was not revoked: %v", got)
	}
	writeExisting()
	run("verify-existing")
	run("default-existing")
	registered, err := svc.ListServerUsers(server.ID)
	if err != nil || len(registered) != 1 || registered[0].DefaultKeyID != key.ID ||
		len(registered[0].Keys) != 1 || !registered[0].Keys[0].Verified || registered[0].Keys[0].Options != "no-port-forwarding" {
		t.Fatalf("unexpected external key registration: %+v, %v", registered, err)
	}
	if err := svc.ClearDefaultServerUser(server.ID); err != nil {
		t.Fatal(err)
	}
	run("revoke")
	if got := run("inspect"); len(got) != 0 {
		t.Fatalf("registered external key was not revoked: %v", got)
	}
	in.Username = fmt.Sprintf("tf_admin_%x", time.Now().UnixNano())
	in.Role = "admin"
	run("create")
	run("verify")
	admin, err := svc.OpenWorkspaceForUser(server.ID, "", in.Username, key.ID, prompt)
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.RunRemoteCommand(admin.WorkspaceID, "id -nG")
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Fields(out)
	expectedGroup := os.Getenv("TERMFERRY_TEST_ADMIN_GROUP")
	if expectedGroup == "" {
		expectedGroup = "sudo"
	}
	if !slices.Contains(groups, expectedGroup) {
		t.Fatalf("expected %s membership: %s", expectedGroup, out)
	}
	_ = svc.CloseWorkspace(admin.WorkspaceID)
	in.Username = "root"
	run("adopt")
	run("bind")
	users, err := svc.ListServerUsers(server.ID)
	if err != nil || len(users) != 3 {
		t.Fatalf("managed users = %v, error = %v", users, err)
	}
	root := slices.IndexFunc(users, func(user service.ServerUser) bool { return user.Username == "root" })
	if root < 0 || users[root].Role != "existing" || len(users[root].Keys) != 1 || users[root].Keys[0].KeyID != key.ID {
		t.Fatalf("unexpected binding for existing account: %v", users)
	}

	target := sshx.Target{Host: host, Port: port, User: "root", Password: "TestPass123!", Timeout: 5 * time.Second}
	for _, enabled := range []bool{false, true} {
		result, err := svc.SetServerPasswordLogin(server.ID, enabled, prompt)
		if err != nil || !result.Success {
			t.Fatalf("set password login to %v: result = %v, error = %v", enabled, result, err)
		}
		passwordConn, err := sshx.Connect(target, sshx.Options{AuthMethod: sshx.AuthPassword})
		if passwordConn != nil {
			_ = passwordConn.Close()
		}
		if (err == nil) != enabled {
			t.Fatalf("password connection with enabled = %v: %v", enabled, err)
		}
		run("verify")
	}
}
