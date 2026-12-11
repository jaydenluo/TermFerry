package service

import (
	"context"
	"fmt"
	"path"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// SetCodexCopyPatch applies or removes the inline-mode setting.
func (s *Service) SetCodexCopyPatch(ctx context.Context, workspaceID string, enabled bool) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	dir, err := codexConfigDir(ctx, ws)
	if err != nil {
		return err
	}
	q := quoteUserCommand
	lock := path.Join(dir, ".termferry-install-lock")
	if _, err := runCodexInstallCommand(ctx, ws.conn, "umask 077; mkdir -p "+q(dir)+" && mkdir "+q(lock), ""); err != nil {
		return fmt.Errorf("无法锁定 Codex 配置目录，请检查权限或等待另一项安装结束")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = runCodexInstallCommand(cleanup, ws.conn, "rmdir "+q(lock), "")
	}()

	config, settings, err := readCodexCopyConfig(ctx, ws, dir)
	if err != nil {
		return err
	}
	if (settings["alternate_screen"] == "never") == enabled {
		return nil
	}
	action := "apply"
	if enabled {
		settings["alternate_screen"] = "never"
		config["tui"] = settings
	} else {
		action = "undo"
		previous, err := runCodexInstallCommand(ctx, ws.conn, "sh -c "+q(readCodexCopyBackup)+" termferry "+q(dir), "")
		if err != nil {
			return fmt.Errorf("读取现有 Codex 配置失败")
		}
		backup, err := parseCodexCopyConfig(previous)
		if err != nil {
			return err
		}
		previousTUI, _ := backup["tui"].(map[string]any)
		if mode, exists := previousTUI["alternate_screen"]; exists && mode != "never" {
			settings["alternate_screen"] = mode
		} else {
			delete(settings, "alternate_screen")
		}
		if len(settings) == 0 {
			delete(config, "tui")
		}
	}
	updated, err := toml.Marshal(config)
	if err != nil {
		return fmt.Errorf("生成 Codex 配置失败")
	}

	const save = `set -eu
umask 077
cd "$1"
temp=$(mktemp .termferry-copy-config.XXXXXX)
trap 'rm -f -- "$temp"' EXIT
cat > "$temp"
if [ "$2" = apply ]; then
  if [ -e config.toml ]; then
    cp config.toml .termferry-copy-original.toml
  else
    : > .termferry-copy-original.toml
  fi
fi
mv -fT -- "$temp" config.toml
if [ "$2" = undo ]; then
  rm -f -- .termferry-copy-original.toml
fi`
	if _, err := runCodexInstallCommand(ctx, ws.conn, "sh -c "+q(save)+" termferry "+q(dir)+" "+action, string(updated)); err != nil {
		return fmt.Errorf("保存 Codex 配置失败，请检查配置目录权限")
	}
	return nil
}

// Older TermFerry builds saved the original config with a random suffix.
const readCodexCopyBackup = `set -eu
cd "$1"
if [ -f .termferry-copy-original.toml ]; then
  cat .termferry-copy-original.toml
  exit
fi
latest=
for backup in config.toml.termferry-copy-backup.*; do
  [ -f "$backup" ] || continue
  if [ -z "$latest" ] || [ "$backup" -nt "$latest" ]; then
    latest=$backup
  fi
done
if [ -n "$latest" ]; then cat "$latest"; fi`

func readCodexCopyConfig(ctx context.Context, ws *workspace, dir string) (map[string]any, map[string]any, error) {
	configPath := quoteUserCommand(path.Join(dir, "config.toml"))
	content, err := runCodexInstallCommand(ctx, ws.conn, "if [ -e "+configPath+" ]; then cat "+configPath+"; fi", "")
	if err != nil {
		return nil, nil, fmt.Errorf("读取现有 Codex 配置失败")
	}
	config, err := parseCodexCopyConfig(content)
	if err != nil {
		return nil, nil, err
	}
	if tui, exists := config["tui"]; exists {
		if settings, ok := tui.(map[string]any); ok {
			return config, settings, nil
		}
		return nil, nil, fmt.Errorf("现有 Codex 配置格式无效")
	}
	return config, make(map[string]any), nil
}

func parseCodexCopyConfig(content string) (map[string]any, error) {
	config := make(map[string]any)
	if err := toml.Unmarshal([]byte(content), &config); err != nil {
		return nil, fmt.Errorf("现有 Codex 配置格式无效")
	}
	return config, nil
}
