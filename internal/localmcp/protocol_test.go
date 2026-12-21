package localmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

type cancelFixture struct{ started, cancelled chan struct{} }

func (cancelFixture) ListTools() (any, error) { return []map[string]string{{"name": "wait"}}, nil }
func (h cancelFixture) CallTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	close(h.started)
	<-ctx.Done()
	close(h.cancelled)
	return nil, ctx.Err()
}
func TestMCPInitializeListAndCancel(t *testing.T) {
	client, bridge := net.Pipe()
	defer client.Close()
	defer bridge.Close()
	server, input, finished := startBridge(t, bridge, bridge)
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	h := cancelFixture{make(chan struct{}), make(chan struct{})}
	served := make(chan error, 1)
	go func() {
		served <- Serve(t.Context(), input, server, h, nil)
		server.Close()
	}()
	reader := bufio.NewReader(client)
	send := func(msg string) {
		t.Helper()
		if _, err := fmt.Fprintln(client, msg); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want string) {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(line, want) {
			t.Fatalf("want %q got %s (%v)", want, line, err)
		}
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	read("2025-03-26")
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	read(`"name":"wait"`)
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	select {
	case <-h.started:
	case <-time.After(time.Second):
		t.Fatal("call did not start")
	}
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	select {
	case <-h.cancelled:
	case <-time.After(time.Second):
		t.Fatal("call did not cancel")
	}
	send(`{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	read(`"id":4`)
	client.Close()
	if err := bridgeResult(t, finished); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}
