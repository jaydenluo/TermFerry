package service

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

//go:embed docker_mirrors.sh
var dockerMirrorsScript string

func (s *Service) GetDockerMirrors(ctx context.Context, workspaceID string) ([]string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	_, _, mirrors, err := readDockerMirrors(ctx, ws)
	return mirrors, err
}

func (s *Service) SetDockerMirrors(ctx context.Context, workspaceID string, addresses []string) ([]string, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if !ws.dockerMu.TryLock() {
		return nil, fmt.Errorf("此工作台正在执行 Docker 操作")
	}
	defer ws.dockerMu.Unlock()

	mirrors, err := normalizeDockerMirrors(addresses)
	if err != nil {
		return nil, err
	}
	snapshot, config, _, err := readDockerMirrors(ctx, ws)
	if err != nil {
		return nil, err
	}
	expected, _ := json.Marshal(mirrors)
	// An explicit empty list preserves the user's choice to connect directly to Docker Hub.
	config["registry-mirrors"] = expected
	payload, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	// Pass the config through stdin so other daemon settings never appear in command arguments.
	script := dockerMirrorsScript + "\napply_mirrors " + quoteUserCommand(snapshot) + " " +
		quoteUserCommand(string(expected)) + " <<'TERMFERRY_DOCKER_CONFIG'\n" + string(payload) + "\nTERMFERRY_DOCKER_CONFIG\n"
	command := "if [ \"$(id -u)\" = 0 ]; then sh -s; else sudo -n -- sh -s; fi 2>&1"
	output, err := runCodexInstallCommand(ctx, ws.conn, command, script)
	if err != nil {
		detail := strings.TrimSpace(output)
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("无法应用 Docker 镜像源: %s", detail)
	}
	return mirrors, nil
}

func readDockerMirrors(ctx context.Context, ws *workspace) (string, map[string]json.RawMessage, []string, error) {
	script := dockerMirrorsScript + "\nread_mirror_config\n"
	command := "sh -s"
	out, err := runCodexInstallCommand(ctx, ws.conn, command, script)
	if err != nil {
		out, err = runCodexInstallCommand(ctx, ws.conn, "sudo -n -- "+command, script)
	}
	if err != nil {
		return "", nil, nil, fmt.Errorf("无法读取 Docker 镜像源: %w", err)
	}
	config := make(map[string]json.RawMessage)
	var mirrors []string
	if strings.HasSuffix(out, "TERMFERRY_MIRRORS_ABSENT\n") {
		return "absent", config, mirrors, nil
	}
	_, raw, found := strings.Cut(out, "TERMFERRY_MIRRORS_PRESENT\n")
	if !found || json.Unmarshal([]byte(raw), &config) != nil || config == nil {
		return "", nil, nil, fmt.Errorf("无法读取 Docker daemon.json，请检查配置文件")
	}
	if value := config["registry-mirrors"]; value != nil && json.Unmarshal(value, &mirrors) != nil {
		return "", nil, nil, fmt.Errorf("Docker 配置中的镜像源格式无效")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), config, mirrors, nil
}

func normalizeDockerMirrors(addresses []string) ([]string, error) {
	mirrors := make([]string, 0, len(addresses))
	seen := make(map[string]bool)
	for i, address := range addresses {
		mirror, err := url.Parse(strings.TrimSpace(address))
		if err != nil || (mirror.Scheme != "http" && mirror.Scheme != "https") ||
			mirror.Hostname() == "" || mirror.User != nil || mirror.ForceQuery ||
			mirror.RawQuery != "" || strings.Contains(address, "#") {
			return nil, fmt.Errorf("第 %d 个镜像源须为有效的 HTTP 或 HTTPS 地址", i+1)
		}
		// Docker adds a trailing slash when loading registry mirrors.
		canonical := strings.TrimRight(mirror.String(), "/") + "/"
		if !seen[canonical] {
			mirrors = append(mirrors, canonical)
			seen[canonical] = true
		}
	}
	return mirrors, nil
}
