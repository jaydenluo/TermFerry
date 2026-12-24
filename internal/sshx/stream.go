package sshx

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// StreamOptions 流式会话（交互式终端）的选项。
type StreamOptions struct {
	// AuthMethod 认证方式，留空时按 Target 自动推断
	AuthMethod AuthMethod
	// Password 密码认证时使用
	Password string
	// ExpectedHostKey 已知的主机密钥指纹，传入则严格校验
	ExpectedHostKey string
	// RecordHostKey 为 true 时记录首次见到的主机密钥指纹（TOFU）
	RecordHostKey bool
	// Term TERM 环境变量，默认 xterm-256color
	Term string
	// Cols / Rows 终端初始尺寸
	Cols int
	Rows int
	// Timeout 连接超时
	Timeout       time.Duration
	StartDir      string
	StartupScript string
}

// StreamSession 是一个跑在伪终端（PTY）里的可交互 SSH 会话。
//
// 与 Client 的区别：Client 是一次性请求/响应（跑完命令就结束），
// StreamSession 长期存在，可以跑 top、vim 这类需要 TTY 的交互程序。
type StreamSession struct {
	conn        *ssh.Client
	session     *ssh.Session
	stdin       io.WriteCloser
	stdout      io.Reader
	fingerprint string

	mu     sync.Mutex
	closed bool
}

// OpenStream 建立带 PTY 的交互式会话，并启动远端 shell。
func OpenStream(t Target, opts StreamOptions) (*StreamSession, error) {
	// 主机密钥策略与普通连接保持一致
	hostOpts := Options{
		AuthMethod: opts.AuthMethod,
		Timeout:    opts.Timeout,
	}
	if opts.ExpectedHostKey != "" {
		hostOpts.ExpectedHostKey = opts.ExpectedHostKey
	} else if opts.RecordHostKey {
		hostOpts.RecordHostKey = func(string) error { return nil }
	}

	conn, fingerprint, _, err := dialSSH(t, hostOpts)
	if err != nil {
		return nil, err
	}

	stream, err := OpenStreamOn(conn, opts)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	stream.conn, stream.fingerprint = conn, fingerprint
	return stream, nil
}

// OpenStreamOn 在现有连接上开启独立终端会话。
func OpenStreamOn(conn *ssh.Client, opts StreamOptions) (*StreamSession, error) {
	term := opts.Term
	if term == "" {
		term = "xterm-256color"
	}
	cols := opts.Cols
	if cols <= 0 {
		cols = 80
	}
	rows := opts.Rows
	if rows <= 0 {
		rows = 24
	}

	session, err := conn.NewSession()
	if err != nil {
		return nil, fmt.Errorf("创建会话失败: %w", err)
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	// Tell color-aware CLI programs that the workbench supports the full ANSI palette.
	// This enables their normal output highlighting without rewriting command output.
	_ = session.Setenv("TERM", term)
	_ = session.Setenv("COLORTERM", "truecolor")
	if err := session.RequestPty(term, rows, cols, modes); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("申请伪终端失败: %w", err)
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("获取标准输入失败: %w", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("获取标准输出失败: %w", err)
	}
	// 远端 stderr 合并到 stdout，避免两路输出顺序错乱
	stdoutPipe, ok := stdout.(io.WriteCloser)
	if ok {
		session.Stderr = stdoutPipe
	}

	if err := startShell(session, opts); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("启动远端 shell 失败: %w", err)
	}

	return &StreamSession{
		session: session,
		stdin:   stdin,
		stdout:  stdout,
	}, nil
}

// startShell 在终端启动前切换目录，并用默认 shell 执行用户配置的脚本。
func startShell(session *ssh.Session, opts StreamOptions) error {
	if opts.StartDir == "" && opts.StartupScript == "" {
		return session.Shell()
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	command := `if [ -n "$1" ]; then cd -- "$1" || exit; fi
if [ -n "$2" ]; then "${SHELL:-/bin/sh}" -c "$2"; fi
exec "${SHELL:-/bin/sh}" -il`
	return session.Start("sh -c " + quote(command) + " termferry " + quote(opts.StartDir) + " " + quote(opts.StartupScript))
}

// Write 写入终端输入（键盘输入、回车等）。
func (s *StreamSession) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, fmt.Errorf("会话已关闭")
	}
	return s.stdin.Write(p)
}

// Read 从远端读取输出。调用方需持续读取直到返回 io.EOF。
func (s *StreamSession) Read(p []byte) (int, error) {
	return s.stdout.Read(p)
}

// Resize 同步终端窗口尺寸（相当于给远端发 SIGWINCH）。
func (s *StreamSession) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("会话已关闭")
	}
	return s.session.WindowChange(rows, cols)
}

// Wait 等待远端会话结束。
func (s *StreamSession) Wait() error {
	return s.session.Wait()
}

// HostKeyFingerprint 返回本次连接观察到的主机密钥指纹。
func (s *StreamSession) HostKeyFingerprint() string { return s.fingerprint }

// Close 关闭会话与底层连接。
func (s *StreamSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	_ = s.stdin.Close()
	_ = s.session.Close()
	if s.conn != nil {
		return s.conn.Close()
	}
	return nil
}
