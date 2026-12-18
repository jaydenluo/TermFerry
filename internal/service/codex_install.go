package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/crypto/ssh"
)

// InstallCodex configures the connected account using its existing SSH session.
func (s *Service) InstallCodex(ctx context.Context, workspaceID, method, baseURL, apiKey, model string, progress func(string)) (string, error) {
	endpoint, err := url.Parse(strings.TrimSpace(baseURL))
	if (strings.TrimSpace(baseURL) != "" || method != "configure") && (err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "") {
		return "", fmt.Errorf("请输入有效的 HTTP 或 HTTPS API 地址")
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" || strings.ContainsAny(apiKey, "\r\n\x00") {
		return "", fmt.Errorf("请输入有效的 API Key")
	}
	if method != "official" && method != "npm" && method != "configure" {
		return "", fmt.Errorf("请选择安装方式")
	}
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return "", err
	}

	progress("检测 Linux 环境…")
	environment, err := runCodexInstallCommand(ctx, ws.conn, "uname -s; uname -m", "")
	if err != nil {
		return "", fmt.Errorf("读取服务器系统信息失败")
	}
	system := strings.Fields(environment)
	if len(system) != 2 || system[0] != "Linux" {
		return "", fmt.Errorf("此安装入口需要 Linux 服务器")
	}
	arch := system[1]
	if arch != "x86_64" && arch != "aarch64" {
		return "", fmt.Errorf("当前安装入口不支持架构 %s", arch)
	}

	configDir, err := codexConfigDir(ctx, ws)
	if err != nil {
		return "", err
	}
	staging := path.Join(configDir, ".termferry-"+uuid.NewString())
	installPrefix := path.Join(ws.sftp.HomeDir(), ".local")
	nodePath := codexNodePath(ws.sftp.HomeDir())
	binary := path.Join(installPrefix, "bin", "codex")
	q := quoteUserCommand
	release, err := acquireCodexConfigLock(ctx, ws.conn, configDir)
	if err != nil {
		return "", err
	}
	defer release()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = runCodexInstallCommand(cleanup, ws.conn, "rm -rf "+q(staging), "")
	}()
	if _, err := runCodexInstallCommand(ctx, ws.conn, "umask 077; mkdir "+q(staging), ""); err != nil {
		return "", fmt.Errorf("无法创建临时配置目录")
	}

	found, err := findCodex(ctx, ws)
	if err != nil {
		return "", err
	}
	if found != "" {
		binary = found
	} else {
		if method == "configure" {
			return "", fmt.Errorf("未找到已安装的 Codex")
		}
		if method == "npm" {
			if err := ensureCodexNode(ctx, ws, arch, staging, progress); err != nil {
				return "", err
			}
			progress("通过 npm 安装 Codex…")
			if err := runCodexInstaller(ctx, ws.conn, nodePath+"npm install --global --prefix "+q(installPrefix)+" --registry https://registry.npmjs.org --fetch-retries=1 --fetch-timeout=45000 @openai/codex"); err != nil {
				return "", fmt.Errorf("npm 安装失败，请检查服务器访问 npm 仓库的网络和当前用户目录权限: %w", err)
			}
			if err := linkCodexNodeLauncher(ctx, ws, installPrefix, staging, binary); err != nil {
				return "", err
			}
		} else {
			progress("运行 Codex 官方安装脚本…")
			if err := installCodexOfficial(ctx, ws, configDir, staging, path.Dir(binary)); err != nil {
				return "", err
			}
		}
	}
	version, err := runCodexInstallCommand(ctx, ws.conn, nodePath+q(binary)+" --version", "")
	if err != nil {
		return "", fmt.Errorf("Codex 无法在当前 Linux 环境运行（%s）", arch)
	}
	if method != "configure" {
		version, err = verifyCodexShell(ctx, ws, binary, progress)
		if err != nil {
			return "", err
		}
	}

	progress("保存 API 配置并验证登录…")
	configPath := path.Join(configDir, "config.toml")
	configText, err := runCodexInstallCommand(ctx, ws.conn, "if [ -e "+q(configPath)+" ]; then cat "+q(configPath)+"; fi", "")
	if err != nil {
		return "", fmt.Errorf("读取现有 Codex 配置失败")
	}
	config := map[string]any{}
	if err := toml.Unmarshal([]byte(configText), &config); err != nil {
		return "", fmt.Errorf("现有 Codex 配置格式无效")
	}
	if strings.TrimSpace(baseURL) != "" {
		providers, _ := config["model_providers"].(map[string]any)
		if providers == nil {
			providers = map[string]any{}
		}
		providers["termferry"] = map[string]any{
			"name": "TermFerry", "base_url": strings.TrimRight(endpoint.String(), "/"),
			"wire_api": "responses", "requires_openai_auth": true,
		}
		config["model_providers"] = providers
		config["model_provider"] = "termferry"
	}
	config["cli_auth_credentials_store"] = "file"
	if model = strings.TrimSpace(model); model != "" {
		config["model"] = model
	}
	content, err := toml.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("生成 Codex 配置失败")
	}
	stagedConfig := path.Join(staging, "config.toml")
	if _, err := runCodexInstallCommand(ctx, ws.conn, "umask 077; cat > "+q(stagedConfig), string(content)); err != nil {
		return "", fmt.Errorf("上传 Codex 配置失败: %w", err)
	}
	login := nodePath + "env CODEX_HOME=" + q(staging) + " " + q(binary) + " login "
	if _, err := runCodexInstallCommand(ctx, ws.conn, "umask 077; "+login+"--with-api-key", apiKey+"\n"); err != nil {
		return "", fmt.Errorf("Codex 写入 API Key 失败")
	}
	if _, err := runCodexInstallCommand(ctx, ws.conn, login+"status", ""); err != nil {
		return "", fmt.Errorf("Codex 登录状态验证失败")
	}
	backup := path.Join(configDir, "termferry-backup-"+uuid.NewString())
	script := `set -eu
umask 077
cd "$1"
mkdir "$3"
for tf_file in config.toml auth.json; do
  if [ -e "$tf_file" ]; then cp "$tf_file" "$3/$tf_file"; fi
  chmod 600 "$2/$tf_file"
done
mv "$2/auth.json" auth.json
if ! mv "$2/config.toml" config.toml; then
  if [ -f "$3/auth.json" ]; then mv "$3/auth.json" auth.json; else rm -f auth.json; fi
  exit 1
fi`
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Let the final config/auth replacement finish together once it starts.
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := runCodexInstallCommand(commit, ws.conn, "sh -c "+q(script)+" termferry "+q(configDir)+" "+q(staging)+" "+q(backup), ""); err != nil {
		return "", fmt.Errorf("保存 Codex 配置失败，请检查配置目录权限")
	}
	return strings.TrimSpace(version), nil
}

func codexConfigDir(ctx context.Context, ws *workspace) (string, error) {
	configDir := path.Join(ws.sftp.HomeDir(), ".codex")
	configLocation, err := runCodexInstallCommand(ctx, ws.conn, `printf '%s' "${CODEX_HOME:-}"`, "")
	if err != nil {
		return "", fmt.Errorf("读取 Codex 配置目录失败")
	}
	if configLocation != "" {
		configDir = configLocation
	}
	if !path.IsAbs(configDir) {
		return "", fmt.Errorf("Codex 配置目录必须是绝对路径")
	}
	return configDir, nil
}

func runCodexInstallCommand(ctx context.Context, conn *ssh.Client, command, input string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	session, err := conn.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	session.Stdin = strings.NewReader(input)
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	output, err := session.Output(command)
	return string(output), errors.Join(err, ctx.Err())
}

// Keep the installer in its own process group. EOF on the SSH input asks
// the watcher to terminate that group, including download subprocesses.
const codexInstallerSupervisor = `
command -v setsid >/dev/null 2>&1 || { echo 'setsid is required for cancellable installation' >&2; exit 1; }
exec 3<&0
setsid sh -c "$1" </dev/null 3<&- &
installer=$!
(
  IFS= read -r unused <&3 || :
  trap '' TERM
  if ! kill -TERM "-$installer" 2>/dev/null; then
    kill -TERM "$installer" 2>/dev/null || :
  fi
  sleep 2
  kill -KILL "-$installer" 2>/dev/null || :
) &
watcher=$!
wait "$installer"
result=$?
kill -TERM "$watcher" 2>/dev/null || :
wait "$watcher" 2>/dev/null || :
exit "$result"
`

func runCodexInstaller(ctx context.Context, conn *ssh.Client, command string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	input, err := session.StdinPipe()
	if err != nil {
		return err
	}
	q := quoteUserCommand
	done := make(chan error, 1)
	go func() {
		done <- session.Run("sh -c " + q(codexInstallerSupervisor) + " termferry " + q(command))
	}()
	select {
	case err := <-done:
		return errors.Join(err, ctx.Err())
	case <-ctx.Done():
		go func() { _ = input.Close() }()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
		return ctx.Err()
	}
}

func findCodex(ctx context.Context, ws *workspace) (string, error) {
	local := quoteUserCommand(path.Join(ws.sftp.HomeDir(), ".local/bin/codex"))
	found, err := runCodexInstallCommand(ctx, ws.conn, "if [ -x "+local+" ]; then printf '%s' "+local+"; else command -v codex || true; fi", "")
	if err != nil {
		return "", fmt.Errorf("检测已安装的 Codex 失败")
	}
	found = strings.TrimSpace(found)
	if path.IsAbs(found) {
		return found, nil
	}
	return "", nil
}

type CodexInstallation struct {
	Version     string `json:"version"`
	Source      string `json:"source"`
	CopyPatched *bool  `json:"copyPatched,omitempty"`
}

func (s *Service) GetCodexInstallation(ctx context.Context, workspaceID string) (CodexInstallation, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return CodexInstallation{}, err
	}
	binary, err := findCodex(ctx, ws)
	if err != nil || binary == "" {
		return CodexInstallation{}, err
	}
	quotedBinary := quoteUserCommand(binary)
	version, err := runCodexInstallCommand(ctx, ws.conn, codexNodePath(ws.sftp.HomeDir())+quotedBinary+" --version", "")
	if err != nil {
		return CodexInstallation{}, fmt.Errorf("检测到 Codex，但无法读取版本")
	}
	target, _ := runCodexInstallCommand(ctx, ws.conn, "readlink -f "+quotedBinary+" 2>/dev/null || readlink "+quotedBinary+" 2>/dev/null", "")
	installation := CodexInstallation{Version: strings.TrimSpace(version), Source: codexInstallationSource(binary, target)}
	if dir, err := codexConfigDir(ctx, ws); err == nil {
		if _, settings, err := readCodexCopyConfig(ctx, ws, dir); err == nil {
			patched := settings["alternate_screen"] == "never"
			installation.CopyPatched = &patched
		}
	}
	return installation, nil
}

func codexInstallationSource(binary, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		target = binary
	} else if !path.IsAbs(target) {
		target = path.Join(path.Dir(binary), target)
	}
	switch {
	case strings.Contains(target, "/node_modules/@openai/codex/"):
		return "npm"
	case strings.HasSuffix(target, "/.local/share/termferry/codex-npm"):
		return "npm"
	case strings.Contains(target, "/packages/standalone/"):
		return "official"
	default:
		return "unknown"
	}
}

func (s *Service) RemoveCodex(ctx context.Context, workspaceID string) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	binary, err := findCodex(ctx, ws)
	if err != nil || binary == "" {
		return err
	}

	prefix := path.Dir(path.Dir(binary))
	localPrefix := path.Join(ws.sftp.HomeDir(), ".local")
	script := `set -eu
tf_target=$(readlink "$1" 2>/dev/null || true)
case "$tf_target" in
  "$3/share/termferry/codex-npm")
    npm uninstall --global --prefix "$2" @openai/codex
    if [ "$(readlink "$1" 2>/dev/null || true)" = "$tf_target" ]; then rm -f "$1"; fi
    ;;
  */node_modules/@openai/codex/*)
    npm uninstall --global --prefix "$2" @openai/codex
    ;;
  *)
    [ "$2" = "$3" ] || exit 2
    rm -f "$1"
    case "$tf_target" in
      */packages/standalone/*)
        tf_companion="$(dirname "$1")/codex-code-mode-host"
        case "$(readlink "$tf_companion" 2>/dev/null || true)" in
          */packages/standalone/*) rm -f "$tf_companion" ;;
        esac
        ;;
    esac
    ;;
esac
[ ! -e "$1" ]`
	q := quoteUserCommand
	if _, err := runCodexInstallCommand(ctx, ws.conn, codexNodePath(ws.sftp.HomeDir())+"sh -c "+q(script)+" termferry "+q(binary)+" "+q(prefix)+" "+q(localPrefix), ""); err != nil {
		return fmt.Errorf("无法卸载此 Codex，请检查安装来源和当前用户权限")
	}
	return nil
}

const codexInstallerURL = "https://chatgpt.com/codex/install.sh"

// CanDownloadCodexInstaller checks the installer URL through the target server's SSH session.
func (s *Service) CanDownloadCodexInstaller(ctx context.Context, workspaceID string) (bool, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return false, err
	}
	command := "if command -v curl >/dev/null 2>&1; then " +
		"curl -fsSL --connect-timeout 3 --max-time 6 -o /dev/null " + quoteUserCommand(codexInstallerURL) +
		"; else wget -q -T 5 -t 1 -O /dev/null " + quoteUserCommand(codexInstallerURL) + "; fi"
	_, err = runCodexInstallCommand(ctx, ws.conn, command, "")
	return err == nil, nil
}

func installCodexOfficial(ctx context.Context, ws *workspace, configDir, staging, binDir string) error {
	q := quoteUserCommand
	installer := q(path.Join(staging, "install.sh"))
	download := "curl -fsSL --connect-timeout 8 --max-time 30 " + q(codexInstallerURL) + " -o " + installer +
		" || wget -q -T 15 -O " + installer + " " + q(codexInstallerURL)
	if _, err := runCodexInstallCommand(ctx, ws.conn, download, ""); err != nil {
		for _, source := range []string{codexInstallerURL, "https://raw.githubusercontent.com/openai/codex/rust-v0.174.0/scripts/install/install.sh"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
			if err != nil {
				return err
			}
			client := http.Client{Timeout: 12 * time.Second}
			response, err := client.Do(req)
			if err != nil {
				continue
			}
			content, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024))
			_ = response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && strings.HasPrefix(string(content), "#!") {
				if _, err := runCodexInstallCommand(ctx, ws.conn, "umask 077; cat > "+installer, string(content)); err != nil {
					return fmt.Errorf("上传官方安装脚本失败: %w", err)
				}
				goto downloaded
			}
		}
		return fmt.Errorf("服务器与本机均无法下载 Codex 官方安装脚本")
	}
downloaded:
	command := "env CODEX_NON_INTERACTIVE=1 CODEX_HOME=" + q(configDir) + " CODEX_INSTALL_DIR=" + q(binDir) + " sh " + installer
	if err := runCodexInstaller(ctx, ws.conn, "printf 'n\\n' | "+command); err != nil {
		return fmt.Errorf("官方安装脚本执行失败，请检查服务器到官方发布源的网络和系统依赖: %w", err)
	}
	return nil
}
