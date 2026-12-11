package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
	"termferry/internal/vault"
)

// AuthPrompt 展示指定主机发来的认证提示。
type AuthPrompt func(host, instruction string, questions []string, echo []bool) ([]string, error)

func (s *Service) applyConnection(srv *model.Server, input *model.ConnectionSettings) error {
	if input == nil {
		return nil
	}
	cfg := *input
	if !validInterval(cfg.TimeoutMS) || cfg.HeartbeatMS != nil && !validInterval(*cfg.HeartbeatMS) {
		return fmt.Errorf("超时和心跳间隔必须在 0 到 2147483647 毫秒之间")
	}
	cfg.DefaultPath = strings.TrimSpace(cfg.DefaultPath)
	cfg.ProxyURL = strings.TrimSpace(cfg.ProxyURL)
	if _, err := sshx.ParseProxy(cfg.ProxyURL); err != nil {
		return err
	}
	switch cfg.AuthMode {
	case "", "password", "interactive", "ask":
	case "key":
		if cfg.PrivateKeyPath != "" {
			if !filepath.IsAbs(cfg.PrivateKeyPath) {
				return fmt.Errorf("请重新选择本地私钥文件")
			}
			cfg.KeyID = ""
			break
		}
		key, err := s.keys.Get(cfg.KeyID)
		if err != nil || key.PrivateKeyPath == "" {
			return fmt.Errorf("请选择有本机私钥的密钥")
		}
	case "credential":
		if cfg.CredentialServerID == srv.ID {
			return fmt.Errorf("请选择另一台服务器的登录凭证")
		}
		if _, err := s.servers.Get(cfg.CredentialServerID); err != nil {
			return fmt.Errorf("请选择有效的登录凭证")
		}
	default:
		return fmt.Errorf("未知的验证方式")
	}
	if cfg.AuthMode != "key" {
		cfg.KeyID = ""
		cfg.PrivateKeyPath = ""
	}
	if cfg.AuthMode != "credential" {
		cfg.CredentialServerID = ""
	}
	seen := map[string]bool{srv.ID: true}
	for _, id := range cfg.JumpIDs {
		if seen[id] {
			return fmt.Errorf("跳板机链路不能包含目标服务器或重复的跳板机")
		}
		seen[id] = true
		if _, err := s.servers.Get(id); err != nil {
			return fmt.Errorf("跳板机不存在")
		}
	}
	srv.Connection = cfg
	return nil
}

// connectionTarget 构造目标及显式指定的跳板链路。
func (s *Service) connectionTarget(srv *model.Server, prompt AuthPrompt) (sshx.Target, error) {
	target := baseTarget(srv)
	cfg := srv.Connection
	route := &sshx.Route{}
	if !cfg.ProxyDisabled {
		var err error
		route.Proxy, err = sshx.ParseProxy(cfg.ProxyURL)
		if err != nil {
			return target, err
		}
	}
	for _, id := range cfg.JumpIDs {
		hop, err := s.servers.Get(id)
		if err != nil {
			return target, fmt.Errorf("读取跳板机失败: %w", err)
		}
		hopTarget := baseTarget(hop)
		method, err := s.configureAuth(hop, &hopTarget, "", prompt)
		if err != nil {
			return target, fmt.Errorf("跳板机 %s: %w", hop.Alias, err)
		}
		route.Hops = append(route.Hops, sshx.Hop{Target: hopTarget, Options: sshx.Options{
			AuthMethod: method, ExpectedHostKey: hop.HostKeyFingerprint,
		}})
	}
	if route.Proxy != nil || len(route.Hops) != 0 {
		target.Route = route
	}
	return target, nil
}

func baseTarget(srv *model.Server) sshx.Target {
	cfg := srv.Connection
	target := sshx.Target{Host: srv.Host, Port: srv.Port, User: srv.User, Timeout: time.Duration(cfg.TimeoutMS) * time.Millisecond}
	if cfg.HeartbeatMS != nil {
		target.Heartbeat = time.Duration(*cfg.HeartbeatMS) * time.Millisecond
	} else {
		target.Heartbeat = 5 * time.Second
	}
	return target
}

func (s *Service) configureAuth(srv *model.Server, target *sshx.Target, password string, prompt AuthPrompt) (sshx.AuthMethod, error) {
	cfg := srv.Connection
	host := fmt.Sprintf("%s · %s@%s:%d", srv.Alias, srv.User, srv.Host, srv.Port)
	switch cfg.AuthMode {
	case "key":
		if cfg.PrivateKeyPath != "" {
			target.PrivateKeyPath = cfg.PrivateKeyPath
			return sshx.AuthPublicKey, nil
		}
		key, err := s.keys.Get(cfg.KeyID)
		if err != nil || key.PrivateKeyPath == "" {
			return "", fmt.Errorf("所选私钥不可用")
		}
		target.PrivateKeyPath = key.PrivateKeyPath
		return sshx.AuthPublicKey, nil
	case "interactive":
		if prompt == nil {
			return "", fmt.Errorf("请通过工作台或测试连接完成交互认证")
		}
		target.Challenge = func(_, instruction string, questions []string, echo []bool) ([]string, error) {
			return prompt(host, instruction, questions, echo)
		}
		return sshx.AuthInteractive, nil
	case "ask":
		if password == "" && prompt != nil {
			target.PasswordPrompt = func() (string, error) {
				answers, err := prompt(host, "", []string{"登录密码"}, []bool{false})
				if err != nil {
					return "", err
				}
				if len(answers) != 1 {
					return "", fmt.Errorf("未收到登录密码")
				}
				return answers[0], nil
			}
			return sshx.AuthPassword, nil
		}
	case "credential":
		password, _ = s.vault.Retrieve(cfg.CredentialServerID)
	case "", "password":
		if password == "" && srv.ID != "" {
			password, _ = s.vault.Retrieve(srv.ID)
		}
		if cfg.AuthMode == "" {
			if id, err := s.bindings.PrimaryKeyID(srv.ID); err == nil && id != "" {
				if key, err := s.keys.Get(id); err == nil && key.PrivateKeyPath != "" {
					target.PrivateKeyPath = key.PrivateKeyPath
					target.Password = password
					return "", nil
				}
			}
		}
	}
	if password == "" {
		return "", fmt.Errorf("需要登录密码")
	}
	target.Password = password
	return sshx.AuthPassword, nil
}

func (s *Service) dialWorkspace(srv *model.Server, password string, prompt AuthPrompt, observers ...func(ssh.PublicKey)) (*ssh.Client, string, string, error) {
	return s.dialWorkspaceContext(context.Background(), srv, password, prompt, observers...)
}

func (s *Service) dialWorkspaceContext(ctx context.Context, srv *model.Server, password string, prompt AuthPrompt, observers ...func(ssh.PublicKey)) (*ssh.Client, string, string, error) {
	target, err := s.connectionTarget(srv, prompt)
	if err != nil {
		return nil, "", "", err
	}
	method, err := s.configureAuth(srv, &target, password, prompt)
	if err != nil {
		return nil, "", "", err
	}
	opts := sshx.Options{AuthMethod: method, ExpectedHostKey: srv.HostKeyFingerprint, Timeout: 20 * time.Second, RetryEarlyHandshake: true}
	if len(observers) != 0 {
		opts.ObserveHostKey = observers[0]
	}
	if prompt != nil && target.Timeout == 0 {
		opts.Timeout = 60 * time.Second
	}
	if method == "" {
		opts.AuthMethod = sshx.AuthPublicKey
	}
	conn, fp, err := sshx.DialContext(ctx, target, opts)
	if err != nil && method == "" && target.Password != "" && sshx.CanFallbackToPassword(err) {
		opts.AuthMethod = sshx.AuthPassword
		conn, fp, err = sshx.DialContext(ctx, target, opts)
	}
	if err != nil {
		return nil, "", "", err
	}
	label := "密码"
	switch opts.AuthMethod {
	case sshx.AuthPublicKey:
		label = "密钥"
	case sshx.AuthInteractive:
		label = "交互认证"
	}
	return conn, label, fp, nil
}

// TestServerConnection 使用表单草稿执行真实 SSH 握手。
func (s *Service) TestServerConnection(in ServerInput, prompt AuthPrompt) error {
	srv := &model.Server{ID: in.ID, Alias: in.Alias, Host: strings.TrimSpace(in.Host), Port: in.Port, User: strings.TrimSpace(in.User)}
	if srv.Host == "" || srv.User == "" || srv.Port < 1 || srv.Port > 65535 {
		return fmt.Errorf("请检查地址、登录用户和端口")
	}
	if srv.ID != "" {
		saved, err := s.servers.Get(srv.ID)
		if err != nil {
			return err
		}
		if saved.Host == srv.Host && saved.Port == srv.Port {
			srv.HostKeyFingerprint = saved.HostKeyFingerprint
		}
		srv.Connection = saved.Connection
	}
	keyPath, err := s.preparePastedPrivateKey(&in, "")
	if err != nil {
		return err
	}
	if keyPath != "" {
		defer os.Remove(keyPath)
	}
	if err := s.applyConnection(srv, in.Connection); err != nil {
		return err
	}
	if in.PasswordEdited && in.Password == "" && (srv.Connection.AuthMode == "password" || srv.Connection.AuthMode == "") {
		return fmt.Errorf("需要登录密码")
	}
	conn, _, _, err := s.dialWorkspace(srv, in.Password, prompt)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

// preparePastedPrivateKey stores a pasted key in a private file and updates the request copy.
func (s *Service) preparePastedPrivateKey(in *ServerInput, dir string) (string, error) {
	if in.PrivateKeyText == "" {
		return "", nil
	}
	if in.Connection == nil || in.Connection.AuthMode != "key" {
		return "", fmt.Errorf("请先选择密钥验证方式")
	}
	content := strings.TrimSpace(in.PrivateKeyText) + "\n"
	_, err := ssh.ParsePrivateKey([]byte(content))
	var encrypted *ssh.PassphraseMissingError
	if err != nil && !errors.As(err, &encrypted) {
		return "", fmt.Errorf("无法识别粘贴的 SSH 私钥，请检查内容是否完整")
	}

	file, err := os.CreateTemp(dir, "termferry-pasted-key-*")
	if err != nil {
		return "", fmt.Errorf("无法创建本地私钥文件: %w", err)
	}
	path := file.Name()
	_, writeErr := file.WriteString(content)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("无法写入本地私钥文件: %w", err)
	}
	connection := *in.Connection
	connection.KeyID = ""
	connection.PrivateKeyPath = path
	in.Connection = &connection
	return path, nil
}

func validInterval(ms int) bool {
	return ms >= 0 && ms <= 2147483647
}

func (s *Service) updateServerAndPassword(srv *model.Server, input ServerInput) error {
	if !input.PasswordEdited && (!input.RememberPassword || input.Password == "") {
		return s.servers.UpdateProfile(srv, input.ExpiryDate)
	}
	previous, err := s.vault.Retrieve(srv.ID)
	var missing *vault.ErrNotFound
	if err != nil && !errors.As(err, &missing) {
		return err
	}

	write := func(value string) error {
		if value == "" {
			return s.vault.Delete(srv.ID)
		}
		return s.vault.Store(srv.ID, value)
	}
	if err := write(input.Password); err != nil {
		return err
	}
	if err := s.servers.UpdateProfile(srv, input.ExpiryDate); err != nil {
		return errors.Join(err, write(previous))
	}
	return nil
}
