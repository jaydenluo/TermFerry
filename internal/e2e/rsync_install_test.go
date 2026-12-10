package e2e

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"termferry/internal/filesync"
	"termferry/internal/model"
	"termferry/internal/service"
)

// Run against a disposable OpenSSH host with rsync absent and a non-sudo user tf-rsync.
func TestRsyncDependencyInstallation(t *testing.T) {
	address := os.Getenv("TERMFERRY_TEST_RSYNC_SSH")
	if address == "" {
		t.Skip("requires a disposable rsync installation test host")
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
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	prompt := func(_, _ string, _ []string, _ []bool) ([]string, error) { return []string{"TestPass123!"}, nil }
	add := func(user string) string {
		t.Helper()
		server, err := svc.AddServer(service.ServerInput{Alias: user, Host: host, Port: port, User: user, Connection: &model.ConnectionSettings{AuthMode: "ask"}})
		if err != nil {
			t.Fatal(err)
		}
		return server.ID
	}
	restricted := add("tf-rsync")
	task := filesync.Task{Transport: "direct", Left: filesync.Endpoint{ServerID: restricted}, Right: filesync.Endpoint{ServerID: restricted}}
	missing, err := svc.CheckFileSyncRsync(ctx, task, prompt)
	if err != nil || len(missing) != 1 || !missing[0].CanInstall || !strings.Contains(missing[0].System, "Ubuntu") {
		t.Fatalf("missing = %+v, %v", missing, err)
	}
	failed, err := svc.InstallFileSyncRsync(ctx, restricted, prompt)
	if err != nil || failed.Ready || failed.Error == "" || !strings.Contains(failed.Command, "apt-get") {
		t.Fatalf("failure help = %+v, %v", failed, err)
	}
	root := add("root")
	installed, err := svc.InstallFileSyncRsync(ctx, root, prompt)
	if err != nil || !installed.Ready {
		t.Fatalf("installation = %+v, %v", installed, err)
	}
	missing, err = svc.CheckFileSyncRsync(ctx, task, prompt)
	if err != nil || len(missing) != 0 {
		t.Fatalf("after installation = %+v, %v", missing, err)
	}
}
