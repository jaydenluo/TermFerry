// Package keytest 实现「用指定密钥实际登录一次服务器」的连通性验证。
//
// 为什么单独成包：
// 这类验证与体检（health）目标不同 —— 体检回答「这台机器整体健康吗」，
// 而这里回答的是更具体的问题：「这一把钥匙，现在还能不能登录这台机器」。
// 用户排查问题时需要的是后者：按密钥粒度、只针对这一把钥匙、立刻给出结论。
//
// 安全约束（与体检保持一致）：
//   - 只做纯密钥认证（KeyOnly），认证失败绝不回落到密码，
//     否则「密钥能用」会得到假阳性结论；
//   - 已知主机密钥时严格比对，防中间人；
//   - 只使用私钥路径，绝不读取、复制、返回私钥内容。
package keytest

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

// Result 是一次密钥登录测试的结果。
type Result struct {
	// Success 是否登录成功
	Success bool `json:"success"`
	// Message 面向用户的结果说明（成功时给出登录身份，失败时给出原因）
	Message string `json:"message"`
	// Detail 补充细节：命令输出、耗时等
	Detail string `json:"detail"`
	// AuthMethod 实际使用的认证方式
	AuthMethod string `json:"authMethod"`
	// HostKeyFingerprint 本次连接观察到的主机密钥指纹
	HostKeyFingerprint string `json:"hostKeyFingerprint"`
	// ElapsedMs 耗时（毫秒）
	ElapsedMs int64 `json:"elapsedMs"`
}

// Tester 执行密钥登录测试。
type Tester struct {
	// Connect 建立连接（默认 sshx.Connect，可注入以便测试）
	Connect func(t sshx.Target, o sshx.Options) (*sshx.Client, error)
}

// NewTester 创建测试器。
func NewTester() *Tester {
	return &Tester{Connect: sshx.Connect}
}

// Test 用指定密钥登录指定服务器并执行一条无害命令。
//
// key 为 nil、密钥没有私钥路径、密钥带口令未解锁等情况都会被明确告知，
// 而不是笼统地报「连接失败」—— 用户需要知道到底卡在哪一环。
func (t *Tester) Test(srv *model.Server, key *model.Key, routed ...sshx.Target) Result {
	start := time.Now()
	res := Result{}

	finish := func(r Result) Result {
		r.ElapsedMs = time.Since(start).Milliseconds()
		return r
	}

	if srv == nil {
		res.Message = "服务器不存在"
		return finish(res)
	}
	if key == nil {
		res.Message = "密钥不存在"
		return finish(res)
	}
	if key.PrivateKeyPath == "" {
		res.Message = fmt.Sprintf("密钥「%s」没有记录本机私钥路径，无法用它登录", key.Name)
		res.Detail = "这台机器上只登记了公钥，私钥由你自行保管。"
		return finish(res)
	}
	if key.HasPassphrase {
		res.Message = fmt.Sprintf("密钥「%s」带口令，需要先通过 ssh-agent 解锁", key.Name)
		res.Detail = "请先执行 ssh-add 加载该私钥，再重新测试。"
		return finish(res)
	}

	target := sshx.Target{Host: srv.Host, Port: srv.Port, User: srv.User}
	if len(routed) > 0 {
		target = routed[0]
	}
	target.PrivateKeyPath = key.PrivateKeyPath
	opts := sshx.Options{
		AuthMethod:      sshx.AuthPublicKey,
		KeyOnly:         true, // 绝不回落密码，保证结论可信
		ExpectedHostKey: srv.HostKeyFingerprint,
		Timeout:         15 * time.Second,
	}

	conn, err := t.Connect(target, opts)
	if err != nil {
		res.Message = fmt.Sprintf("登录失败：%v", err)
		res.Detail = explainError(err)
		return finish(res)
	}
	defer conn.Close()

	res.HostKeyFingerprint = conn.HostKeyFingerprint
	res.AuthMethod = string(conn.AuthMethod)

	// 真正跑一条命令：握手成功不等于能执行命令，
	// 账号被锁定、无 shell、sudo 受限时都会在这里暴露。
	out, code, err := conn.RunExit(`printf '%s@%s' "$(whoami)" "$(hostname)"`)
	if err != nil {
		res.Message = fmt.Sprintf("登录成功但执行命令失败：%v", err)
		res.Detail = firstLine(out)
		return finish(res)
	}

	identity := strings.TrimSpace(out)
	res.Success = true
	res.Message = fmt.Sprintf("登录成功：%s", identity)
	res.Detail = fmt.Sprintf("以 %s 身份登录 %s:%d，命令退出码 %d", srv.User, srv.Host, srv.Port, code)
	return finish(res)
}

// explainError 把底层错误翻译成用户能据此行动的提示。
func explainError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, sshx.ErrAuthFailed), errors.Is(err, sshx.ErrKeyOnlyAuthRequired):
		return "认证被拒绝：这把私钥对应的公钥可能还没写进服务器的 authorized_keys，" +
			"或者已被移除。可在详情页点「开通密钥登录」重新下发公钥。"
	case errors.Is(err, sshx.ErrHostKeyMismatch):
		return "主机密钥与记录的指纹不符：服务器可能被重装或换过，" +
			"此时连接会被拒绝以防中间人。请确认机器身份后再决定是否更新记录。"
	default:
		return "请检查网络连通性、SSH 端口和防火墙规则。"
	}
}

// firstLine 取输出的第一行并去掉首尾空白。
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
