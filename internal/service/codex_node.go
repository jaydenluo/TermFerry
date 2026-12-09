package service

import (
	"context"
	"fmt"
	"path"
)

func codexNodeDir(home string) string {
	return path.Join(home, ".local/share/termferry/node-v22.23.5")
}

func codexNodePath(home string) string {
	return "export PATH=" + quoteUserCommand(path.Join(codexNodeDir(home), "bin")) + ":\"$PATH\"; "
}

const checkCodexNode = `node -e 'process.exit(Number(process.versions.node.split(".")[0]) < 16 ? 1 : 0)' >/dev/null 2>&1 && npm --version >/dev/null 2>&1`

func ensureCodexNode(ctx context.Context, ws *workspace, arch, staging string, progress func(string)) error {
	home := ws.sftp.HomeDir()
	check := codexNodePath(home) + checkCodexNode
	if _, err := runCodexInstallCommand(ctx, ws.conn, check, ""); err == nil {
		return nil
	}
	progress("正在自动安装 Node.js 和 npm…")

	platform := "x64"
	checksum := "c54118104acc524633b5abe106bbf44a53126ec8b4e5fa105cb92b5d7de8a1a1"
	if arch == "aarch64" {
		platform = "arm64"
		checksum = "8bd3dc69eee8f3f226315a80d7d1d4faccf217a4c8fae500168ac2e38f3bdba3"
	}
	nodeDir := codexNodeDir(home)
	asset := path.Base(nodeDir) + "-linux-" + platform + ".tar.gz"
	download := "https://nodejs.org/dist/v22.23.5/" + asset
	script := `set -eu
tf_root() {
  if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n -- "$@"; fi
}
tf_packages() {
  if command -v apk >/dev/null; then
    tf_root apk add --no-cache nodejs npm
  elif command -v apt-get >/dev/null; then
    tf_root apt-get update && tf_root env DEBIAN_FRONTEND=noninteractive apt-get install -y nodejs npm
  elif command -v dnf >/dev/null; then
    tf_root dnf install -y nodejs npm
  elif command -v yum >/dev/null; then
    tf_root yum install -y nodejs npm
  elif command -v zypper >/dev/null; then
    tf_root zypper --non-interactive install nodejs npm
  elif command -v pacman >/dev/null; then
    tf_root pacman -S --needed --noconfirm nodejs npm
  else
    return 1
  fi
}
tf_portable() {
  tf_archive="$1/node.tar.gz"
  tf_unpack="$1/node"
  (curl -fsSL --connect-timeout 8 --max-time 90 "$2" -o "$tf_archive" ||
    wget -q -T 15 -O "$tf_archive" "$2") || return 1
  printf '%s  %s\n' "$3" "$tf_archive" | sha256sum -c - >/dev/null || return 1
  mkdir "$tf_unpack" && tar -xzf "$tf_archive" -C "$tf_unpack" --strip-components=1 || return 1
  PATH="$tf_unpack/bin:$PATH" sh -c "$5" || return 1
  mkdir -p "$(dirname "$4")" || return 1
  if [ ! -e "$4" ]; then
    mv -T "$tf_unpack" "$4" || [ -d "$4" ] || return 1
  fi
  PATH="$4/bin:$PATH" sh -c "$5"
}
if [ -f /etc/alpine-release ]; then
  tf_packages && sh -c "$5" && exit 0
fi
tf_portable "$@" && exit 0
tf_packages && sh -c "$5"`
	q := quoteUserCommand
	command := "sh -c " + q(script) + " termferry " + q(staging) + " " + q(download) + " " +
		q(checksum) + " " + q(nodeDir) + " " + q(checkCodexNode)
	if _, err := runCodexInstallCommand(ctx, ws.conn, command, ""); err != nil {
		return fmt.Errorf("Node.js 和 npm 自动安装失败，请检查服务器的下载网络及软件包安装权限: %w", err)
	}
	if _, err := runCodexInstallCommand(ctx, ws.conn, check, ""); err != nil {
		return fmt.Errorf("Node.js 和 npm 安装后验证失败: %w", err)
	}
	return nil
}

// Keep npm's JS entry point runnable from shells that don't have the managed Node on PATH.
func linkCodexNodeLauncher(ctx context.Context, ws *workspace, prefix, staging, binary string) error {
	q := quoteUserCommand
	node := path.Join(codexNodeDir(ws.sftp.HomeDir()), "bin/node")
	entry := path.Join(prefix, "lib/node_modules/@openai/codex/bin/codex.js")
	launcher := path.Join(prefix, "share/termferry/codex-npm")
	content := "#!/bin/sh\n" + codexNodePath(ws.sftp.HomeDir()) + "exec " + q(node) + " " + q(entry) + " \"$@\"\n"
	temp := path.Join(staging, "codex-npm")
	link := path.Join(staging, "codex-link")
	command := "if [ -x " + q(node) + " ]; then " +
		"umask 022; printf '%s' " + q(content) + " > " + q(temp) +
		" && chmod 755 " + q(temp) + " && mv -f " + q(temp) + " " + q(launcher) +
		" && ln -s " + q(launcher) + " " + q(link) + " && mv -fT " + q(link) + " " + q(binary) + "; fi"
	if _, err := runCodexInstallCommand(ctx, ws.conn, command, ""); err != nil {
		return fmt.Errorf("配置 Codex 的 Node.js 启动路径失败: %w", err)
	}
	return nil
}
