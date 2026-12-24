package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termferry/internal/aimodel"
	"termferry/internal/vault"
)

type fixtureModelVault struct {
	entries          map[string]string
	locked, readOnly bool
}

func (v *fixtureModelVault) Store(id, key string) error {
	if v.locked || v.readOnly {
		return errors.New("failed storing " + key)
	}
	v.entries[id] = key
	return nil
}
func (v *fixtureModelVault) Retrieve(id string) (string, error) {
	if v.locked {
		return "", errors.New("locked")
	}
	if k, ok := v.entries[id]; ok {
		return k, nil
	}
	return "", &vault.ErrNotFound{ServerID: id}
}
func (v *fixtureModelVault) Delete(id string) error {
	if v.locked || v.readOnly {
		return errors.New("cannot delete")
	}
	delete(v.entries, id)
	return nil
}
func modelFixture(t *testing.T) (*Service, *fixtureModelVault) {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	v := &fixtureModelVault{entries: map[string]string{}}
	s.models.keys = v
	return s, v
}

func TestDesktopGPTPolicyAllowsCompatibleEndpoint(t *testing.T) {
	svc, _ := modelFixture(t)
	svc.models.desktop = true
	if _, err := svc.SaveAIModel(aimodel.Config{Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4.1"}, "key", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveAIModel(aimodel.Config{Provider: "custom", BaseURL: "https://gateway.invalid/v1", Model: "gpt-4.1-mini"}, "key", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveAIModel(aimodel.Config{Provider: "custom", BaseURL: "https://gateway.invalid/v1", Model: "claude-3"}, "key", false); !errors.Is(err, errDesktopModel) {
		t.Fatalf("expected GPT-only rejection, got %v", err)
	}
}

func TestAIModelLifecycle(t *testing.T) {
	svc, v := modelFixture(t)
	cfg := aimodel.Config{Provider: "openai", Model: "fixture", BaseURL: "https://example.invalid/v1", Tools: true, HasKey: true}
	if _, err := svc.SaveAIModel(cfg, "", false); err == nil {
		t.Fatal("credential flag trusted")
	}
	const first = "test-secret-first"
	const next = "test-secret-second"
	c, err := svc.SaveAIModel(cfg, first, false)
	if err != nil || c.Tools || !c.HasKey || c.ID == "" {
		t.Fatalf("create: %v", err)
	}
	c.Model = "updated"
	if _, err = svc.SaveAIModel(c, "", false); err != nil {
		t.Fatal(err)
	}
	if key, err := svc.modelCredential(c); err != nil || key != first {
		t.Fatal("key not retained")
	}
	leaky := c
	leaky.Model = first
	if _, err := svc.SaveAIModel(leaky, next, false); err == nil {
		t.Fatal("rotation allowed the old key in metadata")
	}
	c.BaseURL = "https://other.invalid/v1"
	if _, err = svc.SaveAIModel(c, "", false); !errors.Is(err, errModelKey) {
		t.Fatal("silently forwarded old key")
	}
	v.readOnly = true
	if _, err = svc.SaveAIModel(c, next, false); !errors.Is(err, errModelVault) {
		t.Fatal("failed write exposed secret or succeeded")
	}
	if err = svc.DeleteAIModel(c.ID); !errors.Is(err, errModelVault) {
		t.Fatal("failed delete")
	}
	saved, err := svc.ListAIModels()
	if err != nil || len(saved) != 1 || saved[0].BaseURL != cfg.BaseURL || saved[0].Model != "updated" || !strings.HasSuffix(v.entries[c.ID], first) {
		t.Fatal("failed write changed metadata or credential")
	}
	v.readOnly = false
	c, err = svc.SaveAIModel(c, next, false)
	if err != nil || len(v.entries) != 1 || !strings.HasSuffix(v.entries[c.ID], next) {
		t.Fatal("rotation failed")
	}
	if _, err := svc.modelCredential(saved[0]); !errors.Is(err, errModelKey) {
		t.Fatal("restored URL received rotated key")
	}
	exported, err := svc.ConfigurationBackup()
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListAIModels()
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{list, c, exported, svc.settings.Get(modelPrefix+c.ID, "")} {
		raw, err := json.Marshal(value)
		if err != nil || strings.Contains(string(raw), first) || strings.Contains(string(raw), next) {
			t.Fatal("leak")
		}
	}
	v.locked = true
	if err := svc.TestAIModel(t.Context(), c.ID, false); !errors.Is(err, errModelVault) {
		t.Fatal("locked vault not reported")
	}
	v.locked = false
	if err = svc.DeleteAIModel(c.ID); err != nil || len(v.entries) != 0 {
		t.Fatal("credential not deleted")
	}
	if _, err = svc.ResolveAIModel(c.ID, false); !errors.Is(err, errModelMissing) {
		t.Fatal("configuration not deleted")
	}
}

func TestAIModelValidation(t *testing.T) {
	svc, v := modelFixture(t)
	const key = "fixture-secret"
	for _, url := range []string{"http://external.invalid", "https://user:pass@example.invalid", "https://example.invalid/?key=secret", "https://example.invalid/#fragment", "https://example.invalid/" + key} {
		if _, err := svc.SaveAIModel(aimodel.Config{Provider: "custom", Model: "fixture", BaseURL: url}, key, false); err == nil {
			t.Fatal("invalid destination")
		}
	}
	if len(v.entries) != 0 {
		t.Fatal("unexpected write")
	}
	cfg, err := svc.SaveAIModel(aimodel.Config{Provider: "custom", BaseURL: "http://127.0.0.1:1234", Model: "fixture"}, key, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = svc.SaveAIModel(cfg, "", true)
	if err != nil || cfg.HasKey || len(v.entries) != 0 {
		t.Fatal("failed to clear optional key")
	}
}

func TestAIModelCapabilityAndCancel(t *testing.T) {
	svc, _ := modelFixture(t)
	var mode atomic.Int32
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid body")
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected credential")
		}
		switch mode.Load() {
		case 1:
			fmt.Fprintln(w, `{"message":{"content":"plain"},"done":true}`)
			return
		case 2:
			close(started)
			<-r.Context().Done()
			return
		}
		if len(req.Messages) == 1 {
			fmt.Fprintln(w, `{"message":{"tool_calls":[{"function":{"name":"get_test_code","arguments":{}}}]},"done":true}`)
		} else {
			fmt.Fprintf(w, `{"message":{"content":%q},"done":true}`, req.Messages[2].Content)
		}
	}))
	defer server.Close()
	c, err := svc.SaveAIModel(aimodel.Config{Provider: "ollama", BaseURL: server.URL, Model: "test", Tools: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	priceProbe := func() {
		t.Helper()
		policy, err := svc.GetAIPolicy()
		if err != nil {
			t.Fatal(err)
		}
		policy.Daily, policy.PerTask = "1", "1"
		policy.Rates[0].Input, policy.Rates[0].Output = "0", "0"
		if err := svc.SaveAIPolicy(policy); err != nil {
			t.Fatal(err)
		}
	}
	priceProbe()
	denied := func() {
		t.Helper()
		if _, err := svc.ResolveAIModel(c.ID, true); !errors.Is(err, aimodel.ErrTools) {
			t.Fatal("unauthorized tools")
		}
		if _, err := svc.ResolveAIModel(c.ID, false); err != nil {
			t.Fatal("question mode unavailable")
		}
	}
	denied()
	verify := func() {
		t.Helper()
		if err := svc.TestAIModel(t.Context(), c.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ResolveAIModel(c.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	verify()
	mode.Store(1)
	if err = svc.TestAIModel(t.Context(), c.ID, true); !errors.Is(err, aimodel.ErrTools) {
		t.Fatal("plain text accepted")
	}
	denied()
	mode.Store(0)
	verify()
	c.Model = "new"
	if _, err = svc.SaveAIModel(c, "", false); err != nil {
		t.Fatal(err)
	}
	denied()
	priceProbe()
	mode.Store(2)
	done := make(chan error, 1)
	go func() { done <- svc.TestAIModel(t.Context(), c.ID, true) }()
	defer svc.CancelAIModelTest(c.ID)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("probe did not start")
	}
	if err := svc.DeleteAIModel(c.ID); !errors.Is(err, errModelBusy) {
		t.Fatal("removed active model")
	}
	if _, err := svc.SaveAIModel(c, "", false); !errors.Is(err, errModelBusy) {
		t.Fatal("changed active model")
	}
	svc.CancelAIModelTest(c.ID)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "取消") {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not terminate")
	}
	denied()
}
