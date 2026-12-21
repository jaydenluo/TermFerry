package localmcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type ClientConfig struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type Preview struct {
	Client   string `json:"client"`
	Path     string `json:"path"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Revision string `json:"revision"`
	Remove   bool   `json:"remove"`
}

func ConfigPath(client string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch client {
	case "codex":
		root := os.Getenv("CODEX_HOME")
		if root == "" {
			root = filepath.Join(home, ".codex")
		}
		return filepath.Join(root, "config.toml"), nil
	case "claude":
		root := os.Getenv("CLAUDE_CONFIG_DIR")
		if root == "" {
			root = home
		}
		return filepath.Join(root, ".claude.json"), nil
	case "cursor":
		return filepath.Join(home, ".cursor", "mcp.json"), nil
	default:
		return "", errors.New("Unknown MCP client")
	}
}

func Generic(config ClientConfig) string {
	data, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]ClientConfig{"termferry": config}}, "", "  ")
	return string(data)
}

// PreviewConfig exposes only the managed entry. Other settings (which can
// contain credentials) are preserved in the file and never shown in the UI.
func PreviewConfig(client, path string, config ClientConfig, remove bool) (Preview, error) {
	p, _, _, err := prepareConfig(client, path, config, remove)
	return p, err
}

func ApplyConfig(client, path string, config ClientConfig, remove bool, revision string) error {
	p, next, mode, err := prepareConfig(client, path, config, remove)
	if err != nil {
		return err
	}
	if p.Revision != revision {
		return errors.New("Client configuration changed. Preview again.")
	}
	return atomicWrite(path, next, mode, false)
}

func prepareConfig(client, path string, config ClientConfig, remove bool) (Preview, []byte, os.FileMode, error) {
	p := Preview{Client: client, Path: path, Remove: remove}
	mode := os.FileMode(0600)
	info, err := os.Lstat(path)
	var original []byte
	if err == nil {
		if !info.Mode().IsRegular() {
			return p, nil, mode, errors.New("Client configuration must be a regular file")
		}
		mode = info.Mode().Perm()
		original, err = os.ReadFile(path)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		return p, nil, mode, err
	}
	revision := sha256.Sum256(original)
	p.Revision = hex.EncodeToString(revision[:])
	var next []byte
	if client == "codex" {
		next, p.Before, p.After, err = editTOML(original, config, remove)
	} else if client == "claude" || client == "cursor" {
		next, p.Before, p.After, err = editJSON(original, config, remove, client == "claude")
	} else {
		err = errors.New("Unknown MCP client")
	}
	return p, next, mode, err
}

func editTOML(original []byte, config ClientConfig, remove bool) ([]byte, string, string, error) {
	var root map[string]any
	if err := toml.Unmarshal(original, &root); err != nil {
		return nil, "", "", err
	}
	servers, ok := root["mcp_servers"].(map[string]any)
	if root["mcp_servers"] != nil && !ok {
		return nil, "", "", errors.New("Invalid mcp_servers table")
	}
	_, exists := servers["termferry"]
	command, _ := json.Marshal(config.Command)
	args, _ := json.Marshal(config.Args)
	block := fmt.Sprintf("\n# TermFerry MCP begin\n[mcp_servers.termferry]\ncommand = %s\nargs = %s\n# TermFerry MCP end\n", command, args)
	if remove {
		if !exists || !bytes.Contains(original, []byte(block)) {
			return nil, "", "", errors.New("Managed TermFerry entry not found or changed")
		}
		next := bytes.Replace(original, []byte(block), nil, 1)
		var result map[string]any
		if err := toml.Unmarshal(next, &result); err != nil {
			return nil, "", "", err
		}
		delete(servers, "termferry")
		if len(servers) == 0 {
			delete(root, "mcp_servers")
			if m, ok := result["mcp_servers"].(map[string]any); ok && len(m) == 0 {
				delete(result, "mcp_servers")
			}
		}
		if !reflect.DeepEqual(root, result) {
			return nil, "", "", errors.New("Other TOML settings depend on the managed entry")
		}
		return next, strings.TrimSpace(block), "(removed)", nil
	}
	if exists {
		return nil, "", "", errors.New("TermFerry entry already exists; retract it first")
	}
	next := append(bytes.Clone(original), []byte(block)...)
	var result map[string]any
	if err := toml.Unmarshal(next, &result); err != nil {
		return nil, "", "", err
	}
	return next, "(absent)", strings.TrimSpace(block), nil
}

func editJSON(original []byte, config ClientConfig, remove, claude bool) ([]byte, string, string, error) {
	root := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(original)) != 0 {
		if err := json.Unmarshal(original, &root); err != nil {
			return nil, "", "", err
		}
		if root == nil {
			return nil, "", "", errors.New("Invalid client configuration")
		}
	}
	servers := map[string]json.RawMessage{}
	if raw := root["mcpServers"]; raw != nil {
		if err := json.Unmarshal(raw, &servers); err != nil {
			return nil, "", "", err
		}
		if servers == nil {
			return nil, "", "", errors.New("Invalid mcpServers object")
		}
	}
	entry := map[string]any{"command": config.Command, "args": config.Args}
	if claude {
		entry["type"] = "stdio"
	}
	encoded, _ := json.Marshal(entry)
	pretty, _ := json.MarshalIndent(map[string]any{"termferry": entry}, "", "  ")
	before, after := "(absent)", string(pretty)
	if existing, exists := servers["termferry"]; remove {
		var actual, want any
		_ = json.Unmarshal(existing, &actual)
		_ = json.Unmarshal(encoded, &want)
		if !exists || !reflect.DeepEqual(actual, want) {
			return nil, "", "", errors.New("Managed TermFerry entry not found or changed")
		}
		delete(servers, "termferry")
		before, after = after, "(removed)"
	} else {
		if exists {
			return nil, "", "", errors.New("TermFerry entry already exists; retract it first")
		}
		servers["termferry"] = encoded
	}
	root["mcpServers"], _ = json.Marshal(servers)
	next, err := json.MarshalIndent(root, "", "  ")
	return append(next, '\n'), before, after, err
}
