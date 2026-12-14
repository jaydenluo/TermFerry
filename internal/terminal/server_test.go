package terminal

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTerminalAuthorizationBeforeStreamLookup(t *testing.T) {
	for _, test := range []struct {
		name, token, origin, assetPort string
		allowed                        bool
	}{
		{"invalid token", "wrong", "wails://wails", "", false},
		{"external origin", "valid", "https://example.com", "34115", false},
		{"desktop origin", "valid", "http://wails.localhost", "", true},
		{"opaque WebKit origin", "valid", "null", "", true},
		{"macOS and Linux development origin", "valid", "wails://wails.localhost:34115", "34115", true},
		{"Windows development origin", "valid", "http://wails.localhost:34115", "34115", true},
		{"unconfigured development origin", "valid", "wails://wails.localhost:34115", "", false},
		{"wrong development port", "valid", "wails://wails.localhost:34116", "34115", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lookedUp := false
			server := New(func(string) (Stream, bool) {
				lookedUp = true
				return nil, false
			}, test.assetPort)
			server.token = "valid"
			request := httptest.NewRequest(http.MethodGet, "/valid/terminal/demo", nil)
			request.SetPathValue("token", test.token)
			request.SetPathValue("id", "demo")
			request.Header.Set("Origin", test.origin)
			response := httptest.NewRecorder()
			server.handleTerminal(response, request)
			want := http.StatusForbidden
			if test.allowed {
				want = http.StatusNotFound
			}
			if response.Code != want || lookedUp != test.allowed {
				t.Fatalf("status %d, looked up stream %t", response.Code, lookedUp)
			}
		})
	}
}

func TestDevelopmentWebViewTerminalBridge(t *testing.T) {
	stream, remote := net.Pipe()
	t.Cleanup(func() { _ = stream.Close(); _ = remote.Close() })
	server := New(func(id string) (Stream, bool) { return stream, id == "demo" }, "34115")
	if _, err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)

	header := http.Header{"Origin": {"wails://wails.localhost:34115"}}
	ws, _, err := websocket.DefaultDialer.Dial(server.WSURL()+"/terminal/demo", header)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	deadline := time.Now().Add(2 * time.Second)
	_ = remote.SetDeadline(deadline)
	_ = ws.SetReadDeadline(deadline)
	_ = ws.SetWriteDeadline(deadline)

	if _, err := remote.Write([]byte("ready")); err != nil {
		t.Fatal(err)
	}
	if kind, output, err := ws.ReadMessage(); err != nil || kind != websocket.BinaryMessage || string(output) != "ready" {
		t.Fatalf("terminal output: %d %q %v", kind, output, err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, []byte("input")); err != nil {
		t.Fatal(err)
	}
	input := make([]byte, len("input"))
	if _, err := remote.Read(input); err != nil || string(input) != "input" {
		t.Fatalf("terminal input: %q %v", input, err)
	}
}
