package aimodel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeText(w http.ResponseWriter, provider, text string) {
	switch provider {
	case "ollama":
		fmt.Fprintf(w, `{"message":{"content":%q},"done":false}
{"message":{"content":""},"done":true}
`, text)
	case "anthropic":
		fmt.Fprintf(w, `event: content_block_delta
data: {"type":"content_block_delta","delta":{"type":"text_delta","text":%q}}

data: {"type":"message_stop"}

`, text)
	default:
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q}}]}

data: [DONE]

`, text)
	}
}

func writeTool(w http.ResponseWriter, provider string) {
	switch provider {
	case "ollama":
		fmt.Fprint(w, `{"message":{"tool_calls":[{"function":{"name":"get_test_code","arguments":{}}}]},"done":false}
{"done":true}
`)
	case "anthropic":
		fmt.Fprint(w, `event: content_block_start
data: {"type":"content_block_start","content_block":{"type":"tool_use","id":"abc","name":"get_test_code","input":{}}}

data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{"}}

data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"}"}}

data: {"type":"message_stop"}

`)
	default:
		fmt.Fprint(w, `: keepalive

data: {"choices":[{"delta":{"reasoning_content":"thinking","tool_calls":[{"index":0,"id":"abc","function":{"name":"get_test_code","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}
}

func TestProviderMatrix(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic", "deepseek", "qwen", "glm", "minimax", "ollama", "custom"} {
		t.Run(provider, func(t *testing.T) {
			for _, mode := range []string{"stream", "tools", "cancel", "auth", "limit", "truncated", "unsupported", "wrong-result"} {
				t.Run(mode, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					const secret = "fixture-only-key"
					tools := mode == "tools" || mode == "wrong-result" || mode == "unsupported"
					var count atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						count.Add(1)
						var req struct {
							Model    string
							Stream   bool
							Tools    []json.RawMessage
							Messages []struct {
								Role     string
								Content  json.RawMessage
								ID       string `json:"tool_call_id"`
								ToolName string `json:"tool_name"`
							}
						}
						raw, _ := io.ReadAll(r.Body)
						if json.Unmarshal(raw, &req) != nil || !req.Stream || req.Model != "fixture" || (len(req.Tools) == 1) != tools || strings.Contains(string(raw), secret) {
							t.Error("incorrect request")
						}
						path := "/chat/completions"
						if provider == "anthropic" {
							path = "/messages"
							if r.Header.Get("x-api-key") != secret || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" {
								t.Error("incorrect Anthropic authentication")
							}
						} else if r.Header.Get("Authorization") != "Bearer "+secret {
							t.Error("incorrect authentication")
						}
						if provider == "ollama" {
							path = "/api/chat"
						}
						if r.URL.Path != path || r.Method != "POST" {
							t.Error("incorrect protocol URL")
						}
						switch mode {
						case "cancel":
							w.WriteHeader(200)
							w.(http.Flusher).Flush()
							cancel()
							<-r.Context().Done()
							return
						case "auth":
							http.Error(w, secret, 401)
							return
						case "limit":
							http.Error(w, secret, 429)
							return
						case "truncated":
							fmt.Fprint(w, "data: {")
							return
						case "stream", "unsupported":
							writeText(w, provider, "hello")
							return
						}
						if len(req.Messages) == 1 {
							if !strings.Contains(string(req.Tools[0]), toolName) {
								t.Error("missing tool schema")
							}
							writeTool(w, provider)
							return
						}
						if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" {
							t.Error("missing assistant turn")
							return
						}
						reply := req.Messages[2]
						var code string
						if provider == "anthropic" {
							var blocks []struct {
								Type, Content string
								ID            string `json:"tool_use_id"`
							}
							if json.Unmarshal(reply.Content, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "tool_result" || blocks[0].ID != "abc" || reply.Role != "user" {
								t.Error("incorrect tool result")
								return
							}
							code = blocks[0].Content
						} else {
							if reply.Role != "tool" || json.Unmarshal(reply.Content, &code) != nil {
								t.Error("incorrect tool reply")
							}
							if provider == "ollama" {
								if reply.ToolName != toolName {
									t.Error("missing tool name")
								}
							} else if reply.ID != "abc" || !strings.Contains(string(raw), "thinking") {
								t.Error("lost tool ID or reasoning")
							}
						}
						if len(code) != 8 {
							t.Error("missing test code")
						}
						if mode == "wrong-result" {
							code = "invalid"
						}
						writeText(w, provider, code)
					}))
					defer srv.Close()
					cfg := Config{Provider: provider, BaseURL: srv.URL, Model: "fixture", HasKey: true}
					err := Probe(ctx, cfg, secret, tools)
					want := map[string]error{"auth": errAuth, "limit": errLimit, "truncated": errStream, "unsupported": ErrTools, "wrong-result": ErrTools}[mode]
					if mode == "cancel" {
						if err == nil || !strings.Contains(err.Error(), "取消") {
							t.Fatalf("cancel: %v", err)
						}
					} else if !errors.Is(err, want) {
						t.Fatalf("got %v want %v", err, want)
					}
					expected := int32(1)
					if mode == "tools" || mode == "wrong-result" {
						expected = 2
					}
					if count.Load() != expected {
						t.Fatalf("unexpected request count: %d", count.Load())
					}
				})
			}
		})
	}
}

func TestRejectRedirectAndMalformedTool(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer srv.Close()
	if err := Probe(t.Context(), Config{Provider: "anthropic", Model: "fixture", BaseURL: srv.URL, HasKey: true}, "test-key", true); err == nil {
		t.Fatal("accepted redirect")
	}
	for _, data := range []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":1}]}}]}`,
		`{"error":{"message":"fixture-only-key"}}`,
		`{"choices":[{"finish_reason":"length"}]}`,
	} {
		if _, err := readStream(strings.NewReader("data: "+data+"\n\ndata: [DONE]\n\n"), "openai"); err == nil || strings.Contains(err.Error(), "fixture-only-key") {
			t.Fatal("invalid frame or leaked key")
		}
	}
}

// Explicitly opt in only with an isolated test deployment. Never use client
// configuration files or implicit SDK credentials.
func TestLiveToolRoundTrip(t *testing.T) {
	for _, kind := range []string{"LOCAL", "REMOTE"} {
		t.Run(kind, func(t *testing.T) {
			get := func(name string) string { return os.Getenv("TERMFERRY_B01_" + kind + "_" + name) }
			if get("ENABLED") != "1" {
				t.Skip("isolated model not configured")
			}
			key := get("KEY")
			cfg := Config{Provider: get("PROVIDER"), BaseURL: get("URL"), Model: get("MODEL"), HasKey: key != ""}
			if kind == "LOCAL" && !(strings.HasPrefix(cfg.BaseURL, "http://127.0.0.1:") || strings.HasPrefix(cfg.BaseURL, "http://localhost:")) {
				t.Fatal("use a loopback test model")
			}
			if kind == "REMOTE" && !strings.HasPrefix(cfg.BaseURL, "https://") {
				t.Fatal("use a remote HTTPS test endpoint")
			}
			for _, tools := range []bool{false, true} {
				if err := Probe(t.Context(), cfg, key, tools); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("verified stream and tool round trip for %s", cfg.Provider)
		})
	}
}
