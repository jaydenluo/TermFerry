package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func diagnosticFixture(t *testing.T, execute func(string, ssh.Channel) uint32) *ssh.Client {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		conn, channels, requests, err := ssh.NewServerConn(raw, cfg)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			channel, requests, err := incoming.Accept()
			if err != nil {
				return
			}
			go func() {
				defer channel.Close()
				for request := range requests {
					var body struct{ Command string }
					if request.Type != "exec" || ssh.Unmarshal(request.Payload, &body) != nil {
						_ = request.Reply(false, nil)
						continue
					}
					_ = request.Reply(true, nil)
					status := execute(body.Command, channel)
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					return
				}
			}()
		}
	}()
	client, err := ssh.Dial("tcp4", listener.Addr().String(), &ssh.ClientConfig{
		User: "alice", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func diagnosticSession(t *testing.T, s *Service, kind, workspaceID, resource string) (*ToolSession, string) {
	t.Helper()
	session, err := s.OpenAgentToolSession("fixture")
	if err != nil {
		t.Fatal(err)
	}
	return session, diagnosticGrant(t, s, session, kind, workspaceID, resource)
}

func diagnosticGrant(t *testing.T, s *Service, session *ToolSession, kind, workspaceID, resource string) string {
	t.Helper()
	return toolTestGrant(t, s, session, ToolResourceSpec{
		WorkspaceID: workspaceID, ServerID: s.workspaces[workspaceID].serverID, Account: "alice", Kind: kind, ResourceID: resource,
	}, ToolRule{ExpiresAt: time.Now().Add(20 * time.Second)})
}

func diagnosticCall(t *testing.T, session *ToolSession, name, resource string, args any) ToolCall {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	call, err := session.Start(t.Context(), ToolRequest{Name: name, Resource: resource, Arguments: raw})
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func diagnosticResultJSON(t *testing.T, result ToolResult, target any) {
	t.Helper()
	raw, err := json.Marshal(result.Content)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
}

func TestA03SSHConcurrentEvidence(t *testing.T) {
	s, _ := toolTestService(t)
	s.diagnosticSlots = make(chan struct{}, 4)
	if err := s.registerDiagnostics(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	from, until := now.Add(-2*time.Minute), now.Add(-time.Minute)
	at := from.Add(10 * time.Second)
	id := strings.Repeat("a", 64)
	var commands atomic.Int32
	s.workspaces["ws"].conn = diagnosticFixture(t, func(cmd string, ch ssh.Channel) uint32 {
		commands.Add(1)
		_, _ = fmt.Fprintf(ch, "\n%s\n", diagnosticMarker)
		switch {
		case strings.HasSuffix(cmd, "; true"):
		case strings.Contains(cmd, monitorCommand):
			_, _ = fmt.Fprintf(ch, "@@zone\nCST UTC+0800\n@@time\n%s\n@@load\n1.2 0.7 0.5\n@@cpu\ncpu 10 0 20 70\n@@memory\nMemTotal: 2048 kB\nMemFree: 1024 kB\n@@network\neth0: 123 0 0 0 0 0 0 0 456 0 0 0 0 0 0 0\n@@disk\n/dev/root ext4 1000 600 400 60%% /\n", now.Format(time.RFC3339))
		case strings.Contains(cmd, "docker ps -a --no-trunc"):
			_, _ = fmt.Fprintf(ch, "%s{\"id\":%q,\"state\":\"running\"}\n{\"id\":%q,\"state\":\"exited\"}\n", dockerListMarker, id, strings.Repeat("b", 64))
		case strings.Contains(cmd, "/collector history"):
			_, _ = fmt.Fprintf(ch, "%s[{\"id\":%q,\"time\":%d,\"cpu\":4},{\"id\":%q,\"time\":%d}]\n", collectorMarker, id, at.UnixMilli(), id, now.UnixMilli())
		case strings.Contains(cmd, "docker container inspect"):
			_, _ = fmt.Fprintf(ch, "{\"state\":\"running\",\"startedAt\":%q,\"restartCount\":3}\n", at.Format(time.RFC3339Nano))
		case strings.Contains(cmd, "docker logs"):
			if !strings.Contains(cmd, "--since '"+from.Format(time.RFC3339Nano)+"' --until '"+until.Format(time.RFC3339Nano)+"' -- "+id) {
				return 1
			}
			_, _ = fmt.Fprintln(ch, at.Format(time.RFC3339Nano), "kept")
			_, _ = io.WriteString(ch, strings.Repeat("x", 140<<10))
		default:
			return 2
		}
		return 0
	})
	offlineStarted := make(chan struct{})
	releaseOffline := make(chan struct{})
	defer close(releaseOffline)
	s.workspaces["other-ws"].transferTarget.User = "alice"
	s.workspaces["other-ws"].conn = diagnosticFixture(t, func(_ string, _ ssh.Channel) uint32 {
		close(offlineStarted)
		<-releaseOffline
		return 1
	})
	session, good := diagnosticSession(t, s, ToolWorkspaceResource, "ws", "ws")
	bad := diagnosticGrant(t, s, session, ToolWorkspaceResource, "other-ws", "other-ws")
	for _, request := range []ToolRequest{
		{Name: diagnosticHostTool, Resource: good, Arguments: json.RawMessage(`{"command":"unexpected"}`)},
		{Name: diagnosticHostTool, Resource: good, Arguments: json.RawMessage(`{"containerId":"untrusted;input"}`)},
		{Name: diagnosticHostTool, Resource: good, Arguments: json.RawMessage(`{"window":{"from":"unexpected"}}`)},
		{Name: diagnosticDiskTool, Resource: good, Arguments: json.RawMessage(`{}`)},
	} {
		_, err := session.Start(t.Context(), request)
		if !errors.Is(err, ErrToolArguments) && !errors.Is(err, ErrToolDenied) {
			t.Fatalf("unexpected authorization result %v", err)
		}
	}
	if n := commands.Load(); n != 0 {
		t.Fatalf("unauthorized calls opened %d SSH commands", n)
	}

	slow := diagnosticCall(t, session, diagnosticHostTool, bad, diagnosticArguments{})
	select {
	case <-offlineStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("unresponsive fixture did not start")
	}
	fast := diagnosticCall(t, session, diagnosticHostTool, good, diagnosticArguments{
		ContainerID: id, Limit: 1, Window: &diagnosticWindow{From: from, Until: until},
	})
	select {
	case result := <-fast.Done:
		if result.Status != ToolSucceeded || result.Source.ServerID != "server" || !result.Truncated {
			t.Fatalf("healthy host evidence: %+v", result)
		}
		var sections map[string]struct {
			diagnosticEvidence
			Data json.RawMessage `json:"data"`
		}
		diagnosticResultJSON(t, result, &sections)
		for _, name := range []string{"connection", "host", "containers", "container", "logs", "trend"} {
			section := sections[name]
			if section.Time.IsZero() || section.Zone == "" || section.Source == "" || section.Missing == nil || len(section.Data) == 0 {
				t.Fatalf("%s source or coverage missing: %+v", name, section)
			}
		}
		if sections["host"].Zone != "CST UTC+0800" || !sections["host"].Time.Equal(now) || !bytes.Contains(sections["host"].Data, []byte(`"received":123`)) ||
			!bytes.Contains(sections["host"].Data, []byte(`"memoryTotal":2097152`)) ||
			!bytes.Contains(sections["host"].Data, []byte(`"usedPercent":60`)) ||
			!bytes.Contains(sections["host"].Data, []byte(`"loadAverage":[1.2,0.7,0.5]`)) ||
			!bytes.Contains(sections["host"].Data, []byte(`"idle":70`)) {
			t.Fatalf("host metrics: %s", sections["host"].Data)
		}
		if !bytes.Contains(sections["containers"].Data, []byte(`"nextOffset":1`)) ||
			!bytes.Contains(sections["container"].Data, []byte(`"restartCount":3`)) ||
			!sections["logs"].Truncated || len(sections["logs"].Missing) == 0 ||
			!bytes.Contains(sections["logs"].Data, []byte("kept")) ||
			!bytes.Contains(sections["trend"].Data, []byte(fmt.Sprintf(`"time":%d`, at.UnixMilli()))) ||
			bytes.Contains(sections["trend"].Data, []byte(fmt.Sprintf(`"time":%d`, now.UnixMilli()))) {
			t.Fatalf("Docker evidence: %+v", sections)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("healthy diagnostics waited for the unresponsive host")
	}
	select {
	case result := <-slow.Done:
		if result.Status != ToolFailed || !errors.Is(result.Err, context.DeadlineExceeded) || result.Source.ServerID != "other" {
			t.Fatalf("unresponsive host: %+v", result)
		}
		var sections map[string]diagnosticEvidence
		diagnosticResultJSON(t, result, &sections)
		if len(sections["connection"].Missing) == 0 || len(sections["host"].Missing) == 0 || sections["host"].Data != nil {
			t.Fatalf("unexpected coverage for unresponsive host: %+v", sections)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("missing timeout result")
	}
}

func TestA03DiskScopeStopAndRanking(t *testing.T) {
	s, _ := toolTestService(t)
	s.diagnosticSlots = make(chan struct{}, 4)
	if err := s.registerDiagnostics(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "authorized ' directory")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(physical), "outside")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	if e := exec.Command("sh", "-c", diagnosticDiskCommand(link)).Run(); e == nil || e.(*exec.ExitError).ExitCode() != 43 {
		t.Fatalf("symlink directory was accepted: %v", e)
	}

	firstRecords, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	s.workspaces["ws"].conn = diagnosticFixture(t, func(cmd string, ch ssh.Channel) uint32 {
		if !strings.Contains(cmd, "root="+quoteUserCommand(physical)) ||
			!strings.Contains(cmd, "find -P . -xdev") ||
			!strings.Contains(cmd, "head -z -n 10001") {
			return 1
		}
		_, _ = fmt.Fprintf(ch, "\n%s\n1\t1\t8\t4096\td\t.\x00", diagnosticMarker)
		for i := 1; i <= 25; i++ {
			_, _ = fmt.Fprintf(ch, "1\t%d\t8\t%d\tf\t./file-%02d\x00", i+1, i*100, i)
		}
		// One extra hard link changes the name-based ranking without changing allocated bytes.
		_, _ = io.WriteString(ch, "1\t2\t8\t100\tf\t./second-name\x00")
		close(firstRecords)
		<-release
		return 0
	})
	session, handle := diagnosticSession(t, s, ToolDirectoryResource, "ws", physical)
	if _, err := session.Start(t.Context(), ToolRequest{Name: diagnosticDiskTool, Resource: handle, Arguments: json.RawMessage(`{"path":"/"}`)}); !errors.Is(err, ErrToolArguments) {
		t.Fatalf("directory override: %v", err)
	}
	call := diagnosticCall(t, session, diagnosticDiskTool, handle, struct{}{})
	select {
	case <-firstRecords:
	case <-time.After(2 * time.Second):
		t.Fatal("scan fixture did not respond")
	}
	// Wait for the records to become readable at the client before stopping.
	time.Sleep(30 * time.Millisecond)
	if !session.Cancel(call.ID) {
		t.Fatal("scan was not active")
	}
	result := <-call.Done
	if result.Status != ToolCanceled || !result.Truncated || result.Source.ResourceID != physical {
		t.Fatalf("stopped scan: %+v", result)
	}
	var evidence struct {
		diagnosticEvidence
		Data diagnosticDiskUsage `json:"data"`
	}
	diagnosticResultJSON(t, result, &evidence)
	if evidence.Data.EntriesScanned != 27 || evidence.Data.AllocatedBytes != 26*4096 ||
		len(evidence.Data.LargestFiles) != 20 || filepath.Base(evidence.Data.LargestFiles[0].Path) != "file-25" ||
		filepath.Base(evidence.Data.LargestFiles[19].Path) != "file-06" ||
		len(evidence.Missing) != 1 || !regexp.MustCompile(`27 returned records`).MatchString(evidence.Missing[0]) {
		t.Fatalf("scan evidence: %+v", evidence)
	}
}
