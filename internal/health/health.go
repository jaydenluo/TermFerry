// Package health 实现健康检查：验证密钥是否还能登录，并检测密码登录是否被重新打开。
package health

import (
	"fmt"
	"strings"
	"time"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

// Status 体检结果状态。
type Status string

const (
	// StatusOK 一切正常
	StatusOK Status = "ok"
	// StatusKeyFailed 密钥无法登录
	StatusKeyFailed Status = "key_failed"
	// StatusPasswordReopened 密码登录被重新打开（安全告警）
	StatusPasswordReopened Status = "password_reopened"
	// StatusNoBinding 未绑定密钥
	StatusNoBinding Status = "no_binding"
	// StatusError 检查过程出错
	StatusError Status = "error"
)

// Result 是一次体检的结果。
type Result struct {
	ServerID string `json:"serverId"`
	Server   string `json:"server"`
	Status   Status `json:"status"`
	Message  string `json:"message"`
	// PasswordAuthState 服务端实测密码登录状态
	PasswordAuthState string    `json:"passwordAuthState"`
	CheckedAt         time.Time `json:"checkedAt"`
}

// Checker 执行健康检查。
type Checker struct {
	// Connect 建立连接
	Connect func(t sshx.Target, o sshx.Options) (*sshx.Client, error)
	// DetectPasswordAuth 检测密码登录状态
	DetectPasswordAuth func(c *sshx.Client) (bool, string, error)
}

// NewChecker 创建体检器。
func NewChecker() *Checker {
	return &Checker{
		Connect:            sshx.Connect,
		DetectPasswordAuth: detectPasswordAuth,
	}
}

// detectPasswordAuth 默认实现：通过 sshd -T 读取最终生效配置。
func detectPasswordAuth(c *sshx.Client) (bool, string, error) {
	out, _, err := c.RunExit("sshd -T 2>/dev/null | grep -Ei '^(passwordauthentication|kbdinteractiveauthentication|challengeresponseauthentication)' || true")
	if err != nil {
		return false, "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var reasons []string
	seen := false
	for _, ln := range lines {
		parts := strings.Fields(strings.TrimSpace(ln))
		if len(parts) < 2 {
			continue
		}
		seen = true
		if !strings.EqualFold(parts[1], "no") {
			reasons = append(reasons, parts[0]+"="+parts[1])
		}
	}
	if !seen {
		return true, "无法读取 sshd -T（可能需要 root），状态未知", nil
	}
	if len(reasons) == 0 {
		return false, "密码认证已关闭", nil
	}
	return true, "密码认证仍开启: " + strings.Join(reasons, ", "), nil
}

// Check 对单台服务器执行体检。
func (c *Checker) Check(s *model.Server, key *model.Key, routed ...sshx.Target) Result {
	res := Result{
		ServerID:  s.ID,
		Server:    s.Alias,
		Status:    StatusError,
		CheckedAt: time.Now(),
	}

	if key == nil || key.PrivateKeyPath == "" {
		res.Status = StatusNoBinding
		res.Message = "该服务器没有绑定可用密钥，跳过检查"
		return res
	}

	// 1) 纯密钥登录验证
	target := sshx.Target{Host: s.Host, Port: s.Port, User: s.User}
	if len(routed) > 0 {
		target = routed[0]
	}
	target.PrivateKeyPath = key.PrivateKeyPath
	opts := sshx.Options{
		AuthMethod:      sshx.AuthPublicKey,
		KeyOnly:         true,
		ExpectedHostKey: s.HostKeyFingerprint,
		Timeout:         15 * time.Second,
	}
	conn, err := c.Connect(target, opts)
	if err != nil {
		res.Status = StatusKeyFailed
		res.Message = fmt.Sprintf("密钥登录失败: %v", err)
		return res
	}
	defer conn.Close()

	// 2) 检测密码登录状态
	enabled, detail, derr := c.DetectPasswordAuth(conn)
	if derr != nil {
		res.Status = StatusOK
		res.Message = "密钥登录正常（密码登录状态检测失败: " + derr.Error() + "）"
		res.PasswordAuthState = "unknown"
		return res
	}
	if enabled {
		res.PasswordAuthState = "enabled"
	} else {
		res.PasswordAuthState = "disabled"
	}

	// 3) 判定结果
	// 关键：如果之前我们关闭过密码登录，现在又被打开了 → 这是告警而非普通状态
	if enabled && s.PasswordLoginDisabled {
		res.Status = StatusPasswordReopened
		res.Message = "⚠ 密码登录已被重新开启（此前已关闭），请确认是否为预期变更。" + detail
		return res
	}
	if enabled {
		res.Status = StatusOK
		res.Message = "密钥登录正常。" + detail
		return res
	}
	res.Status = StatusOK
	res.Message = "密钥登录正常，密码登录已关闭。" + detail
	return res
}
