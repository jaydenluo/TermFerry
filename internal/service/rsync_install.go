package service

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"termferry/internal/filesync"
)

type RsyncDependency struct {
	ServerID   string `json:"serverId"`
	Label      string `json:"label"`
	System     string `json:"system"`
	Ready      bool   `json:"ready"`
	CanInstall bool   `json:"canInstall"`
	Command    string `json:"command"`
	Error      string `json:"error"`
}

var rsyncInstallMu sync.Mutex

// Only package managers already present on the machine are used.
const rsyncProbe = `printf '\nTERMFERRY_RSYNC\n'
uname -s
if [ -r /etc/os-release ]; then . /etc/os-release; printf '%s\n' "${PRETTY_NAME:-Linux}"; else uname -s; fi
if rsync --version 2>/dev/null | head -n 1 | grep -Eq 'version 3\.'; then echo ready; else echo missing; fi
manager=unknown
for pm in apt-get dnf yum apk pacman zypper brew; do
 if command -v "$pm" >/dev/null 2>&1; then manager="$pm"; break; fi
done
echo "$manager"
id -u
`

func rsyncInstallCommand(manager string) string {
	switch manager {
	case "apt-get":
		return "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y rsync"
	case "dnf", "yum":
		return manager + " install -y rsync"
	case "apk":
		return "apk add --no-cache rsync"
	case "pacman":
		return "pacman -S --needed --noconfirm rsync"
	case "zypper":
		return "zypper --non-interactive install rsync"
	case "brew":
		return "brew install rsync"
	}
	return ""
}

func localRsyncCommand(ctx context.Context, command string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	configureRsyncProcess(cmd)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *Service) rsyncDependency(ctx context.Context, serverID string, install bool, prompt AuthPrompt) (RsyncDependency, error) {
	result := RsyncDependency{ServerID: serverID, Label: "本机", System: runtime.GOOS}
	run := func(command string) (string, error) { return localRsyncCommand(ctx, command) }
	if serverID != "" {
		server, err := s.servers.Get(serverID)
		if err != nil {
			return result, err
		}
		result.Label = server.Alias + " (" + server.Host + ")"
		conn, _, _, err := s.dialWorkspace(server, "", prompt)
		if err != nil {
			return result, err
		}
		defer conn.Close()
		run = func(command string) (string, error) {
			session, err := conn.NewSession()
			if err != nil {
				return "", err
			}
			defer session.Close()
			stop := context.AfterFunc(ctx, func() { _ = session.Signal(ssh.SIGTERM); _ = session.Close() })
			defer stop()
			out, err := session.CombinedOutput(command)
			if ctx.Err() != nil {
				return string(out), ctx.Err()
			}
			return string(out), err
		}
	} else if runtime.GOOS == "windows" {
		_, err := filesync.FindRsync(ctx)
		result.Ready = err == nil
		result.Command = "setup-x86_64.exe -q -P rsync,openssh"
		result.Error = "请从 https://cygwin.com/setup-x86_64.exe 下载 Cygwin 安装器，安装 rsync 3.x 和 OpenSSH，将 Cygwin bin 目录加入 PATH 后重启 TermFerry。"
		return result, nil
	}
	// GUI apps on macOS may not inherit Homebrew's PATH.
	prefix := ""
	if serverID == "" {
		prefix = "export PATH=/opt/homebrew/bin:/usr/local/bin:/opt/local/bin:$PATH; "
	}
	out, err := run(prefix + rsyncProbe)
	if err != nil {
		return result, fmt.Errorf("检测 rsync 失败: %w", err)
	}
	_, values, found := strings.Cut(out, "TERMFERRY_RSYNC\n")
	fields := strings.Split(strings.TrimSpace(values), "\n")
	if !found || len(fields) < 5 {
		return result, fmt.Errorf("无法读取 rsync 环境信息")
	}
	result.System = strings.TrimSpace(fields[1])
	manager := strings.TrimSpace(fields[3])
	command := rsyncInstallCommand(manager)
	result.Ready = strings.TrimSpace(fields[2]) == "ready"
	if serverID == "" {
		_, err := filesync.FindRsync(ctx)
		result.Ready = err == nil
	}
	result.CanInstall = command != ""
	result.Command = command
	if command != "" && manager != "brew" && strings.TrimSpace(fields[4]) != "0" {
		result.Command = "sudo sh -c " + quoteUserCommand(command)
	}
	if command == "" {
		result.Command = "https://rsync.samba.org/download.html"
		result.Error = "未找到支持的包管理器，请安装 rsync 3.x 并确保它在 PATH 中。"
		if strings.TrimSpace(fields[0]) == "Darwin" {
			result.Command = "brew install rsync"
			result.Error = "请先从 https://brew.sh 安装 Homebrew，然后运行以下命令。"
		}
	}
	if !install || result.Ready || !result.CanInstall {
		return result, nil
	}
	invocation := command
	if manager != "brew" {
		invocation = "if [ \"$(id -u)\" = 0 ]; then sh -c " + quoteUserCommand(command) + "; else sudo -n sh -c " + quoteUserCommand(command) + "; fi"
	}
	output, installErr := run(prefix + invocation)
	if installErr != nil {
		detail := []rune(strings.TrimSpace(output))
		if len(detail) > 3000 {
			detail = detail[len(detail)-3000:]
		}
		result.Error = fmt.Sprintf("安装 rsync 失败: %v\n%s", installErr, string(detail))
		return result, nil
	}
	checked, err := run(prefix + "rsync --version")
	result.Ready = err == nil && strings.Contains(strings.SplitN(checked, "\n", 2)[0], "version 3.")
	if serverID == "" {
		_, err = filesync.FindRsync(ctx)
		result.Ready = err == nil
	}
	if !result.Ready {
		result.Error = "安装后未找到可用的 rsync 3.x，请按以下方法手动安装。"
	}
	return result, nil
}

func (s *Service) CheckFileSyncRsync(ctx context.Context, task filesync.Task, prompt AuthPrompt) ([]RsyncDependency, error) {
	if (task.Left.ServerID == "" && task.Right.ServerID == "") || (task.Transport != "rsync" && task.Transport != "direct") {
		return []RsyncDependency{}, nil
	}
	ids := []string{}
	if task.Transport == "rsync" {
		ids = append(ids, "")
	}
	for _, endpoint := range []filesync.Endpoint{task.Left, task.Right} {
		if endpoint.ServerID == "" {
			continue
		}
		if !slices.Contains(ids, endpoint.ServerID) {
			ids = append(ids, endpoint.ServerID)
		}
	}
	result := []RsyncDependency{}
	for _, id := range ids {
		dependency, err := s.rsyncDependency(ctx, id, false, prompt)
		if err != nil {
			return nil, err
		}
		if !dependency.Ready {
			result = append(result, dependency)
		}
	}
	return result, nil
}

func (s *Service) InstallFileSyncRsync(ctx context.Context, serverID string, prompt AuthPrompt) (RsyncDependency, error) {
	if !rsyncInstallMu.TryLock() {
		return RsyncDependency{}, fmt.Errorf("正在安装 rsync，请稍后重试")
	}
	defer rsyncInstallMu.Unlock()
	return s.rsyncDependency(ctx, serverID, true, prompt)
}
