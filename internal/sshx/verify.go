package sshx

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// VerifyOptions 是登录验证的行为控制。
type VerifyOptions struct {
	// Target 目标机
	Target Target
	// AuthOptions 认证选项（KeyOnly 应为 true）
	AuthOptions Options
	// Attempts 总尝试次数
	Attempts int
	// BaseDelay 初始退避
	BaseDelay time.Duration
	// MaxDelay 最大退避
	MaxDelay time.Duration
}

// DefaultVerifyOptions 返回默认的验证重试策略。
func DefaultVerifyOptions(t Target, opts Options) VerifyOptions {
	return VerifyOptions{
		Target:      t,
		AuthOptions: opts,
		Attempts:    4,
		BaseDelay:   500 * time.Millisecond,
		MaxDelay:    3 * time.Second,
	}
}

// VerifyLogin 验证能否登录，并在服务重启窗口导致的瞬时失败时退避重试。
//
// 为什么需要重试：
// sshd 收到 SIGHUP 后会关闭并重新绑定监听套接字，这个瞬间内新建连接
// 会被 reset 或 EOF。这是真实的生产行为（不只是容器环境），
// 因此 reload 之后的验证连接必须允许短暂失败。
//
// 关键区分：
//   - 连接建立失败（reset / refused / EOF / timeout）→ 属于重启窗口，重试；
//   - 认证失败（密钥不被接受）→ 立即失败，重试只会掩盖真实问题。
func VerifyLogin(vopts VerifyOptions) error {
	attempts := vopts.Attempts
	if attempts <= 0 {
		attempts = 1
	}
	base := vopts.BaseDelay
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	maxDelay := vopts.MaxDelay
	if maxDelay <= 0 {
		maxDelay = 3 * time.Second
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		err := verifyOnce(vopts)
		if err == nil {
			return nil
		}
		lastErr = err

		// 认证类错误不可重试
		if errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrKeyOnlyAuthRequired) {
			return err
		}
		if !IsTransient(err) {
			return err
		}
		if attempt < attempts {
			delay := base * time.Duration(1<<(attempt-1))
			if delay > maxDelay {
				delay = maxDelay
			}
			time.Sleep(delay)
		}
	}
	return lastErr
}

// verifyOnce 尝试一次登录并执行一条无害命令。
func verifyOnce(vopts VerifyOptions) error {
	c, err := Connect(vopts.Target, vopts.AuthOptions)
	if err != nil {
		return classify(err)
	}
	defer c.Close()
	if _, _, err := c.RunExit("true"); err != nil {
		return fmt.Errorf("登录后命令执行失败: %w", err)
	}
	return nil
}

// classify 给连接错误打上「可重试」标记。
func classify(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrAuthFailed) || errors.Is(err, ErrKeyOnlyAuthRequired) ||
		errors.Is(err, ErrHostKeyMismatch) {
		return err
	}
	msg := err.Error()
	transientMarkers := []string{
		"connection reset by peer",
		"connection refused",
		"EOF",
		"broken pipe",
		"i/o timeout",
		"connection timed out",
		"no route to host",
		"server closed",
		"unexpected message",
	}
	for _, m := range transientMarkers {
		if strings.Contains(msg, m) {
			return &TransientError{err: err}
		}
	}
	// net.Error 的超时同样可重试
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &TransientError{err: err}
	}
	return err
}

// TransientError 表示可重试的瞬时错误。
type TransientError struct {
	err error
}

func (e *TransientError) Error() string { return e.err.Error() }
func (e *TransientError) Unwrap() error { return e.err }

// IsTransient 判断错误是否为瞬时可重试错误。
func IsTransient(err error) bool {
	var te *TransientError
	if errors.As(err, &te) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}
