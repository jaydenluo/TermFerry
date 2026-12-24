package automation

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"termferry/internal/aimodel"
	"termferry/internal/service"
)

func TestAppAgentRunCancellationAndModeSwitch(t *testing.T) {
	entered := make(chan struct{})
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if posts.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			close(entered)
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"selected answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	svc, err := service.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	config, err := svc.SaveAIModel(aimodel.Config{Provider: "custom", BaseURL: server.URL, Model: "fixture"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := svc.GetAIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy.Daily, policy.PerTask = "1", "1"
	policy.Rates[0].Input, policy.Rates[0].Output = "0", "0"
	for i := range policy.Routes {
		policy.Routes[i].Primary = config.ID
	}
	if err := svc.SaveAIPolicy(policy); err != nil {
		t.Fatal(err)
	}

	app := New(svc, t.Context, nil)
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := app.RunAgent(first, service.AgentInput{Mode: service.AgentExecute, Goal: "ungranted"}, nil); err == nil || posts.Load() != 0 {
		t.Fatal("execution without resources reached the model")
	}
	done := make(chan service.AgentRunResult, 1)
	go func() {
		result, err := app.RunAgent(first, service.AgentInput{Mode: service.AgentPlan, Goal: "first"}, nil)
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first run never reached the model")
	}
	ask := service.AgentInput{Mode: service.AgentAsk, Goal: "next", Selected: "fixture selection"}
	if _, err := app.RunAgent(second, ask, nil); err == nil {
		t.Fatal("second mode started while first was active")
	}
	if app.CancelAgentRun(second) || !app.CancelAgentRun(first) {
		t.Fatal("cancellation was not scoped to the active ID")
	}
	select {
	case result := <-done:
		if result.Status != "canceled" || len(result.Remaining) != 1 || result.Remaining[0] != "first" {
			t.Fatalf("unexpected canceled result: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled run did not stop")
	}
	result, err := app.RunAgent(second, ask, []AgentResourceSelection{{WorkspaceID: "unselected"}})
	if err != nil || result.Mode != service.AgentAsk || result.Status != "completed" || result.Answer != "selected answer" || posts.Load() != 2 {
		t.Fatalf("mode switch failed: %+v, %v", result, err)
	}
}
