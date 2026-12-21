package sshx

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

//go:embed agent_process.py
var agentProcessScript string

const AgentOutputLimit = 32768

var ErrAgentPersistenceUnavailable = errors.New("remote persistence requires Python 3 and POSIX process sessions")

type AgentProcessRequest struct {
	Operation    string `json:"operation"`
	ID           string `json:"id"`
	CommandID    string `json:"commandId,omitempty"`
	Command      string `json:"command,omitempty"`
	Interactive  bool   `json:"interactive,omitempty"`
	InputID      string `json:"inputId,omitempty"`
	Input        string `json:"input,omitempty"`
	EndInput     bool   `json:"endInput,omitempty"`
	OutputLimit  int    `json:"outputLimit,omitempty"`
	TTL          int64  `json:"ttl,omitempty"`
	StdoutOffset int64  `json:"stdoutOffset"`
	StderrOffset int64  `json:"stderrOffset"`
}

type AgentProcessResult struct {
	Status       string `json:"status"`
	ExitCode     *int   `json:"exitCode,omitempty"`
	Stdout       string `json:"stdout"`
	Stderr       string `json:"stderr"`
	StdoutOffset int64  `json:"stdoutOffset"`
	StderrOffset int64  `json:"stderrOffset"`
	Truncated    bool   `json:"truncated"`
	InputReady   bool   `json:"inputReady,omitempty"`
}

type agentCapture struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

func (b *agentCapture) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(p), b.limit-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

// RunAgentCommand uses an isolated SSH exec channel with independently bounded streams.
func RunAgentCommand(ctx context.Context, conn *ssh.Client, command string, limit int) (AgentProcessResult, error) {
	if limit <= 0 || limit > AgentOutputLimit {
		limit = AgentOutputLimit
	}
	return captureAgentCommand(ctx, conn, command, limit)
}

func captureAgentCommand(ctx context.Context, conn *ssh.Client, command string, limit int) (AgentProcessResult, error) {
	if conn == nil {
		return AgentProcessResult{Status: "unknown"}, errors.New("SSH connection unavailable")
	}
	if err := ctx.Err(); err != nil {
		return AgentProcessResult{Status: "unknown"}, err
	}
	out, stderr := &agentCapture{limit: limit}, &agentCapture{limit: limit}
	done := make(chan error, 1)
	go func() {
		session, err := conn.NewSession()
		if err != nil {
			done <- err
			return
		}
		defer session.Close()
		if err = ctx.Err(); err != nil {
			done <- err
			return
		}
		stop := context.AfterFunc(ctx, func() { _ = session.Close() })
		defer stop()
		session.Stdout, session.Stderr = out, stderr
		done <- session.Run(command)
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		return AgentProcessResult{Status: "unknown"}, ctx.Err()
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	stderr.mu.Lock()
	defer stderr.mu.Unlock()
	result := AgentProcessResult{Status: "exited", Stdout: string(out.data), Stderr: string(stderr.data), Truncated: out.truncated || stderr.truncated}
	code := 0
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitStatus()
		err = nil
	}
	if err != nil {
		result.Status = "unknown"
		return result, err
	}
	result.ExitCode = &code
	return result, nil
}

func AgentProcess(ctx context.Context, conn *ssh.Client, request AgentProcessRequest) (AgentProcessResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	payload, err := json.Marshal(request)
	if err != nil {
		return AgentProcessResult{}, err
	}
	script := base64.StdEncoding.EncodeToString([]byte(agentProcessScript))
	// Base64 alphabet is safe in single-quoted shell arguments.
	command := "command -v python3 >/dev/null 2>&1 && python3 -c 'import fcntl, os; assert hasattr(os, \"setsid\")' 2>/dev/null || exit 127; python3 -c 'import base64,sys;exec(base64.b64decode(sys.argv[1]))' '" + script + "' '" + base64.StdEncoding.EncodeToString(payload) + "'"
	captured, err := captureAgentCommand(ctx, conn, command, 512*1024)
	if err != nil {
		return AgentProcessResult{Status: "unknown"}, err
	}
	if captured.ExitCode == nil || *captured.ExitCode != 0 || captured.Truncated {
		if captured.ExitCode != nil && *captured.ExitCode == 127 {
			return AgentProcessResult{Status: "unknown"}, ErrAgentPersistenceUnavailable
		}
		return AgentProcessResult{Status: "unknown"}, errors.New("remote persistence protocol failed; query original process ID before taking further action")
	}
	var result AgentProcessResult
	if err = json.Unmarshal([]byte(captured.Stdout), &result); err != nil {
		return AgentProcessResult{Status: "unknown"}, err
	}
	return result, nil
}
