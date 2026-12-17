package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

type DatabaseDockerNetwork struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type databaseDockerInspect struct {
	Running  bool   `json:"running"`
	Mode     string `json:"mode"`
	Networks map[string]struct {
		IPAddress         string
		GlobalIPv6Address string
	} `json:"networks"`
	Ports map[string][]struct {
		HostIP   string `json:"HostIp"`
		HostPort string `json:"HostPort"`
	} `json:"ports"`
}

func inspectDatabaseDocker(ctx context.Context, ws *workspace, containerID string) (databaseDockerInspect, error) {
	var inspect databaseDockerInspect
	if !dockerContainerID.MatchString(containerID) {
		return inspect, fmt.Errorf("Docker 容器 ID 无效")
	}
	const marker = "TERMFERRY_DATABASE_DOCKER\n"
	const fields = `{"running":{{json .State.Running}},"mode":{{json .HostConfig.NetworkMode}},"networks":{{json .NetworkSettings.Networks}},"ports":{{json .NetworkSettings.Ports}}}`
	command := "printf '\\n%s\\n' TERMFERRY_DATABASE_DOCKER; docker inspect --type container --format " +
		quoteUserCommand(fields) + " -- " + containerID
	output, err := readDockerOutput(ctx, ws.conn, command, 64<<10)
	if err != nil {
		return inspect, fmt.Errorf("无法检查 Docker 容器，请确认 SSH 用户有 Docker 权限且容器仍存在: %w", err)
	}
	_, payload, found := strings.Cut(output.Text, marker)
	if !found || output.Truncated || json.Unmarshal([]byte(payload), &inspect) != nil {
		return inspect, fmt.Errorf("Docker 容器网络信息不完整")
	}
	if !inspect.Running {
		return inspect, fmt.Errorf("数据库容器未运行")
	}
	return inspect, nil
}

func (inspect databaseDockerInspect) addresses() []DatabaseDockerNetwork {
	networks := []DatabaseDockerNetwork{}
	if inspect.Mode == "host" {
		return append(networks, DatabaseDockerNetwork{Name: "host", Address: "127.0.0.1"})
	}
	for name, network := range inspect.Networks {
		address := network.IPAddress
		if address == "" {
			address = network.GlobalIPv6Address
		}
		if _, err := netip.ParseAddr(address); err == nil {
			networks = append(networks, DatabaseDockerNetwork{Name: name, Address: address})
		}
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].Name < networks[j].Name })
	return networks
}

func (s *Service) DatabaseDockerNetworks(ctx context.Context, workspaceID, containerID string) ([]DatabaseDockerNetwork, error) {
	ws, err := s.getSSHConnection(workspaceID)
	if err != nil {
		return nil, err
	}
	inspect, err := inspectDatabaseDocker(ctx, ws, containerID)
	if err != nil {
		return nil, err
	}
	return inspect.addresses(), nil
}

func chooseDatabaseContainer(containers []DockerContainer, profile DatabaseProfile) (string, error) {
	var matches []string
	for _, container := range containers {
		if container.State != "running" {
			continue
		}
		if container.ID == profile.ContainerID &&
			(profile.ContainerName == "" || profile.ContainerName == container.Name) &&
			(profile.ComposeService == "" || profile.ComposeProject == container.Project && profile.ComposeService == container.Service) {
			return container.ID, nil
		}
		switch {
		case profile.ComposeService != "":
			if profile.ComposeProject == container.Project && profile.ComposeService == container.Service {
				matches = append(matches, container.ID)
			}
		case profile.ContainerName != "":
			if profile.ContainerName == container.Name {
				matches = append(matches, container.ID)
			}
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("未找到运行中的数据库容器")
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("找到多个数据库容器，请重新选择运行实例")
	}
}

func dockerDatabaseAddress(inspect databaseDockerInspect, network string, port int) (string, int, error) {
	networks := inspect.addresses()
	for _, address := range networks {
		if address.Name == network || network == "" && len(networks) == 1 {
			return address.Address, port, nil
		}
	}
	if network != "" {
		return "", 0, fmt.Errorf("选定的 Docker 网络不可用，请重新选择")
	}
	if len(networks) > 1 {
		return "", 0, fmt.Errorf("容器连接到多个 Docker 网络，请明确选择一个")
	}
	for _, binding := range inspect.Ports[strconv.Itoa(port)+"/tcp"] {
		if host, err := netip.ParseAddr(binding.HostIP); err == nil && (host.IsLoopback() || host.IsUnspecified()) {
			if host.IsUnspecified() {
				if host.Is4() {
					host = netip.MustParseAddr("127.0.0.1")
				} else {
					host = netip.IPv6Loopback()
				}
			}
			if mapped, err := strconv.Atoi(binding.HostPort); err == nil && mapped > 0 && mapped <= 65535 {
				return host.String(), mapped, nil
			}
		}
	}
	return "", 0, fmt.Errorf("容器没有可用的数据库网络地址，请检查自定义网络或选择已有的宿主机回环端口")
}
