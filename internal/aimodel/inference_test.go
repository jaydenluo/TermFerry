package aimodel

import (
	"net/http"
	"strings"
	"testing"
)

func TestLocalModelTransport(t *testing.T) {
	if localTransport.Proxy != nil {
		t.Fatal("local model transport uses a proxy")
	}
	for _, address := range []string{"127.0.0.1:11434", "[::1]:11434"} {
		if err := requireLoopback("tcp", address, nil); err != nil {
			t.Errorf("loopback address %s was rejected: %v", address, err)
		}
	}
	address := "192.0.2.1:11434"
	want := requireLoopback("tcp", address, nil)
	if want == nil {
		t.Fatal("non-loopback address was allowed")
	}
	// Exercise the HTTP transport without connecting to a non-loopback host.
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+address, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := localTransport.RoundTrip(request)
	if response != nil {
		response.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), want.Error()) {
		t.Fatalf("expected local transport to stop the dial, got %v", err)
	}
}

func TestAIUsageFrames(t *testing.T) {
	for _, tc := range []struct {
		provider, stream string
		measured         bool
	}{
		{"openai", "data: " + `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7}}` + "\n\ndata: [DONE]\n\n", true},
		{"custom", "data: " + `{"usage":{"prompt_tokens":12}}` + "\n\ndata: [DONE]\n\n", false},
		{"custom", "data: " + `{"usage":{"prompt_tokens":-1,"completion_tokens":7}}` + "\n\ndata: [DONE]\n\n", false},
		{"anthropic", `data: {"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":4,"cache_read_input_tokens":3,"output_tokens":1}}}

data: {"type":"message_delta","usage":{"output_tokens":7}}

data: {"type":"message_stop"}

`, true},
		{"ollama", `{"done":true,"prompt_eval_count":12,"eval_count":7}`, true},
	} {
		out, err := readStream(strings.NewReader(tc.stream), tc.provider)
		if err != nil || out.usage.Measured != tc.measured || tc.measured && (out.usage.Input != 12 || out.usage.Output != 7) {
			t.Fatal(tc.provider, out.usage, err)
		}
	}
}

func TestAIUsageZeroOutput(t *testing.T) {
	for _, tc := range []struct {
		provider, stream string
		want             Usage
	}{
		{"openai", "data: {\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":0}}\n\ndata: [DONE]\n\n", Usage{Input: 12, Measured: true}},
		{"custom", "data: {\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0}}\n\ndata: [DONE]\n\n", Usage{}},
		{"ollama", `{"done":true,"prompt_eval_count":12,"eval_count":0}`, Usage{Input: 12, Measured: true}},
		{"anthropic", "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0,\"cache_read_input_tokens\":12}}}\n\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":0}}\n\ndata: {\"type\":\"message_stop\"}\n\n", Usage{Input: 12, Measured: true}},
		{"anthropic", "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":7}}\n\ndata: {\"type\":\"message_stop\"}\n\n", Usage{}},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			out, err := readStream(strings.NewReader(tc.stream), tc.provider)
			if err != nil || out.usage != tc.want {
				t.Fatalf("wanted %+v, got %+v %v", tc.want, out.usage, err)
			}
		})
	}
}

func TestAIUsageOnIncompleteAnswers(t *testing.T) {
	for _, tc := range []struct{ provider, stream string }{
		{"openai", "data: " + `{"choices":[{"delta":{"content":"partial"},"finish_reason":"length"}]}` + "\n\ndata: " + `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7}}` + "\n\ndata: [DONE]\n\n"},
		{"custom", "data: " + `{"choices":[{"delta":{"content":"partial"}}],"usage":{"prompt_tokens":12,"completion_tokens":7}}` + "\n\n"},
		{"anthropic", "data: " + `{"type":"message_start","message":{"usage":{"input_tokens":12}}}` + "\n\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":7}}` + "\n\n"},
		{"ollama", `{"message":{"content":"partial"},"done":true,"done_reason":"length","prompt_eval_count":12,"eval_count":7}`},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			got, err := readStream(strings.NewReader(tc.stream), tc.provider)
			want := response{usage: Usage{Measured: true, Input: 12, Output: 7}}
			if err != errStream || got != want {
				t.Fatalf("expected only measured usage, got %+v %v", got, err)
			}
		})
	}
}
