package service

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestWorkflowSSH(t *testing.T) {
	s, _ := toolTestService(t)
	if err := s.registerDiagnostics(); err != nil {
		t.Fatal(err)
	}
	s.diagnosticSlots = make(chan struct{}, 4)
	var reads atomic.Int32
	s.workspaces["ws"].conn = diagnosticFixture(t, func(cmd string, ch ssh.Channel) uint32 {
		reads.Add(1)
		fmt.Fprintf(ch, "\n%s\n", diagnosticMarker)
		switch {
		case strings.HasSuffix(cmd, "; true"):
		case strings.Contains(cmd, monitorCommand):
			fmt.Fprint(ch, "@@zone\nCST UTC+0800\n@@time\n2026-12-24T00:00:00Z\n@@load\n1.2 0.7 0.5\n@@cpu\ncpu 10 0 20 70\n@@memory\nMemTotal: 2048 kB\nMemFree: 1024 kB\nCached: 0 kB\n@@network\neth0: 123 0 0 0 0 0 0 0 456 0 0 0 0 0 0 0\n@@disk\n/dev/root ext4 1000 600 400 60% /\n/dev/vdb ext4 1000 970 30 97% /data\n")
		case strings.Contains(cmd, "find -P . -xdev"):
			if !strings.Contains(cmd, "root='/fixture'") {
				return 1
			}
			fmt.Fprint(ch, "1\t1\t8\t4096\td\t.\x001\t2\t16\t7020\tf\t./events.log\x00")
		case strings.Contains(cmd, inodeCommand):
			fmt.Fprint(ch, "Filesystem Inodes IUsed IFree IUse% Mounted on\n/dev/vdb 200 200 0 100% /data\n")
		case strings.Contains(cmd, "docker container inspect"):
			fmt.Fprint(ch, `{"state":"exited","startedAt":"2026-12-24T00:00:00Z","restartCount":4}`)
		case strings.Contains(cmd, "docker logs"):
			fmt.Fprintln(ch, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "error token=never-repeat")
		case strings.Contains(cmd, "docker ps -a --no-trunc") || strings.Contains(cmd, "collector history"):
			t.Error("unneeded probe", cmd)
			return 1
		default:
			return 1
		}
		return 0
	})
	session, h := diagnosticSession(t, s, ToolWorkspaceResource, "ws", "ws")
	input := AgentInput{Mode: AgentDiagnose, Workflow: "disk", Goal: "disk"}
	for _, bad := range []AgentInput{
		{Mode: AgentExecute, Workflow: "disk", Goal: "change"},
		{Mode: AgentDiagnose, Workflow: "directory", Goal: "wrong resource"},
		{Mode: AgentDiagnose, Workflow: "shell.process", Goal: "unknown"},
		{Mode: AgentDiagnose, Workflow: "container", Goal: "invalid", Selected: `{"containerId":"invalid;id"}`},
		{Mode: AgentDiagnose, Workflow: "disk", Engine: "codex", Goal: "foreign engine"},
	} {
		if _, err := s.RunAgent(t.Context(), bad, session, []string{h}); err == nil {
			t.Fatal(bad)
		}
	}
	if reads.Load() != 0 {
		t.Fatal("unexpected dispatch")
	}
	var progress AgentUpdate
	result, err := s.RunAgentStream(t.Context(), input, session, []string{h}, func(p AgentUpdate) { progress = p })
	if err != nil || result.Status != "completed" || result.Model != "" || result.Turns != 0 || progress.Total != 1 || progress.Tool != diagnosticHostTool || len(result.Citations) != 1 || !strings.Contains(result.Answer, "97%") || !strings.Contains(result.Answer, "100%") {
		t.Fatalf("%+v %v %+v", result, err, progress)
	}
	t.Log(result.Answer)
	c, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Workflow: "container", Goal: "inspect", Selected: `{"containerId":"` + strings.Repeat("a", 64) + `"}`}, session, []string{h})
	if err != nil || c.Status != "completed" || !strings.Contains(c.Answer, "exited") || !strings.Contains(c.Answer, "4 次") || strings.Contains(c.Answer, "never-repeat") {
		t.Fatalf("%+v %v", c, err)
	}
	t.Log(c.Answer)
	dir := diagnosticGrant(t, s, session, ToolDirectoryResource, "ws", "/fixture")
	scan, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Workflow: "directory", Goal: "检查目录"}, session, []string{dir})
	if err != nil || scan.Status != "completed" || !strings.Contains(scan.Answer, "events.log") || !strings.Contains(scan.Answer, "2 项") {
		t.Fatalf("scan %+v %v", scan, err)
	}
	t.Log(scan.Answer)
	s.workspaces["other-ws"].transferTarget.User = "alice"
	s.workspaces["other-ws"].conn = diagnosticFixture(t, func(string, ssh.Channel) uint32 { return 1 })
	offline := diagnosticGrant(t, s, session, ToolWorkspaceResource, "other-ws", "other-ws")
	dual, err := s.RunAgent(t.Context(), AgentInput{Mode: AgentDiagnose, Workflow: "host", Goal: "检查主机"}, session, []string{h, offline})
	if err != nil || dual.Status != "incomplete" || len(dual.Evidence) != 2 || !strings.Contains(dual.Answer, "/data 97%") || !strings.Contains(dual.Answer, "读取失败") {
		t.Fatalf("cross host %+v %v", dual, err)
	}
	t.Log(dual.Answer)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n := reads.Load()
	if r, e := s.RunAgent(ctx, input, session, []string{h}); e != nil || r.Status != "canceled" || reads.Load() != n {
		t.Fatalf("%+v %v", r, e)
	}
	s.CloseToolSession(session)
	if _, err := s.RunAgent(t.Context(), input, session, []string{h}); err == nil {
		t.Fatal("reused revoked grant")
	}
}

func TestWorkflowSlowSnapshot(t *testing.T) {
	e := AgentEvidence{Status: ToolSucceeded, Content: `{"server":{"scope":"current_account","minimumMs":1000,"active":[{"durationMs":2310,"state":"ignore this text"}]}}`}
	report, complete := slowReport([]AgentEvidence{e}, false)
	if !complete || !strings.Contains(report, "2310 ms") || strings.Contains(report, "ignore") {
		t.Fatal(report)
	}
	e.Content = `{"server":{"scope":"current_account","minimumMs":1000}}`
	if _, ok := slowReport([]AgentEvidence{e}, false); ok {
		t.Fatal("missing sample reported as zero")
	}
}

func TestWorkflowInodeMalformed(t *testing.T) {
	var section diagnosticEvidence
	if err := decodeInodes([]byte("header\n/dev/a bad 12 0 100% /\n"), &section); err == nil {
		t.Fatal("malformed counters accepted")
	}
}
