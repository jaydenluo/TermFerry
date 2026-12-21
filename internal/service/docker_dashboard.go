package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

const dockerListFormat = `{"id":{{json .ID}},"name":{{json .Names}},"image":{{json .Image}},"state":{{json .State}},"project":{{json (.Label "com.docker.compose.project")}},"service":{{json (.Label "com.docker.compose.service")}},"ports":{{json .Ports}},"status":{{json .Status}}}`
const dockerListMarker = "TERMFERRY_DOCKER_CONTAINERS\n"

var dockerContainerListCommand = "printf '\\n%s\\n' TERMFERRY_DOCKER_CONTAINERS; docker ps -a --no-trunc --format " + quoteUserCommand(dockerListFormat)

var dockerContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type DockerContainer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Project string `json:"project"`
	Service string `json:"service"`
	Ports   string `json:"ports"`
	Status  string `json:"status"`
	Health  string `json:"health"`
}

type DockerLogSnapshot struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

func (s *Service) ListDockerContainers(ctx context.Context, workspaceID string) ([]DockerContainer, error) {
	ws, err := s.getSSHConnection(workspaceID)
	if err != nil {
		return nil, err
	}
	return listDockerContainers(ctx, ws.conn)
}

func listDockerContainers(ctx context.Context, conn *ssh.Client) ([]DockerContainer, error) {
	// A marker separates shell startup output from the formatted Docker records.
	output, err := readDockerOutput(ctx, conn, dockerContainerListCommand, 4<<20)
	if err != nil {
		return nil, fmt.Errorf("无法读取 Docker 容器: %w", err)
	}
	_, list, found := strings.Cut(output.Text, dockerListMarker)
	if output.Truncated || !found {
		return nil, fmt.Errorf("Docker 容器列表不完整")
	}
	return parseDockerContainers(list)
}

func parseDockerContainers(list string) ([]DockerContainer, error) {
	containers := make([]DockerContainer, 0)
	scanner := bufio.NewScanner(strings.NewReader(list))
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var container DockerContainer
		if err := json.Unmarshal(scanner.Bytes(), &container); err != nil || !dockerContainerID.MatchString(container.ID) {
			return nil, fmt.Errorf("Docker 容器列表格式无效")
		}
		// The human-readable status includes health information on older versions of the Docker CLI.
		switch {
		case strings.Contains(container.Status, "(healthy)"):
			container.Health = "healthy"
		case strings.Contains(container.Status, "(unhealthy)"):
			container.Health = "unhealthy"
		case strings.Contains(container.Status, "(health: starting)"):
			container.Health = "starting"
		}
		containers = append(containers, container)
	}
	return containers, scanner.Err()
}

func (s *Service) GetDockerContainerLogs(ctx context.Context, workspaceID, containerID string) (DockerLogSnapshot, error) {
	if !dockerContainerID.MatchString(containerID) {
		return DockerLogSnapshot{}, fmt.Errorf("Docker 容器 ID 无效")
	}
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return DockerLogSnapshot{}, err
	}
	const marker = "TERMFERRY_DOCKER_LOGS\n"
	// Keep container stdout and stderr in order on one SSH channel.
	command := "printf '\\n%s\\n' TERMFERRY_DOCKER_LOGS; docker logs --timestamps --tail 200 -- " + containerID + " 2>&1"
	output, err := readDockerOutput(ctx, ws.conn, command, 256<<10)
	if err != nil {
		return DockerLogSnapshot{}, fmt.Errorf("无法读取 Docker 日志: %w", err)
	}
	if !output.Truncated {
		_, logs, found := strings.Cut(output.Text, marker)
		if !found {
			return DockerLogSnapshot{}, fmt.Errorf("无法读取 Docker 日志")
		}
		output.Text = logs
	}
	return output, nil
}

func readDockerOutput(ctx context.Context, conn *ssh.Client, command string, limit int, onLine ...func(string)) (DockerLogSnapshot, error) {
	session, err := conn.NewSession()
	if err != nil {
		return DockerLogSnapshot{}, err
	}
	defer session.Close()
	stop := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stop()
	output := dockerOutputBuffer{limit: limit}
	stderr := dockerOutputBuffer{limit: 2048}
	session.Stdout = &output
	if len(onLine) > 0 && onLine[0] != nil {
		session.Stdout = io.MultiWriter(&output, &dockerOutputLines{onLine: onLine[0]})
	}
	session.Stderr = &stderr
	if err := session.Run(command); err != nil {
		if ctx.Err() != nil {
			return DockerLogSnapshot{}, ctx.Err()
		}
		detail := strings.TrimSpace(string(stderr.data))
		if detail == "" {
			detail = strings.TrimSpace(string(output.data))
			if _, after, found := strings.Cut(detail, "TERMFERRY_DOCKER_LOGS\n"); found {
				detail = after
			}
		}
		if len(detail) > 2048 {
			detail = detail[len(detail)-2048:]
		}
		if detail != "" {
			return DockerLogSnapshot{}, errors.New(strings.ToValidUTF8(detail, "�"))
		}
		return DockerLogSnapshot{}, err
	}
	return DockerLogSnapshot{Text: strings.ToValidUTF8(string(output.data), "�"), Truncated: output.truncated}, nil
}

type dockerOutputBuffer struct {
	data      []byte
	limit     int
	truncated bool
}

func (b *dockerOutputBuffer) Write(value []byte) (int, error) {
	size := len(value)
	if excess := len(b.data) + size - b.limit; excess > 0 {
		b.truncated = true
		if excess >= len(b.data) {
			value = value[excess-len(b.data):]
			b.data = b.data[:0]
		} else {
			b.data = b.data[:copy(b.data, b.data[excess:])]
		}
	}
	b.data = append(b.data, value...)
	return size, nil
}

// dockerOutputLines forwards complete stdout lines and bounds the pending line.
type dockerOutputLines struct {
	pending dockerOutputBuffer
	onLine  func(string)
}

func (w *dockerOutputLines) Write(data []byte) (int, error) {
	size := len(data)
	w.pending.limit = 1024
	for len(data) > 0 {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		_, _ = w.pending.Write(line)
		if !complete {
			break
		}
		if !w.pending.truncated {
			w.onLine(string(w.pending.data))
		}
		w.pending.data = w.pending.data[:0]
		w.pending.truncated = false
		data = rest
	}
	return size, nil
}
