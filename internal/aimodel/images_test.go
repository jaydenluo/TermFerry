package aimodel

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentImageProtocols(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	raw := base64.StdEncoding.EncodeToString(data.Bytes())
	url := "data:image/png;base64," + raw
	images, err := ParseAgentImages([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"https://example.invalid/img"}, {url, url, url, url, url}, {strings.Replace(url, "png", "jpeg", 1)}, {url[:len(url)-8]}, {"data:image/png;base64,eA=="}} {
		if _, err := ParseAgentImages(bad); err == nil {
			t.Fatal("accepted invalid image")
		}
	}
	for _, provider := range []string{"custom", "openai", "anthropic", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Messages []json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
					t.Error("missing messages")
					return
				}
				user := string(body.Messages[len(body.Messages)-1])
				expected := map[string]string{
					"ollama":    `"images":["` + raw + `"]`,
					"anthropic": `"source":{"data":"` + raw + `","media_type":"image/png","type":"base64"}`,
				}[provider]
				if expected == "" {
					expected = `"image_url":{"url":"` + url + `"}`
				}
				if !strings.Contains(user, expected) || !strings.Contains(user, "visual fixture") {
					t.Error("wrong visual message")
				}
				writeText(w, provider, "ok")
			}))
			defer server.Close()
			cfg := Config{Provider: provider, BaseURL: server.URL, Model: "fixture", HasKey: true}
			meter := func(_, _ int64) (func(Usage) error, error) { return func(Usage) error { return nil }, nil }
			turn, err := RunAgentTurn(t.Context(), cfg, "fixture", "test", "visual fixture", false, nil, images, meter)
			if err != nil || turn.Text != "ok" {
				t.Fatalf("%+v %v", turn, err)
			}
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer server.Close()
	meter := func(_, _ int64) (func(Usage) error, error) { return func(Usage) error { return nil }, nil }
	_, err = RunAgentTurn(t.Context(), Config{Provider: "custom", BaseURL: server.URL, Model: "fixture"}, "", "", "image", false, nil, images, meter)
	if !errors.Is(err, errImageRequest) {
		t.Fatalf("missing useful rejection: %v", err)
	}
}
