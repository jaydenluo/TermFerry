package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"termferry/internal/aimodel"
	"termferry/internal/codexrpc"
	"termferry/internal/model"
)

// Project sessions run under the explicitly selected CLI account. Never inject
// a TermFerry model key, SSH password, desktop grant or another thread's history.
type CodexProject struct {
	WorkspaceID string `json:"workspaceId"`
	Cwd         string `json:"cwd"`
	Resume      string `json:"resume"`
	Writable    bool   `json:"writable"`
	Prompt      string `json:"prompt"`
	Model       string `json:"model"`
	Effort      string `json:"effort"`
}
type codexThread struct {
	Target WorkspaceTransferTarget
	Cwd    string
	ID     string
}
type CodexEvent struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}
type CodexResult struct {
	Resume string `json:"resume"`
	Answer string `json:"answer"`
	Diff   string `json:"diff"`
	Model  string `json:"model"`
}
type CodexControl struct {
	Steer   <-chan string
	Emit    func(CodexEvent)
	Approve func(context.Context, ToolApproval) bool
}

func codexCLI() (string, error) {
	if bin, err := exec.LookPath("codex"); err == nil && filepath.IsAbs(bin) {
		return bin, nil
	}
	if runtime.GOOS == "darwin" {
		for _, bin := range []string{"/opt/homebrew/bin/codex", "/usr/local/bin/codex", "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"} {
			if info, err := os.Stat(bin); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
				return bin, nil
			}
		}
	}
	return "", errors.New("未找到 Codex CLI，请安装并完成认证后重试")
}

// Resolve in the SSH account, without depending on a live SFTP subsystem.
const remoteCodex = `uid=$(id -u) || exit 1; test "$uid" -gt 0 || exit 1; export PATH="$HOME/.local/share/termferry/node-v22.23.5/bin:$HOME/.local/bin:$PATH"; bin=$(command -v codex) || exit 127; case "$bin" in /*) ;; *) exit 127;; esac; `

func (s *Service) CodexVersion(ctx context.Context, workspaceID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if workspaceID != "" {
		ws, err := s.codexWorkspace(workspaceID, false)
		if err != nil {
			return "", err
		}
		version, err := runCodexInstallCommand(ctx, ws.conn, remoteCodex+`exec "$bin" --version`, "")
		if err != nil {
			return "", errors.New("远端未检测到 Codex，请在工作台安装并配置")
		}
		return agentExcerpt(SanitizeText(strings.TrimSpace(version)), 120), nil
	}
	bin, err := codexCLI()
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "", errors.New("无法读取本机 Codex 版本")
	}
	return agentExcerpt(strings.TrimSpace(string(out)), 120), nil
}

func (s *Service) codexWorkspace(id string, write bool) (*workspace, error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	ws := s.workspaces[id]
	if id == "" || strings.HasPrefix(id, "db-tunnel-") || ws == nil || ws.conn == nil || ws.disconnected || s.localOnlyLocked(ws) || s.tools.recoveryBlocked[ws.serverID] {
		return nil, ErrToolDenied
	}
	t := ws.transferTarget
	if t.User == "" || t.User == "root" || t.HostKey == "" || t.ServerID != ws.serverID {
		return nil, errors.New("远程 Codex 需要已校验的非 root 项目账号")
	}
	if write && !s.desktopNonProduction(&toolGrant{endpoint: t, spec: ToolResourceSpec{Kind: ToolDirectoryResource, ServerID: t.ServerID, Account: t.User}}) {
		return nil, errors.New("生产或未知环境请使用受管运维工具逐项审批")
	}
	return ws, nil
}

// Stdio is exclusively owned by this invocation, including on remote hosts.
// Never open a TCP listener or run a user-supplied startup script.
func runCodexCLI(ctx context.Context, ws *workspace, opts codexrpc.Options) (codexrpc.Result, error) {
	var empty codexrpc.Result
	args := []string{"app-server", "--listen", "stdio://", "-c", "features.plugins=false", "-c", "features.multi_agent=false", "-c", "web_search=\"disabled\""}
	if ws == nil {
		bin, err := codexCLI()
		if err != nil {
			return empty, err
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		// RPC needs its pipes for turn/interrupt even after cancellation.
		cmd := exec.Command(bin, args...)
		cmd.Dir = opts.Cwd
		cmd.WaitDelay = 2 * time.Second
		input, err := cmd.StdoutPipe()
		if err != nil {
			return empty, err
		}
		output, err := cmd.StdinPipe()
		if err != nil {
			return empty, err
		}
		if err = cmd.Start(); err != nil {
			return empty, err
		}
		result, runErr := codexrpc.Run(ctx, input, output, opts)
		_ = output.Close()
		// Let the CLI flush its session before a follow-up resumes it.
		timeout := time.AfterFunc(2*time.Second, func() { _ = cmd.Process.Kill() })
		waitErr := cmd.Wait()
		timeout.Stop()
		if runErr == nil && waitErr != nil {
			return result, waitErr
		}
		return result, runErr
	}
	session, err := ws.conn.NewSession()
	if err != nil {
		return empty, err
	}
	defer session.Close()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(time.Second, func() { _ = session.Close() }) })
	defer stop()
	input, err := session.StdoutPipe()
	if err != nil {
		return empty, err
	}
	output, err := session.StdinPipe()
	if err != nil {
		return empty, err
	}
	session.Stderr = io.Discard
	command := remoteCodex + `cd ` + quoteUserCommand(opts.Cwd) + ` && exec "$bin"`
	for _, arg := range args {
		command += " " + quoteUserCommand(arg)
	}
	if err = session.Start(command); err != nil {
		return empty, err
	}
	result, runErr := codexrpc.Run(ctx, input, output, opts)
	_ = output.Close()
	timeout := time.AfterFunc(3*time.Second, func() { _ = session.Close() })
	waitErr := session.Wait()
	timeout.Stop()
	if runErr == nil && waitErr != nil {
		return result, waitErr
	}
	return result, runErr
}

func (s *Service) loadCodexThread(token string, expected codexThread) (string, error) {
	if token == "" {
		return "", nil
	}
	if uuid.Validate(token) != nil {
		return "", ErrToolDenied
	}
	raw, err := base64.StdEncoding.DecodeString(s.settings.Get("ai.codex."+token, ""))
	if err != nil || len(raw) == 0 {
		return "", ErrToolDenied
	}
	data, err := s.credentials.OpenAIHistory(raw)
	var saved codexThread
	if err != nil || json.Unmarshal([]byte(data), &saved) != nil || saved.Target != expected.Target || saved.Cwd != expected.Cwd || saved.ID == "" {
		return "", errors.New("Codex 会话与当前目录或服务器不匹配，请新建会话")
	}
	return saved.ID, nil
}
func (s *Service) saveCodexThread(token string, thread codexThread) error {
	raw, err := json.Marshal(thread)
	if err != nil {
		return err
	}
	return s.settings.Set("ai.codex."+token, base64.StdEncoding.EncodeToString(s.credentials.SealAIHistory(string(raw))))
}

func (s *Service) approveCodex(ctx context.Context, control CodexControl, runID string, target ToolResource, host, kind, command, impact string) bool {
	if control.Approve == nil || ctx.Err() != nil {
		return false
	}
	expires := time.Now().Add(2 * time.Minute)
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	a := ToolApproval{Caller: "Codex CLI", Destination: "codex", Tool: kind, Host: host, Target: target, ExpiresAt: expires,
		ToolChangePreview: ToolChangePreview{Command: SanitizeText(command), Version: runID, Risk: "high", Impact: SanitizeText(impact),
			Verification: "请查看命令、差异与测试结果。", Recovery: "项目操作不自动回滚，请先保留可恢复的副本。"}}
	ok := control.Approve(ctx, a) && ctx.Err() == nil
	status := model.ResultDenied
	if ok {
		status = model.ResultAllowed
	}
	s.auditToolEvent(toolCaller{entry: "agent", clientID: "codex"}, ToolRequest{TaskID: runID, Name: kind, Arguments: json.RawMessage(command)}, uuid.NewString(), target, model.ActionToolApproval, status, nil)
	return ok
}

func (s *Service) RunCodexProject(ctx context.Context, runID string, in CodexProject, control CodexControl) (CodexResult, error) {
	var result CodexResult
	if !validAgentTaskText(in.Prompt, 64<<10) || cleanAgentText(in.Prompt) != in.Prompt || strings.Contains(in.Prompt, "[redacted]") || !aimodel.ValidEffort(in.Effort) || in.Model != "" && !validModelName(in.Model) {
		return result, errors.New("请检查项目指令、敏感信息或模型配置")
	}
	if !validAgentTaskText(in.Cwd, 4096) || strings.ContainsAny(in.Cwd, "\x00\r\n") {
		return result, errors.New("请选择项目目录")
	}
	var ws *workspace
	var err error
	target := WorkspaceTransferTarget{ServerID: "local", Host: "localhost", User: "desktop"}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	if in.WorkspaceID != "" {
		if !path.IsAbs(in.Cwd) || path.Clean(in.Cwd) == "/" {
			return result, errors.New("远端项目目录必须是绝对路径，不能使用根目录")
		}
		ws, err = s.codexWorkspace(in.WorkspaceID, in.Writable)
		if err != nil {
			return result, err
		}
		target = ws.transferTarget
		in.Cwd = path.Clean(in.Cwd)
	} else {
		if !filepath.IsAbs(in.Cwd) {
			return result, ErrToolDenied
		}
		in.Cwd, err = filepath.EvalSymlinks(in.Cwd)
		if err != nil {
			return result, err
		}
		info, err := os.Stat(in.Cwd)
		if err != nil || !info.IsDir() || filepath.Dir(in.Cwd) == in.Cwd {
			return result, errors.New("请选择有效的项目子目录")
		}
	}
	thread := codexThread{Target: target, Cwd: in.Cwd}
	thread.ID, err = s.loadCodexThread(in.Resume, thread)
	if err != nil {
		return result, err
	}
	resource := ToolResource{ServerID: target.ServerID, Account: target.User, Kind: "project", ResourceID: in.Cwd, Writable: in.Writable}
	mode := "只读"
	if in.Writable {
		mode = "允许在工作区修改文件及执行命令，沙箱内操作不会逐项审批"
	}
	impact := mode + "。使用该账号的 Codex 配置与计费，项目文件和输出可能发送至其模型服务。仅在可信项目与账号中运行。该账号已有的 MCP 与钩子可独立执行，工作区沙箱不限制其行为。"
	if !s.approveCodex(ctx, control, runID, resource, target.Host, "codex.project", in.Prompt, impact) {
		return result, ErrToolDenied
	}
	if ws != nil {
		if current, e := s.codexWorkspace(in.WorkspaceID, in.Writable); e != nil || current != ws {
			return result, ErrToolDenied
		}
		go func() {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if current, e := s.codexWorkspace(in.WorkspaceID, in.Writable); e != nil || current != ws {
						cancel()
						return
					}
				}
			}
		}()
	}
	token := in.Resume
	if token == "" {
		token = uuid.NewString()
	}
	var mu sync.Mutex
	var saveErr error
	remember := func(id string) {
		mu.Lock()
		defer mu.Unlock()
		if id == "" || result.Resume != "" || saveErr != nil {
			return
		}
		if thread.ID != "" && id != thread.ID {
			saveErr = ErrToolDenied
			cancel()
			return
		}
		thread.ID = id
		saveErr = s.saveCodexThread(token, thread)
		if saveErr != nil {
			cancel()
			return
		}
		result.Resume = token
		if control.Emit != nil {
			control.Emit(CodexEvent{"resume", token})
		}
	}
	var preview strings.Builder
	var last time.Time
	opts := codexrpc.Options{Cwd: in.Cwd, ThreadID: thread.ID, Prompt: in.Prompt, Writable: in.Writable, Model: in.Model, Effort: in.Effort, Steer: control.Steer,
		OnEvent: func(ev codexrpc.Event) {
			if ev.Kind == "thread" {
				remember(ev.Text)
				return
			}
			if ev.Kind == "delta" {
				if preview.Len() > 1<<20 {
					return
				}
				preview.WriteString(ev.Text)
				if time.Since(last) < 100*time.Millisecond {
					return
				}
				last = time.Now()
				ev.Kind, ev.Text = "preview", agentStreamPreview(preview.String(), "")
			}
			if control.Emit != nil {
				control.Emit(CodexEvent{ev.Kind, agentExcerpt(SanitizeText(ev.Text), 128<<10)})
			}
		}, Approve: func(ctx context.Context, a codexrpc.Approval) bool {
			return in.Writable && s.approveCodex(ctx, control, runID, resource, target.Host, "codex."+a.Kind, a.Command, a.Cwd+" "+a.Reason)
		}}
	reply, err := runCodexCLI(ctx, ws, opts)
	remember(reply.ThreadID)
	if saveErr != nil {
		return result, saveErr
	}
	if err != nil {
		return result, fmt.Errorf("Codex: %s", SanitizeText(err.Error()))
	}
	result.Answer = SanitizeText(reply.Answer)
	result.Diff = SanitizeText(reply.Diff)
	result.Model = reply.Model
	return result, nil
}
