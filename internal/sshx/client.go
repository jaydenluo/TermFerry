// Package sshx 提供 SSH 客户端能力：认证、主机密钥校验、远程命令执行。
package sshx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Errors 便于上层区分失败原因。
var (
	// ErrAuthFailed 认证失败
	ErrAuthFailed = errors.New("认证失败")
	// ErrKeyOnlyAuthRequired 需要纯密钥认证但未提供可用密钥
	ErrKeyOnlyAuthRequired = errors.New("需要纯密钥认证")
	// ErrHostKeyMismatch 主机密钥与记录不符
	ErrHostKeyMismatch  = errors.New("主机密钥不匹配")
	ErrHostKeyUntrusted = errors.New("未信任 SSH 主机密钥")
)

// AuthMethod 认证方式。
type AuthMethod string

const (
	// AuthPassword 密码认证
	AuthPassword AuthMethod = "password"
	// AuthPublicKey 公钥认证
	AuthPublicKey   AuthMethod = "publickey"
	AuthInteractive AuthMethod = "keyboard-interactive"
)

// Target 描述一次连接的目标与凭据。
type Target struct {
	Host string
	Port int
	User string
	// Password 密码（仅在 AuthMethod 为 password 时使用）
	Password string
	// PrivateKeyPath 私钥路径（仅在 AuthMethod 为 publickey 时使用）
	PrivateKeyPath string
	// Passphrase 私钥口令；为空时尝试走 ssh-agent
	Passphrase string
	// Timeout 连接超时
	Timeout        time.Duration
	Route          *Route
	Heartbeat      time.Duration
	Challenge      ssh.KeyboardInteractiveChallenge
	PasswordPrompt func() (string, error)
}

// ConnectionProgress reports the start of each SSH setup stage.
type ConnectionProgress func(stage string)

func (p ConnectionProgress) Report(stage string) {
	if p != nil {
		p(stage)
	}
}

// Options 控制连接行为。
type Options struct {
	Progress ConnectionProgress
	// AuthMethod 指定使用的认证方式
	AuthMethod AuthMethod
	// KeyOnly 纯密钥校验：即使认证失败也绝不回落到密码认证
	// 这一点至关重要 —— 否则"关闭密码登录"的验证会给出假阳性结果。
	KeyOnly bool
	// ExpectedHostKey 是已知指纹。桌面应用通过主机密钥确认回调处理未知指纹。
	ExpectedHostKey string
	// RecordHostKey 回调：首次遇到未知主机密钥时返回指纹，供上层持久化
	RecordHostKey func(fingerprint string) error
	// ObserveHostKey 接收通过校验的实际主机公钥。
	ObserveHostKey func(ssh.PublicKey)
	// ObserveRouteTimings receives the stages of the successful connection attempt.
	ObserveRouteTimings func([]RouteTiming)
	// Timeout 连接超时
	Timeout time.Duration
	// RetryEarlyHandshake retries transport closure before the server host key arrives.
	RetryEarlyHandshake bool
}

// Client 是已建立的 SSH 连接。
type Client struct {
	conn       *ssh.Client
	privileged bool
	// HostKeyFingerprint 本次连接观察到的主机密钥指纹
	HostKeyFingerprint string
	// AuthMethod 实际使用的认证方式
	AuthMethod AuthMethod
}

// PrivilegedCommands adapts an existing connection for sshd configuration commands.
// The caller owns the underlying connection.
func PrivilegedCommands(conn *ssh.Client) *Client {
	return &Client{conn: conn, privileged: true}
}

// Close 关闭连接。
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Run 在远端执行命令并返回标准输出。
func (c *Client) Run(cmd string) (string, error) {
	session, err := c.conn.NewSession()
	if err != nil {
		return "", fmt.Errorf("创建会话失败: %w", err)
	}
	defer session.Close()
	out, err := session.CombinedOutput(cmd)
	if err != nil {
		return string(out), fmt.Errorf("执行命令失败: %w", err)
	}
	return string(out), nil
}

// RunExit 在远端执行命令，返回输出与退出码（不把非零退出视为错误）。
func (c *Client) RunExit(cmd string) (string, int, error) {
	if c.privileged {
		quoted := "'" + strings.ReplaceAll(cmd, "'", "'\"'\"'") + "'"
		cmd = "if [ \"$(id -u)\" = 0 ]; then sh -c " + quoted + "; else sudo -n -- sh -c " + quoted + "; fi"
	}
	session, err := c.conn.NewSession()
	if err != nil {
		return "", -1, fmt.Errorf("创建会话失败: %w", err)
	}
	defer session.Close()
	out, err := session.CombinedOutput(cmd)
	if err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			return string(out), exitErr.ExitStatus(), nil
		}
		return string(out), -1, fmt.Errorf("执行命令失败: %w", err)
	}
	return string(out), 0, nil
}

// Connect 建立 SSH 连接。
func Connect(t Target, opts Options) (*Client, error) {
	conn, fingerprint, method, err := dialSSH(t, opts)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, HostKeyFingerprint: fingerprint, AuthMethod: method}, nil
}

// RunOn 在已建立的连接上执行一条命令，返回输出、退出码与错误。
//
// 供远程工作台使用：工作台已经持有长连接，不必每次命令都重新拨号。
func RunOn(conn *ssh.Client, cmd string) (string, int, error) {
	if conn == nil {
		return "", -1, fmt.Errorf("SSH 连接为空")
	}
	session, err := conn.NewSession()
	if err != nil {
		return "", -1, fmt.Errorf("创建会话失败: %w", err)
	}
	defer session.Close()

	out, err := session.CombinedOutput(cmd)
	if err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			return string(out), exitErr.ExitStatus(), nil
		}
		return string(out), -1, fmt.Errorf("执行命令失败: %w", err)
	}
	return string(out), 0, nil
}

// Dial 建立底层 SSH 连接并返回原始客户端。
//
// SFTP 与流式会话（终端）需要拿到 *ssh.Client 自行开通道，
// 因此单独暴露这个入口；主机密钥校验策略与 Connect 完全一致。
func Dial(t Target, opts Options) (*ssh.Client, string, error) {
	return DialContext(context.Background(), t, opts)
}

// CanFallbackToPassword excludes server identity and interrupted connection errors.
func CanFallbackToPassword(err error) bool {
	return !errors.Is(err, errEarlyHandshakeClosed) && !errors.Is(err, ErrHostKeyMismatch) &&
		!errors.Is(err, ErrHostKeyUntrusted) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// DialContext cancels connection setup when ctx ends. The caller owns the
// returned connection and controls its lifetime after setup.
func DialContext(ctx context.Context, t Target, opts Options) (*ssh.Client, string, error) {
	conn, fingerprint, _, err := dialSSHContext(ctx, t, opts)
	return conn, fingerprint, err
}

// dialSSH 建立底层 SSH 连接，返回原始客户端、主机密钥指纹与实际使用的认证方式。
//
// Connect、StreamSession、SFTP 都复用这个函数，
// 保证三种连接方式的主机密钥校验策略完全一致。
func dialSSH(t Target, opts Options) (*ssh.Client, string, AuthMethod, error) {
	return dialSSHContext(context.Background(), t, opts)
}

func dialSSHContext(ctx context.Context, t Target, opts Options) (*ssh.Client, string, AuthMethod, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if t.Timeout > 0 {
		timeout = t.Timeout
	}

	cfg, fingerprint, method, err := clientConfig(t, opts)
	if err != nil {
		return nil, "", "", err
	}
	addr := net.JoinHostPort(t.Host, fmt.Sprintf("%d", t.Port))
	var conn *ssh.Client
	for attempt := 0; ; attempt++ {
		conn, err = connectRoute(ctx, addr, cfg, t.Route, timeout, t.Heartbeat, opts.ObserveRouteTimings, opts.Progress)
		if err != nil && ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		if !opts.RetryEarlyHandshake || !errors.Is(err, errEarlyHandshakeClosed) || attempt >= 2 {
			break
		}
		delay := 350 * time.Millisecond * time.Duration(1<<attempt)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, "", "", ctx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") ||
			strings.Contains(err.Error(), "no supported methods remain") {
			return nil, "", "", fmt.Errorf("%w: %v", ErrAuthFailed, err)
		}
		if errors.Is(err, errEarlyHandshakeClosed) {
			return nil, "", "", fmt.Errorf("与 %s 的 SSH 握手提前断开: %w", addr, err)
		}
		return nil, "", "", fmt.Errorf("连接 %s 失败: %w", addr, err)
	}
	return conn, *fingerprint, method, nil
}

func clientConfig(t Target, opts Options) (*ssh.ClientConfig, *string, AuthMethod, error) {
	hostKeyCallback, fingerprint, err := buildHostKeyCallback(t, opts)
	if err != nil {
		return nil, nil, "", err
	}

	cfg := &ssh.ClientConfig{
		User: t.User,
		HostKeyCallback: func(host string, addr net.Addr, key ssh.PublicKey) error {
			opts.Progress.Report("hostkey")
			if err := hostKeyCallback(host, addr, key); err != nil {
				return err
			}
			opts.Progress.Report("auth")
			fingerprint = Fingerprint(key)
			if opts.ObserveHostKey != nil {
				opts.ObserveHostKey(key)
			}
			return nil
		},
	}

	method := opts.AuthMethod
	if method == "" {
		if t.PrivateKeyPath != "" {
			method = AuthPublicKey
		} else {
			method = AuthPassword
		}
	}

	switch method {
	case AuthPassword:
		if opts.KeyOnly {
			// 纯密钥模式下禁止密码认证，否则验证结果不可信
			return nil, nil, "", ErrKeyOnlyAuthRequired
		}
		if t.PasswordPrompt != nil {
			cfg.Auth = []ssh.AuthMethod{ssh.PasswordCallback(t.PasswordPrompt)}
		} else {
			cfg.Auth = []ssh.AuthMethod{ssh.Password(t.Password)}
		}
	case AuthPublicKey:
		signers, err := loadSigners(t)
		if err != nil {
			return nil, nil, "", err
		}
		cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signers...)}
		if opts.AuthMethod == "" && t.Password != "" && !opts.KeyOnly {
			cfg.Auth = append(cfg.Auth, ssh.Password(t.Password))
		}
	case AuthInteractive:
		if opts.KeyOnly || t.Challenge == nil {
			return nil, nil, "", fmt.Errorf("交互认证需要回答服务器提示")
		}
		cfg.Auth = []ssh.AuthMethod{ssh.KeyboardInteractive(t.Challenge)}
	default:
		return nil, nil, "", fmt.Errorf("未知认证方式: %s", method)
	}

	return cfg, &fingerprint, method, nil
}

// ValidatePrivateKeyFile 检查选中的文件是否为支持的 SSH 私钥。
func ValidatePrivateKeyFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("无法访问私钥文件: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return fmt.Errorf("请选择 SSH 私钥文件")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取私钥文件失败: %w", err)
	}
	_, err = ssh.ParsePrivateKey(data)
	var encrypted *ssh.PassphraseMissingError
	if err != nil && !errors.As(err, &encrypted) {
		return fmt.Errorf("无法识别此文件，请选择 SSH 私钥文件")
	}
	return nil
}

// loadSigners 加载可用于认证的私钥签名器。
//
// 优先使用指定私钥；若私钥带口令且提供了口令则解锁；
// 否则回退到 ssh-agent 中已加载的密钥。
func loadSigners(t Target) ([]ssh.Signer, error) {
	if t.PrivateKeyPath == "" {
		// 只给了 agent 场景
		signers, err := agentSigners()
		if err != nil {
			return nil, err
		}
		return signers, nil
	}
	if _, err := os.Stat(t.PrivateKeyPath); err != nil {
		return nil, fmt.Errorf("私钥文件不存在: %s: %w", t.PrivateKeyPath, err)
	}
	data, err := os.ReadFile(t.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("读取私钥失败: %w", err)
	}
	if t.Passphrase != "" {
		signer, err := ssh.ParsePrivateKeyWithPassphrase(data, []byte(t.Passphrase))
		if err != nil {
			return nil, fmt.Errorf("私钥口令错误或格式不支持: %w", err)
		}
		return []ssh.Signer{signer}, nil
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return []ssh.Signer{signer}, nil
	}
	// 私钥有口令时，尝试通过 ssh-agent 解锁
	var passphraseErr *ssh.PassphraseMissingError
	if errors.As(err, &passphraseErr) && passphraseErr.PublicKey != nil {
		if signers, aerr := agentSigners(); aerr == nil {
			for _, signer := range signers {
				if Fingerprint(signer.PublicKey()) == Fingerprint(passphraseErr.PublicKey) {
					return []ssh.Signer{signer}, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("私钥解析失败（可能需要口令）: %w", err)
}

// agentSigners 通过 SSH_AUTH_SOCK 连接 ssh-agent 获取已加载的密钥。
func agentSigners() ([]ssh.Signer, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, errors.New("SSH_AUTH_SOCK 未设置")
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, err
	}
	return agent.NewClient(conn).Signers()
}

// hostKeyFingerprints 记录每个地址对应的主机密钥指纹。
var (
	fingerprintMu     sync.Mutex
	fingerprints      = map[string]string{}
	verifyUnknownHost func(address, fingerprint string) error
)

// SetHostKeyVerifier installs the desktop application's user-confirmed trust store.
func SetHostKeyVerifier(verify func(address, fingerprint string) error) {
	fingerprintMu.Lock()
	defer fingerprintMu.Unlock()
	verifyUnknownHost = verify
}

// buildHostKeyCallback 构造主机密钥回调。
func buildHostKeyCallback(t Target, opts Options) (ssh.HostKeyCallback, string, error) {
	addr := net.JoinHostPort(t.Host, fmt.Sprintf("%d", t.Port))

	if opts.ExpectedHostKey != "" {
		// 已知指纹：严格比对，不匹配直接拒绝连接（防中间人）
		cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			fp := Fingerprint(key)
			if fp != opts.ExpectedHostKey {
				return fmt.Errorf("%w: 期望 %s，实际 %s", ErrHostKeyMismatch, opts.ExpectedHostKey, fp)
			}
			return nil
		}
		return cb, opts.ExpectedHostKey, nil
	}

	fingerprintMu.Lock()
	verify := verifyUnknownHost
	fingerprintMu.Unlock()
	cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		fp := Fingerprint(key)
		if verify != nil {
			if err := verify(addr, fp); err != nil {
				return errors.Join(ErrHostKeyUntrusted, err)
			}
			if opts.RecordHostKey != nil {
				return opts.RecordHostKey(fp)
			}
			return nil
		}
		fingerprintMu.Lock()
		known, ok := fingerprints[addr]
		if !ok {
			fingerprints[addr] = fp
		}
		fingerprintMu.Unlock()
		if ok && known != fp {
			return fmt.Errorf("%w: 记录为 %s，实际 %s", ErrHostKeyMismatch, known, fp)
		}
		if !ok && opts.RecordHostKey != nil {
			if err := opts.RecordHostKey(fp); err != nil {
				return fmt.Errorf("记录主机密钥失败: %w", err)
			}
		}
		return nil
	}
	return cb, "", nil
}

// Fingerprint 计算公钥的 SHA256 指纹。
func Fingerprint(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}

// FingerprintOfKeyString 计算一行公钥文本的 SHA256 指纹。
// 传入形如 "ssh-ed25519 AAAAC3Nz... comment" 的文本。
func FingerprintOfKeyString(pub string) (string, error) {
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(pub)))
	if err != nil {
		return "", fmt.Errorf("解析公钥失败: %w", err)
	}
	return ssh.FingerprintSHA256(parsed), nil
}

// KeyTypeOf 提取公钥类型，如 ssh-ed25519。
func KeyTypeOf(pub string) string {
	fields := strings.Fields(strings.TrimSpace(pub))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// PublicKeyBlob 返回公钥的 wire 格式（base64 部分）。
func PublicKeyBlob(pub string) string {
	fields := strings.Fields(strings.TrimSpace(pub))
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}

// NormalizePath 展开 ~ 并转为绝对路径。
func NormalizePath(p string) string {
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// KnownHostsCallback 基于 knownhosts 包构造回调，用于严格模式。
func KnownHostsCallback(paths ...string) (ssh.HostKeyCallback, error) {
	if len(paths) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		paths = []string{filepath.Join(home, ".ssh", "known_hosts")}
	}
	return knownhosts.New(paths...)
}
