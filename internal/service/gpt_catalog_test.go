package service

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"termferry/internal/aimodel"
)

func TestDiscoverGPTModels(t *testing.T) {
	svc, _ := modelFixture(t)
	svc.models.desktop = true
	authHeaders := make(chan string, 3)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		authHeaders <- r.Header.Get("Authorization")
		fmt.Fprint(w, `{"data":[{"id":"gpt-5"},{"id":"other-model"},{"id":"gpt-4.1"},{"id":"gpt-5"},{"id":"gpt-catalog-fixture-key"}]}`)
	}))
	defer remote.Close()

	draft := aimodel.Config{Provider: "custom", BaseURL: remote.URL + "/v1/"}
	const key = "catalog-fixture-key"
	models, err := svc.DiscoverGPTModels(t.Context(), draft, key, false)
	if err != nil || !slices.Equal(models, []string{"gpt-4.1", "gpt-5"}) || len(authHeaders) != 1 || <-authHeaders != "Bearer "+key {
		t.Fatalf("unexpected draft discovery result: %v, %v", models, err)
	}
	saved, err := svc.ListAIModels()
	if err != nil || len(saved) != 0 {
		t.Fatalf("draft discovery saved a config: %v", err)
	}
	draft.Model = "gpt-4.1"
	draft, err = svc.SaveAIModel(draft, key, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DiscoverGPTModels(t.Context(), draft, "", true); err != nil || len(authHeaders) != 1 || <-authHeaders != "Bearer "+key {
		t.Fatalf("saved-key discovery failed: %v", err)
	}
	catalog, err := svc.ConversationModelCatalog(t.Context(), draft.ID)
	if err != nil || len(catalog) != 2 || catalog[1].ID != draft.ID || catalog[1].Model != "gpt-5" || catalog[1].EffortLevels != 3 {
		t.Fatalf("unexpected conversation catalog: %+v %v", catalog, err)
	}
	if len(authHeaders) != 1 || <-authHeaders != "Bearer "+key {
		t.Fatal("conversation catalog did not use the saved key")
	}
	draft.BaseURL = remote.URL + "/other"
	if _, err := svc.DiscoverGPTModels(t.Context(), draft, "", true); !errors.Is(err, errModelKey) {
		t.Fatalf("changed endpoint should reject the saved key: %v", err)
	}
}

func TestDiscoverOllamaModelsOnDesktop(t *testing.T) {
	svc, _ := modelFixture(t)
	svc.models.desktop = true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			t.Errorf("unexpected Ollama catalog path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"models":[{"name":"qwen2.5:1.5b"},{"name":"llama3.2:3b"}]}`)
	}))
	defer server.Close()
	models, err := svc.DiscoverGPTModels(t.Context(), aimodel.Config{Provider: "ollama", BaseURL: server.URL, Model: "qwen2.5:1.5b"}, "", false)
	if err != nil || !slices.Equal(models, []string{"llama3.2:3b", "qwen2.5:1.5b"}) {
		t.Fatalf("unexpected Ollama models: %v, %v", models, err)
	}
	if _, err := svc.SaveAIModel(aimodel.Config{Provider: "ollama", BaseURL: server.URL, Model: "qwen2.5:1.5b"}, "", false); err != nil {
		t.Fatalf("desktop Ollama model was rejected: %v", err)
	}
}
