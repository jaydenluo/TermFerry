package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"termferry/internal/aimodel"
)

func TestAgentReasoningEffort(t *testing.T) {
	s, _ := modelFixture(t)
	requests := make(chan map[string]any, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body
		modelAnswer(w)
	}))
	defer srv.Close()
	for _, provider := range []string{"openai", "custom"} {
		cfg, err := s.SaveAIModel(aimodel.Config{Provider: provider, BaseURL: srv.URL, Model: "gpt-6.3-astra"}, "fixture-secret", false)
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.GetAIPolicy()
		if err != nil {
			t.Fatal(err)
		}
		p.Daily, p.PerTask = "10", "1"
		for i := range p.Rates {
			p.Rates[i].Input, p.Rates[i].Output = "1", "1"
		}
		p.Routes = []AIRoute{{Purpose: "qa", Primary: cfg.ID}}
		if err := s.SaveAIPolicy(p); err != nil {
			t.Fatal(err)
		}
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max", "", "infinite"} {
			in := AgentInput{Mode: AgentAsk, Goal: "hello", ReasoningEffort: effort}
			result, err := s.RunAgent(t.Context(), in, nil, nil)
			if effort == "infinite" {
				if !errors.Is(err, errAgentInput) || len(requests) != 0 {
					t.Fatal("invalid effort accepted")
				}
				continue
			}
			if err != nil || result.Status != "completed" || len(requests) != 1 {
				t.Fatalf("%+v %v", result, err)
			}
			body := <-requests
			got, ok := body["reasoning_effort"]
			if ok != (effort != "") || ok && got != effort {
				t.Fatalf("effort %v want %v", got, effort)
			}
		}
	}
}
