package service

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"
)

const codexShellCheck = `
tf_shell=${SHELL:-/bin/sh}
case "${tf_shell##*/}" in
  bash|zsh) "$tf_shell" -ic 'command codex --version' </dev/null || exit $? ;;
esac
"$tf_shell" -ilc 'command codex --version' </dev/null
`

const repairCodexShellPath = `
set -eu
tf_add_path() {
  if [ -e "$1" ] && grep -Fqx -- "$2" "$1"; then
    return
  fi
  printf '\n# TermFerry Codex PATH\n%s\n' "$2" >> "$1"
}

tf_shell=${SHELL:-/bin/sh}
case "${tf_shell##*/}" in
  bash)
    tf_profile="$1/.profile"
    for tf_file in "$1/.bash_profile" "$1/.bash_login"; do
      if [ -r "$tf_file" ]; then
        tf_profile="$tf_file"
        break
      fi
    done
    tf_add_path "$1/.bashrc" "$2"
    tf_add_path "$tf_profile" "$2"
    ;;
  zsh)
    tf_zdotdir=$("$tf_shell" -c 'printf "%s" "${ZDOTDIR:-$HOME}"')
    [ -n "$tf_zdotdir" ]
    tf_add_path "$tf_zdotdir/.zshrc" "$2"
    tf_add_path "$tf_zdotdir/.zlogin" "$2"
    ;;
  sh|dash|ash|ksh)
    tf_add_path "$1/.profile" "$2"
    ;;
  *)
    exit 1
    ;;
esac
`

func verifyCodexShell(ctx context.Context, ws *workspace, binary string, progress func(string)) (string, error) {
	check := func() (string, error) {
		probe, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		output, err := runCodexInstallCommand(probe, ws.conn, codexShellCheck, "")
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(output, "\n") {
			if version := strings.TrimSpace(line); strings.HasPrefix(version, "codex-cli ") {
				return version, nil
			}
		}
		return "", fmt.Errorf("未收到 Codex 版本信息")
	}

	progress("正在检查终端中的 codex 命令…")
	if version, err := check(); err == nil {
		return version, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	progress("正在修复终端 PATH 并重新验证…")
	q := quoteUserCommand
	dir := path.Dir(binary)
	// Quote the exact directory both in the profile and in the SSH command.
	addPath := "case \":$PATH:\" in *:" + q(dir) + ":*) ;; *) export PATH=" + q(dir) + ":\"$PATH\" ;; esac"
	command := "sh -c " + q(repairCodexShellPath) + " termferry " + q(ws.sftp.HomeDir()) + " " + q(addPath)
	if _, err := runCodexInstallCommand(ctx, ws.conn, command, ""); err != nil {
		return "", fmt.Errorf("无法修复当前 Shell 的 Codex PATH，请检查 Shell 类型和启动文件权限")
	}
	if version, err := check(); err == nil {
		return version, nil
	}
	return "", fmt.Errorf("已写入 Codex PATH，但新终端仍无法运行 codex --version")
}

func (s *Service) RepairCodexCommand(ctx context.Context, workspaceID string, progress func(string)) (string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	binary, err := findCodex(ctx, ws)
	if err != nil {
		return "", err
	}
	if binary == "" {
		return "", fmt.Errorf("未找到已安装的 Codex")
	}
	return verifyCodexShell(ctx, ws, binary, progress)
}
