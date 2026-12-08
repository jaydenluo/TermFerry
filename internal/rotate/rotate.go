// Package rotate 实现"换钥 / 轮换"：把 N 台机器统一换成新密钥。
//
// 核心原则 —— 先加后减（add-then-remove）：
//
//  1. 把新公钥追加到 authorized_keys
//  2. 用新私钥做一次真实的登录验证
//  3. 只有验证成功，才从 authorized_keys 中移除旧公钥
//  4. 再次验证新钥仍可登录，确认移除旧钥没有破坏访问
//
// 任何一步失败都不移除旧公钥，机器始终保留可用的登录凭据。
package rotate

import (
	"fmt"
	"strings"
	"time"

	"termferry/internal/authkeys"
	"termferry/internal/model"
	"termferry/internal/sshx"
)

// LogSink 输出执行日志。
type LogSink func(level model.LogLevel, message string)

// Result 是单台机器的换钥结果。
type Result struct {
	ServerID   string `json:"serverId"`
	ServerName string `json:"serverName"`
	Success    bool   `json:"success"`
	// OldRemoved 旧公钥是否已被移除
	OldRemoved bool     `json:"oldRemoved"`
	Message    string   `json:"message"`
	Steps      []string `json:"steps"`
}

// Rotator 执行换钥。
type Rotator struct {
	// AddPublicKey 追加公钥
	AddPublicKey func(content, pubKey, comment, options string) (string, bool, error)
	// RemovePublicKey 移除公钥
	RemovePublicKey func(content, fingerprint string) (string, bool, error)
	// Connect 建立连接
	Connect func(t sshx.Target, o sshx.Options) (*sshx.Client, error)
}

// NewRotator 创建换钥器（使用默认实现）。
func NewRotator() *Rotator {
	return &Rotator{
		AddPublicKey:    authkeys.AddPublicKey,
		RemovePublicKey: authkeys.RemovePublicKey,
		Connect:         sshx.Connect,
	}
}

// Target 描述一台待换钥的机器。
type Target struct {
	Server     model.Server
	Connection *sshx.Target
	// OldKey 当前使用的旧密钥（可能为空表示只加新钥）
	OldKey *model.Key
	// NewKey 要换上的新密钥
	NewKey *model.Key
	// Password 若旧钥不可用时用于回退认证（可选）
	Password string
}

// Rotate 对单台机器执行换钥。
func (r *Rotator) Rotate(t Target, log LogSink) Result {
	if log == nil {
		log = func(model.LogLevel, string) {}
	}
	res := Result{ServerID: t.Server.ID, ServerName: t.Server.Alias}

	step := func(s string) { res.Steps = append(res.Steps, s); log(model.LevelStep, s) }

	// --- 连接：优先用旧钥，其次用密码 ---
	conn, authUsed, err := r.connect(t)
	if err != nil {
		res.Message = fmt.Sprintf("连接失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	defer conn.Close()
	step(fmt.Sprintf("已连接（认证方式: %s）", authUsed))

	// --- 步骤 1：追加新公钥 ---
	step("追加新公钥到 authorized_keys")
	original, _, err := conn.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		res.Message = fmt.Sprintf("读取 authorized_keys 失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	withNew, changed, err := r.AddPublicKey(original, t.NewKey.PublicKey, t.NewKey.Name, t.NewKey.Options)
	if err != nil {
		res.Message = fmt.Sprintf("追加公钥失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	if changed {
		if err := writeAuthorizedKeys(conn, withNew); err != nil {
			res.Message = fmt.Sprintf("写入 authorized_keys 失败: %v", err)
			log(model.LevelError, res.Message)
			return res
		}
	} else {
		step("新公钥已存在，跳过追加")
	}

	// --- 步骤 2：用新私钥验证登录 ---
	step("用新私钥验证登录")
	if err := r.verifyKeyLogin(t, t.NewKey); err != nil {
		// 关键：新钥无法登录 → 绝不移除旧钥
		res.Message = fmt.Sprintf("新密钥验证失败，已保留旧公钥（机器仍可正常登录）: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	log(model.LevelSuccess, "新密钥登录验证通过")

	// --- 步骤 3：移除旧公钥 ---
	if t.OldKey == nil || t.OldKey.Fingerprint == "" {
		res.Success = true
		res.Message = "新密钥已生效（无旧密钥需移除）"
		return res
	}
	if strings.EqualFold(t.OldKey.Fingerprint, t.NewKey.Fingerprint) {
		res.Success = true
		res.Message = "新旧密钥相同，无需轮换"
		return res
	}

	step("移除旧公钥")
	current, _, err := conn.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		res.Message = fmt.Sprintf("读取 authorized_keys 失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	afterRemove, removed, err := r.RemovePublicKey(current, t.OldKey.Fingerprint)
	if err != nil {
		res.Message = fmt.Sprintf("移除旧公钥失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	if !removed {
		res.Success = true
		res.OldRemoved = false
		res.Message = "旧公钥不在 authorized_keys 中（可能已被手动移除）"
		return res
	}
	if err := writeAuthorizedKeys(conn, afterRemove); err != nil {
		res.Message = fmt.Sprintf("写入 authorized_keys 失败: %v", err)
		log(model.LevelError, res.Message)
		return res
	}
	res.OldRemoved = true
	log(model.LevelSuccess, "旧公钥已移除")

	// --- 步骤 4：再次验证，确认移除后仍可登录 ---
	step("移除后复验登录")
	if err := r.verifyKeyLogin(t, t.NewKey); err != nil {
		// 极端情况：移除旧钥后新钥失联 → 立即恢复旧钥
		log(model.LevelError, "移除旧钥后验证失败，正在恢复旧公钥...")
		if restoreErr := writeAuthorizedKeys(conn, current); restoreErr != nil {
			res.Message = fmt.Sprintf("复验失败且恢复旧公钥也失败，请立即人工介入: %v / 恢复错误: %v", err, restoreErr)
		} else {
			res.Message = fmt.Sprintf("复验失败，已自动恢复旧公钥: %v", err)
		}
		return res
	}

	res.Success = true
	res.Message = "换钥完成"
	log(model.LevelSuccess, "换钥完成")
	return res
}

// connect 建立连接，优先用旧私钥，其次用密码。
func (r *Rotator) connect(t Target) (*sshx.Client, string, error) {
	target := t.sshTarget()
	target.Password = t.Password
	opts := sshx.Options{Timeout: 15 * time.Second}

	if t.OldKey != nil && t.OldKey.PrivateKeyPath != "" {
		target.PrivateKeyPath = t.OldKey.PrivateKeyPath
		opts.AuthMethod = sshx.AuthPublicKey
		opts.ExpectedHostKey = t.Server.HostKeyFingerprint
		c, err := r.Connect(target, opts)
		if err == nil {
			return c, "旧私钥", nil
		}
		// 旧钥失效，尝试密码
		target.PrivateKeyPath = ""
		opts.AuthMethod = sshx.AuthPassword
		opts.ExpectedHostKey = t.Server.HostKeyFingerprint
		c, err2 := r.Connect(target, opts)
		if err2 != nil {
			return nil, "", fmt.Errorf("旧钥认证失败(%v)，密码认证也失败: %w", err, err2)
		}
		return c, "密码", nil
	}

	opts.AuthMethod = sshx.AuthPassword
	opts.ExpectedHostKey = t.Server.HostKeyFingerprint
	c, err := r.Connect(target, opts)
	if err != nil {
		return nil, "", err
	}
	return c, "密码", nil
}

func (t Target) sshTarget() sshx.Target {
	if t.Connection != nil {
		return *t.Connection
	}
	return sshx.Target{Host: t.Server.Host, Port: t.Server.Port, User: t.Server.User}
}

// verifyKeyLogin 用指定私钥做一次纯密钥登录验证。
func (r *Rotator) verifyKeyLogin(t Target, k *model.Key) error {
	if k.PrivateKeyPath == "" {
		return fmt.Errorf("新密钥没有私钥路径，无法验证")
	}
	target := t.sshTarget()
	target.PrivateKeyPath = k.PrivateKeyPath
	opts := sshx.Options{
		AuthMethod:      sshx.AuthPublicKey,
		KeyOnly:         true, // 绝不回落密码
		ExpectedHostKey: t.Server.HostKeyFingerprint,
		Timeout:         15 * time.Second,
	}
	c, err := r.Connect(target, opts)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, _, err := c.RunExit("true"); err != nil {
		return fmt.Errorf("命令执行失败: %w", err)
	}
	return nil
}

// writeAuthorizedKeys 把内容写回 authorized_keys。
func writeAuthorizedKeys(c *sshx.Client, content string) error {
	encoded, err := encodeBase64(content)
	if err != nil {
		return err
	}
	script := fmt.Sprintf(
		"mkdir -p ~/.ssh && chmod 700 ~/.ssh && printf %%s '%s' | base64 -d > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys",
		encoded)
	if _, _, err := c.RunExit(script); err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	return nil
}
