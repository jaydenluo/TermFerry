package service

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/aimodel"
)

func TestWorkspaceAgentModelSelectionAndStream(t *testing.T) {
	var posts atomic.Int32
	release := make(chan struct{})
	seen := make(chan AgentUpdate, 8)
	s, _, _, policy := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		agentSSE(w, map[string]any{"content": "Fixture paragraph.\n\n"}, "")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		agentSSE(w, map[string]any{"content": "Final paragraph."}, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	primary := policy.route("qa").Primary
	second, err := s.SaveAIModel(aimodel.Config{Provider: "custom", BaseURL: "http://localhost:8081", Model: "unapproved"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	input := AgentInput{Mode: AgentAsk, Goal: "explain", Selected: "fixture", SourceWorkspaces: []string{"ws"}, ModelID: second.ID}
	result, err := s.RunAgent(t.Context(), input, nil, nil)
	if err != nil || result.Status == "completed" || posts.Load() != 0 {
		t.Fatalf("unapproved model was used: %+v %v", result, err)
	}
	input.ModelID = primary
	input.SourceWorkspaces = []string{"missing"}
	result, err = s.RunAgent(t.Context(), input, nil, nil)
	if err != nil || result.Status != "access_denied" || posts.Load() != 0 {
		t.Fatalf("missing source was accepted: %+v %v", result, err)
	}
	input.SourceWorkspaces = []string{"ws"}
	done := make(chan AgentRunResult, 1)
	go func() {
		result, err := s.RunAgentStream(t.Context(), input, nil, nil, func(update AgentUpdate) { seen <- update })
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	var releaseOnce sync.Once
	finishStream := func() { releaseOnce.Do(func() { close(release) }) }
	defer finishStream()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case update := <-seen:
			if update.Phase == "receiving" && update.Preview == "Fixture paragraph." {
				goto preview
			}
		case <-timeout:
			t.Fatal("no incremental preview arrived before the model completed")
		}
	}
preview:
	select {
	case result := <-done:
		t.Fatalf("run completed before stream terminator: %+v", result)
	default:
	}
	finishStream()
	select {
	case result := <-done:
		if result.Status != "completed" || result.Answer != "Fixture paragraph.\n\nFinal paragraph." {
			t.Fatalf("unexpected completed result: %+v", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream never completed")
	}
	if posts.Load() != 1 {
		t.Fatalf("expected exactly one provider request, got %d", posts.Load())
	}
	if got := agentStreamPreview("first paragraph\n\nfixture-secret", "fixture-secret"); got != "" || strings.Contains(got, "fixture-secret") {
		t.Fatal("stream preview exposed a credential")
	}
}
