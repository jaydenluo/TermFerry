package localmcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestClientConfigPreviewApplyRetract(t *testing.T) {
	config := ClientConfig{Command: "/isolated/Term Ferry", Args: []string{"--mcp-stdio", "/isolated/data"}}
	for _, client := range []string{"codex", "claude", "cursor"} {
		t.Run(client, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config")
			original := []byte(`{"other":{"keep":123},"mcpServers":{"other":{"command":"test"}}}`)
			if client == "codex" {
				original = []byte("# keep comment\nmodel = \"fixture\"\n[mcp_servers.other]\ncommand = \"test\"\n")
			}
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			preview, err := PreviewConfig(client, path, config, false)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(preview.After, "keep") || !strings.Contains(preview.After, config.Command) {
				t.Fatal(preview)
			}
			before, _ := os.ReadFile(path)
			if !bytes.Equal(before, original) {
				t.Fatal("preview wrote config")
			}
			if err = ApplyConfig(client, path, config, false, preview.Revision); err != nil {
				t.Fatal(err)
			}
			if _, err = PreviewConfig(client, path, config, false); err == nil {
				t.Fatal("overwrote existing registration")
			}
			remove, err := PreviewConfig(client, path, config, true)
			if err != nil {
				t.Fatal(err)
			}
			current, _ := os.ReadFile(path)
			if err = os.WriteFile(path, append(current, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			if err = ApplyConfig(client, path, config, true, remove.Revision); err == nil {
				t.Fatal("stale preview accepted")
			}
			remove, err = PreviewConfig(client, path, config, true)
			if err != nil {
				t.Fatal(err)
			}
			if err = ApplyConfig(client, path, config, true, remove.Revision); err != nil {
				t.Fatal(err)
			}
			final, _ := os.ReadFile(path)
			var a, b map[string]any
			if client == "codex" {
				if err = toml.Unmarshal(original, &a); err != nil {
					t.Fatal(err)
				}
				if err = toml.Unmarshal(final, &b); err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(final, []byte("# keep comment")) {
					t.Fatal("lost comment")
				}
			} else {
				_ = json.Unmarshal(original, &a)
				_ = json.Unmarshal(final, &b)
			}
			x, _ := json.Marshal(a)
			y, _ := json.Marshal(b)
			if !bytes.Equal(x, y) {
				t.Fatalf("unrelated settings changed: %s vs %s", x, y)
			}
		})
	}
}
