package provision

import (
	"fmt"
	"time"

	"termferry/internal/sshx"
)

// verifyKeyOnlyRetry 用指定私钥做纯密钥登录验证，连接建立失败时退避重试。
//
// 关键区分：
//   - 连接建立失败（reset / refused / EOF）→ 属于服务重启窗口，重试；
//   - 认证失败（密钥不被接受）→ 立即失败，重试只会掩盖真实问题。
//
// 重试逻辑统一由 sshx.VerifyLogin 实现，避免多处重复。
func (p *Provisioner) verifyKeyOnlyRetry(client *sshx.Client, target sshx.Target, opts Options) error {
	verifyTarget := target
	verifyTarget.PrivateKeyPath = opts.Key.PrivateKeyPath
	verifyOpts := sshx.Options{
		AuthMethod:      sshx.AuthPublicKey,
		KeyOnly:         true, // 绝不回落密码
		ExpectedHostKey: targetHostKey(client),
		Timeout:         15 * time.Second,
	}
	return sshx.VerifyLogin(sshx.DefaultVerifyOptions(verifyTarget, verifyOpts))
}

// verifyKeyOnlyOnce 尝试一次纯密钥登录（不重试）。
func verifyKeyOnlyOnce(client *sshx.Client, target sshx.Target, opts Options) error {
	verifyTarget := target
	verifyTarget.PrivateKeyPath = opts.Key.PrivateKeyPath
	verifyOpts := sshx.Options{
		AuthMethod:      sshx.AuthPublicKey,
		KeyOnly:         true,
		ExpectedHostKey: targetHostKey(client),
		Timeout:         15 * time.Second,
	}
	vc, err := sshx.Connect(verifyTarget, verifyOpts)
	if err != nil {
		return err
	}
	defer vc.Close()
	if _, _, err := vc.RunExit("true"); err != nil {
		return fmt.Errorf("密钥登录后命令执行失败: %w", err)
	}
	return nil
}
