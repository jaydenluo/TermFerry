package service

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed docker_install.sh
var dockerInstallScript string

type DockerInstallation struct {
	System         string `json:"system"`
	EngineVersion  string `json:"engineVersion"`
	ComposeVersion string `json:"composeVersion"`
	Running        bool   `json:"running"`
	UserAccess     bool   `json:"userAccess"`
	Action         string `json:"action"`
	Blocker        string `json:"blocker"`
}

func (s *Service) GetDockerInstallation(ctx context.Context, workspaceID string) (DockerInstallation, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return DockerInstallation{}, err
	}
	return probeDocker(ctx, ws)
}

func probeDocker(ctx context.Context, ws *workspace) (DockerInstallation, error) {
	out, err := runCodexInstallCommand(ctx, ws.conn, "sh -s -- probe", dockerInstallScript)
	if err != nil {
		return DockerInstallation{}, fmt.Errorf("无法检测 Docker: %w", err)
	}
	// The script prints one field per line after the marker, allowing for SSH shell banners.
	_, fields, found := strings.Cut(out, "TERMFERRY_DOCKER_STATUS\n")
	values := strings.Split(fields, "\n")
	if !found || len(values) < 8 {
		return DockerInstallation{}, fmt.Errorf("无法读取 Docker 状态")
	}
	return DockerInstallation{
		System: values[0], EngineVersion: values[1], ComposeVersion: values[2],
		Running: values[3] == "yes", UserAccess: values[4] == "yes",
		Action: values[5], Blocker: values[6],
	}, nil
}

func (s *Service) InstallDocker(ctx context.Context, workspaceID string) (DockerInstallation, error) {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return DockerInstallation{}, err
	}
	if !ws.dockerMu.TryLock() {
		return DockerInstallation{}, fmt.Errorf("此工作台正在安装 Docker")
	}
	defer ws.dockerMu.Unlock()

	// Inspect the server again so another installer can complete between opening the dialog and clicking Install.
	before, err := probeDocker(ctx, ws)
	if err != nil {
		return DockerInstallation{}, err
	}
	if before.Blocker != "" {
		return DockerInstallation{}, fmt.Errorf("%s", before.Blocker)
	}
	if before.Action == "" {
		return before, nil
	}
	command := "sh -s -- " + quoteUserCommand(before.Action)
	if before.Running {
		command += " running"
	}
	out, err := runCodexInstallCommand(ctx, ws.conn, "if [ \"$(id -u)\" = 0 ]; then "+command+"; else sudo -n -- "+command+"; fi 2>&1", dockerInstallScript)
	if err != nil {
		detail := []rune(strings.TrimSpace(out))
		if len(detail) > 3000 {
			detail = detail[len(detail)-3000:]
		}
		if len(detail) == 0 {
			return DockerInstallation{}, fmt.Errorf("Docker 操作失败: %w", err)
		}
		return DockerInstallation{}, fmt.Errorf("Docker 操作失败: %s", string(detail))
	}
	after, err := probeDocker(ctx, ws)
	if err != nil {
		return DockerInstallation{}, err
	}
	if after.EngineVersion == "" || after.ComposeVersion == "" || !after.Running {
		return DockerInstallation{}, fmt.Errorf("Docker 或 Compose 安装后未通过检查")
	}
	return after, nil
}
