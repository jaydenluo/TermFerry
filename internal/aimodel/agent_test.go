package aimodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAgentNativeToolProtocol(t *testing.T) {
	for _, provider := range []string{"custom", "anthropic", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			var turns atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if !strings.Contains(string(request["tools"]), "run_tool") {
					t.Error("missing registered tool protocol schema")
				}
				if turns.Add(1) == 2 {
					messages := string(request["messages"])
					match := map[string]string{
						"custom": `"tool_call_id":"call-1"`, "anthropic": `"tool_use_id":"call-1"`, "ollama": `"tool_name":"run_tool"`,
					}
					if !strings.Contains(messages, match[provider]) || !strings.Contains(messages, "isolated tool failure") {
						t.Error("missing tool result correlation")
					}
					if provider == "anthropic" && !strings.Contains(messages, `"is_error":true`) {
						t.Error("missing Anthropic error flag")
					}
					writeText(w, provider, "result received")
					return
				}
				const args = `{"name":"workspace.info","resource":"fixture","arguments":{}}`
				switch provider {
				case "anthropic":
					fmt.Fprint(w, "data: "+`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call-1","name":"run_tool","input":{}}}`+"\n\n")
					fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"partial_json\":%q}}\n\n", args)
					fmt.Fprint(w, "data: "+`{"type":"content_block_stop","index":1}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"message_stop"}`+"\n\n")
				case "ollama":
					fmt.Fprintf(w, "{\"message\":{\"tool_calls\":[{\"function\":{\"name\":\"run_tool\",\"arguments\":%s}}]}}\n{\"done\":true}\n", args)
				default:
					fmt.Fprintf(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{\"tool_calls\":[{\"id\":\"call-1\",\"function\":{\"name\":\"run_tool\",\"arguments\":%q}}]}}]}\n\ndata: [DONE]\n\n", args)
				}
			}))
			t.Cleanup(server.Close)
			cfg := Config{Provider: provider, BaseURL: server.URL, Model: "fixture", HasKey: true, Tools: true}
			meter := func(_, _ int64) (func(Usage) error, error) { return func(Usage) error { return nil }, nil }
			first, err := RunAgentTurn(t.Context(), cfg, "fixture-key", "instructions", "{}", true, nil, nil, meter)
			if err != nil || first.Call == nil {
				t.Fatalf("tool call: %+v, %v", first, err)
			}
			exchange := AgentExchange{Call: *first.Call, Result: "isolated tool failure", Failed: true}
			second, err := RunAgentTurn(t.Context(), cfg, "fixture-key", "instructions", "{}", true, &exchange, nil, meter)
			if err != nil || second.Call != nil || second.Text != "result received" {
				t.Fatalf("second turn: %+v, %v", second, err)
			}
		})
	}
}

func TestAgentLocalEvidenceSummaryBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools  []any
			Format struct {
				Properties struct {
					Evidence struct {
						MaxItems int
						Items    struct{ Enum []string }
					}
				}
			}
			Options struct {
				Limit int `json:"num_predict"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		evidence := req.Format.Properties.Evidence
		if req.Options.Limit != outputLimit || len(req.Tools) != 0 || evidence.MaxItems != 2 || strings.Join(evidence.Items.Enum, ",") != "E1,E2" {
			t.Error("unbounded summary or unexpected tools")
		}
		fmt.Fprintln(w, `{"message":{"content":"fixture"},"done":true}`)
	}))
	defer server.Close()
	cfg := Config{Provider: "ollama", Model: "test", BaseURL: server.URL, Tools: true}
	meter := func(_, out int64) (func(Usage) error, error) {
		if out != outputLimit {
			t.Errorf("unexpected reservation: %d", out)
		}
		return func(Usage) error { return nil }, nil
	}
	turn, err := RunAgentTurn(t.Context(), cfg.WithDiagnosisSummary(2), "", "summarize", "{}", false, nil, nil, meter)
	if err != nil || turn.Text != "fixture" {
		t.Fatal(turn, err)
	}
}

func TestAgentOllamaPlanSchema(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools  []json.RawMessage
			Format struct {
				Required   []string
				Properties struct {
					Steps struct {
						MinItems, MaxItems int
						Items              struct{ Required []string }
					}
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		steps := body.Format.Properties.Steps
		if len(body.Tools) != 0 || strings.Join(body.Format.Required, ",") != "answer,steps,remaining" || steps.MinItems != 1 || steps.MaxItems > 16 || strings.Join(steps.Items.Required, ",") != "action,risk" {
			t.Error(body)
		}
		fmt.Fprintln(w, `{"message":{"content":"fixture"},"done":true}`)
	}))
	defer server.Close()
	cfg := Config{Provider: "ollama", Model: "test", BaseURL: server.URL, Tools: true}
	meter := func(_, out int64) (func(Usage) error, error) { return func(Usage) error { return nil }, nil }
	if _, err := RunAgentTurn(t.Context(), cfg.WithPlanOutput(), "", "plan", "{}", false, nil, nil, meter); err != nil {
		t.Fatal(err)
	}
}
