package codexrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	hello = `{"id":1,"result":{}}
`
	isolated = `{"id":2,"result":{"isolatedDynamicTools":true,"model":"fixture","thread":{"id":"t","ephemeral":true},"sandbox":{"type":"readOnly","networkAccess":false}}}
`
	project = `{"id":2,"result":{"cwd":"/project","model":"fixture","thread":{"id":"t"},"sandbox":{"type":"workspaceWrite","excludeSlashTmp":true,"excludeTmpdirEnvVar":true},"approvalPolicy":{"granular":{"rules":true,"sandbox_approval":false}},"approvalsReviewer":"user"}}
`
	started = `{"id":3,"result":{"turn":{"id":"u","status":"inProgress"}}}
`
	completed = `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"completed","items":[{"id":"m","type":"agentMessage","phase":"final_answer","text":"done"}]}}}
`
)

func TestSandboxHandshake(t *testing.T) {
	for _, test := range []struct {
		name   string
		opened string
		opts   Options
	}{
		{"unknown isolation", strings.Replace(isolated, "isolatedDynamicTools", "unsupported", 1), Options{Isolated: true}},
		{"persistent", strings.Replace(isolated, `"ephemeral":true`, `"ephemeral":false`, 1), Options{Isolated: true}},
		{"unsafe", strings.Replace(isolated, "readOnly", "dangerFullAccess", 1), Options{Isolated: true}},
		{"network", strings.Replace(isolated, "false", "true", 1), Options{Isolated: true}},
		{"wrong project", project, Options{Writable: true, Cwd: "/other"}},
		{"changed sandbox", project, Options{Cwd: "/project"}},
		{"wrong thread", project, Options{Writable: true, Cwd: "/project", ThreadID: "another"}},
		{"automatic approval", strings.Replace(project, "user", "auto_review", 1), Options{Writable: true, Cwd: "/project"}},
		{"extra write", strings.Replace(project, `"type":"workspaceWrite"`, `"type":"workspaceWrite","writableRoots":["/other"]`, 1), Options{Writable: true, Cwd: "/project"}},
		{"sandbox escalation", strings.Replace(project, "false", "true", 1), Options{Writable: true, Cwd: "/project"}},
		{"bad response", `{"id":14,"result":{}}`, Options{Isolated: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.opts.Prompt = "do not transmit before handshake"
			var buf bytes.Buffer
			_, err := Run(t.Context(), strings.NewReader(hello+test.opened), &buf, test.opts)
			if err == nil || strings.Contains(buf.String(), test.opts.Prompt) {
				t.Fatalf("unexpected transmission: %v %s", err, buf.String())
			}
		})
	}
}

func TestApprovalScopeAndEventRouting(t *testing.T) {
	input := hello + project + started + `{"id":"a","method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"one","cwd":"/project","command":"go test"}}
{"id":"b","method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"one","cwd":"/project","command":"replay"}}
{"id":"c","method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"two","cwd":"/project","command":"retry","approvalId":"retry"}}
{"id":"d","method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"three","cwd":"/project","command":"network","additionalPermissions":{"network":true}}}
{"id":"e","method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"four","cwd":"/project","command":"network","networkApprovalContext":{"host":"example.test"}}}
{"id":"f","method":"item/permissions/requestApproval","params":{"threadId":"t","turnId":"u"}}
{"id":"g","method":"item/commandExecution/requestApproval","params":{"threadId":"other","turnId":"u","itemId":"wrong","cwd":"/project","command":"wrong thread"}}
{"method":"item/started","params":{"threadId":"t","turnId":"u","item":{"id":"p","type":"fileChange","changes":[{"path":"../escape","diff":"x"}]}}}
{"id":"h","method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"p"}}
{"method":"item/started","params":{"threadId":"t","turnId":"u","item":{"id":"q","type":"fileChange","changes":[{"path":"file","diff":"approved"}]}}}
{"id":"i","method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"q"}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","turnId":"wrong","delta":"wrong"}}
{"method":"turn/completed","params":{"threadId":"another","turn":{"id":"u","status":"failed"}}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","turnId":"u","delta":"ok"}}
{"method":"item/started","params":{"threadId":"t","turnId":"u","item":{"type":"mcpToolCall","server":"tf","tool":"list"}}}
{"method":"item/started","params":{"threadId":"t","turnId":"u","item":{"type":"commandExecution","command":"go test"}}}
{"method":"turn/plan/updated","params":{"threadId":"t","turnId":"u","plan":[{"step":"test","status":"completed"}]}}
{"method":"turn/diff/updated","params":{"threadId":"t","turnId":"u","diff":"patch"}}
` + completed
	var buf bytes.Buffer
	var events []Event
	var approvals []Approval
	res, err := Run(t.Context(), strings.NewReader(input), &buf, Options{Cwd: "/project", Prompt: "test", Writable: true,
		Approve: func(_ context.Context, a Approval) bool { approvals = append(approvals, a); return true },
		OnEvent: func(e Event) { events = append(events, e) },
	})
	if err != nil || res.Answer != "done" || res.Diff != "patch" || res.Model != "fixture" || res.ThreadID != "t" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(approvals) != 2 || approvals[0].Command != "go test" || !strings.Contains(approvals[1].Command, "approved") {
		t.Fatal(approvals)
	}
	if strings.Count(buf.String(), `"decision":"accept"`) != 2 || strings.Count(buf.String(), `"decision":"decline"`) != 5 || strings.Count(buf.String(), `"code":-32601`) != 2 {
		t.Fatal(buf.String())
	}
	for _, want := range []Event{{"thread", "t"}, {"tool", "tf.list"}, {"command", "go test"}, {"plan", "[completed] test"}, {"diff", "patch"}, {"delta", "ok"}} {
		if !slices.Contains(events, want) || slices.Contains(events, Event{"delta", "wrong"}) {
			t.Fatal(events)
		}
	}
}

func TestDynamicToolsAreScoped(t *testing.T) {
	input := hello + isolated + started + `{"method":"item/tool/call","id":11,"params":{"threadId":"t","turnId":"u","callId":"once","tool":"run_tool","arguments":{}}}
{"method":"item/tool/call","id":12,"params":{"threadId":"t","turnId":"u","callId":"once","tool":"run_tool","arguments":{}}}
{"method":"item/tool/call","id":13,"params":{"threadId":"t","turnId":"v","callId":"twice","tool":"run_tool","arguments":{}}}
{"method":"item/tool/call","id":14,"params":{"threadId":"t","turnId":"u","callId":"other","tool":"unknown","arguments":{}}}
{"method":"item/commandExecution/requestApproval","id":15,"params":{"threadId":"t","turnId":"u","itemId":"f","cwd":"/project","command":"go test"}}
` + completed
	var count int
	var buf bytes.Buffer
	_, err := Run(t.Context(), strings.NewReader(input), &buf, Options{Prompt: "test", Isolated: true,
		DynamicTools: []object{{"name": "run_tool", "type": "function"}},
		Approve:      func(context.Context, Approval) bool { t.Fatal("isolated command approval"); return false },
		Tool:         func(context.Context, string, json.RawMessage) (string, error) { count++; return "fixture", nil },
	})
	if err != nil || count != 1 || strings.Count(buf.String(), `"code":-32601`) != 3 || !strings.Contains(buf.String(), `"decision":"decline"`) {
		t.Fatalf("%v %d %s", err, count, buf.String())
	}
}

func TestSteerThenInterrupt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	in, w := io.Pipe()
	defer in.Close()
	defer w.Close()
	steer := make(chan string, 1)
	steer <- "stop after build"
	var buf bytes.Buffer
	sent := make(chan struct{})
	go func() {
		_, _ = io.WriteString(w, hello+isolated+started)
		select {
		case <-ctx.Done():
			return
		case <-sent:
		}
		_, _ = io.WriteString(w, `{"id":4,"result":{"turnId":"u"}}`+"\n")
	}()
	// Forward the acknowledgement only once the actual steer request is sent.
	out := signalWriter{&buf, sent}
	var seen bool
	_, err := Run(ctx, in, out, Options{Prompt: "test", Isolated: true, Steer: steer, OnEvent: func(e Event) {
		if e.Kind == "steer" {
			seen = e.Text == "stop after build"
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || !seen || !strings.Contains(buf.String(), `"method":"turn/interrupt"`) || !strings.Contains(buf.String(), `"expectedTurnId":"u"`) {
		t.Fatalf("%v %s", err, buf.String())
	}
}

type signalWriter struct {
	io.Writer
	sent chan struct{}
}

func (w signalWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if bytes.Contains(p, []byte(`"method":"turn/steer"`)) {
		close(w.sent)
	}
	return n, err
}

func TestFailedOrPartialAnswer(t *testing.T) {
	for _, last := range []string{
		"",
		"not JSON",
		`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"failed"}}}`,
		`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"completed","items":[{"type":"agentMessage","phase":"commentary","text":"working"}]}}}`,
	} {
		var buf bytes.Buffer
		_, err := Run(t.Context(), strings.NewReader(hello+isolated+started+last), &buf, Options{Prompt: "test", Isolated: true})
		if err == nil {
			t.Fatalf("accepted %s", last)
		}
	}
}
