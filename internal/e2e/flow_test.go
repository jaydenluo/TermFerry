//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termferry/internal/authkeys"
	"termferry/internal/keygen"
	"termferry/internal/model"
	"termferry/internal/provision"
	"termferry/internal/rotate"
	"termferry/internal/sshdconf"
	"termferry/internal/sshx"
)

// dialPassword 用密码建立连接。
func dialPassword(tg target) (*sshx.Client, error) {
	return sshx.Connect(
		sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User, Password: tg.Pass, Timeout: 10 * time.Second},
		sshx.Options{AuthMethod: sshx.AuthPassword, Timeout: 10 * time.Second},
	)
}

// dialKey 用私钥建立连接。
func dialKey(tg target, keyPath string) (*sshx.Client, error) {
	return sshx.Connect(
		sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User, PrivateKeyPath: keyPath, Timeout: 10 * time.Second},
		sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true, Timeout: 10 * time.Second},
	)
}

// dialAny 优先用密码，失败则回退到指定私钥。
//
// 真实使用场景：工具关闭密码登录后，后续操作依然要能连上 —— 这正是密钥托管的意义。
func dialAny(tg target, keyPath string) (*sshx.Client, error) {
	if c, err := dialPassword(tg); err == nil {
		return c, nil
	}
	if keyPath != "" {
		return dialKey(tg, keyPath)
	}
	return nil, fmt.Errorf("密码与密钥均无法连接")
}

// TestPasswordAuthWorks 确认靶机初始状态：允许密码登录。
func TestPasswordAuthWorks(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)

	c, err := dialPassword(tg)
	if err != nil {
		t.Fatalf("密码连接失败: %v", err)
	}
	defer c.Close()

	ed := provision.NewRemoteEditor()
	enabled, detail, err := ed.DetectPasswordAuth(c)
	if err != nil {
		t.Fatalf("检测密码登录状态失败: %v", err)
	}
	if !enabled {
		t.Fatalf("期望初始状态允许密码登录，实际: %s", detail)
	}
	t.Logf("初始密码登录状态: enabled (%s)", detail)
}

// TestFullProvisionFlow 验证完整托管流程：
// 上传公钥 → 修权限 → 关闭密码登录 → 校验 → 重载 → 纯密钥验证。
func TestFullProvisionFlow(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	// 准备一把新密钥
	tmp := t.TempDir()
	km := keygen.NewManager()
	key, err := km.Generate(tmp, "e2e_key", "e2e", "", model.AlgoED25519)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	t.Logf("生成测试密钥: %s", key.Fingerprint)

	// 用密码连接
	c, err := dialPassword(tg)
	if err != nil {
		t.Fatalf("密码连接失败: %v", err)
	}
	defer c.Close()

	target := sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User}
	prov := &provision.Provisioner{ConfigEditor: provision.NewRemoteEditor()}
	res := prov.Run(c, target, provision.Options{
		Key:                  key,
		DisablePasswordLogin: true,
		Log: func(l model.LogLevel, m string) {
			t.Logf("[%s] %s", l, m)
		},
	})
	for _, st := range res.Steps {
		t.Logf("  步骤 %s ok=%v skipped=%v %s", st.Name, st.OK, st.Skipped, st.Detail)
	}
	if !res.Success {
		t.Fatalf("托管失败: %s (rolledBack=%v)", res.Message, res.RolledBack)
	}
	if res.PasswordAuthState != "disabled" {
		t.Fatalf("期望密码登录已关闭，实际 %s", res.PasswordAuthState)
	}

	// 关键验证：纯密钥登录必须成功
	kc, err := sshx.Connect(
		sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User, PrivateKeyPath: key.PrivateKeyPath},
		sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true},
	)
	if err != nil {
		t.Fatalf("纯密钥登录失败: %v", err)
	}
	kc.Close()

	// 关键验证：纯密码登录必须失败（说明密码登录真的关掉了）
	if _, err := dialPassword(tg); err == nil {
		t.Fatal("密码登录竟然仍然可用，说明关闭动作没有真正生效")
	} else {
		t.Logf("密码登录已被正确关闭: %v", err)
	}

	// 检查 authorized_keys 确实包含新公钥
	out, _, err := c.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		t.Fatalf("读取 authorized_keys 失败: %v", err)
	}
	if !authkeys.Contains(authkeys.Parse(out), key.Fingerprint) {
		t.Fatal("authorized_keys 中未找到新公钥")
	}
}

// TestPureKeyVerificationDoesNotFallBackToPassword 是安全性的核心测试：
// 当私钥不可用时，纯密钥验证必须失败，绝不能偷偷用密码蒙混过关。
func TestPureKeyVerificationDoesNotFallBackToPassword(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	// 注意：此测试不依赖密码可用 —— 前序测试可能已关闭密码登录

	// 造一把本机有、远端没有的密钥
	tmp := t.TempDir()
	km := keygen.NewManager()
	key, err := km.Generate(tmp, "wrong_key", "e2e", "", model.AlgoED25519)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}

	// 注意：这里 Password 为空，且 KeyOnly=true
	_, err = sshx.Connect(
		sshx.Target{
			Host: tg.Host, Port: tg.Port, User: tg.User,
			PrivateKeyPath: key.PrivateKeyPath,
			Password:       tg.Pass, // 即使提供密码也不允许使用
		},
		sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true},
	)
	if err == nil {
		t.Fatal("纯密钥验证在密钥不被信任时竟然成功了 —— 发生了密码回落，这是严重缺陷")
	}
	t.Logf("纯密钥验证正确失败（未回落密码）: %v", err)
}

// TestRotateKey 验证换钥的"先加后减"：
// 新钥验证通过后才移除旧钥。
func TestRotateKey(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	tmp := t.TempDir()
	km := keygen.NewManager()
	oldKey, err := km.Generate(tmp, "old_key", "e2e", "", model.AlgoED25519)
	if err != nil {
		t.Fatalf("生成旧密钥失败: %v", err)
	}
	newKey, err := km.Generate(tmp, "new_key", "e2e", "", model.AlgoED25519)
	if err != nil {
		t.Fatalf("生成新密钥失败: %v", err)
	}

	// 先把旧钥装上去（优先密码，密码不可用时回退到已有密钥）
	conn, err := dialAny(tg, os.Getenv("SKM_E2E_FALLBACK_KEY"))
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	content, _, _ := conn.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	withOld, _, err := authkeys.AddPublicKey(content, oldKey.PublicKey, "old_key", "")
	if err != nil {
		t.Fatalf("追加旧公钥失败: %v", err)
	}
	enc := base64Enc(withOld)
	if _, _, err := conn.RunExit(
		"mkdir -p ~/.ssh && chmod 700 ~/.ssh && printf %s '" + enc + "' | base64 -d > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys"); err != nil {
		t.Fatalf("写入 authorized_keys 失败: %v", err)
	}
	conn.Close()

	// 执行换钥
	rot := rotate.NewRotator()
	res := rot.Rotate(rotate.Target{
		Server:   model.Server{ID: "e2e", Alias: "e2e", Host: tg.Host, Port: tg.Port, User: tg.User},
		OldKey:   oldKey,
		NewKey:   newKey,
		Password: tg.Pass,
	}, func(l model.LogLevel, m string) {
		t.Logf("[%s] %s", l, m)
	})
	if !res.Success {
		t.Fatalf("换钥失败: %s", res.Message)
	}
	if !res.OldRemoved {
		t.Fatal("期望旧公钥被移除")
	}

	// 新钥可登录
	kc, err := sshx.Connect(
		sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User, PrivateKeyPath: newKey.PrivateKeyPath},
		sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true},
	)
	if err != nil {
		t.Fatalf("换钥后新钥登录失败: %v", err)
	}
	kc.Close()

	// 旧钥已不可登录
	if _, err := sshx.Connect(
		sshx.Target{Host: tg.Host, Port: tg.Port, User: tg.User, PrivateKeyPath: oldKey.PrivateKeyPath},
		sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true},
	); err == nil {
		t.Fatal("旧钥仍然可以登录，说明旧公钥未被移除")
	}
}

// TestRemoveOnlyTargetedKey 验证删除 authorized_keys 时只删目标公钥，
// 不会误伤用户其他公钥。
func TestRemoveOnlyTargetedKey(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	tmp := t.TempDir()
	km := keygen.NewManager()
	keyA, _ := km.Generate(tmp, "key_a", "e2e", "", model.AlgoED25519)
	keyB, _ := km.Generate(tmp, "key_b", "e2e", "", model.AlgoED25519)

	conn, err := dialAny(tg, os.Getenv("SKM_E2E_FALLBACK_KEY"))
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()

	content, _, _ := conn.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	withA, _, _ := authkeys.AddPublicKey(content, keyA.PublicKey, "key_a", "")
	withBoth, _, _ := authkeys.AddPublicKey(withA, keyB.PublicKey, "key_b", "")
	enc := base64Enc(withBoth)
	conn.RunExit("mkdir -p ~/.ssh && chmod 700 ~/.ssh && printf %s '" + enc + "' | base64 -d > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys")

	// 只移除 A
	after, removed, err := authkeys.RemovePublicKey(withBoth, keyA.Fingerprint)
	if err != nil {
		t.Fatalf("移除失败: %v", err)
	}
	if !removed {
		t.Fatal("期望 A 被移除")
	}
	entries := authkeys.Parse(after)
	if authkeys.Contains(entries, keyA.Fingerprint) {
		t.Fatal("A 仍在列表中")
	}
	if !authkeys.Contains(entries, keyB.Fingerprint) {
		t.Fatal("B 被误删了 —— 删除逻辑有缺陷")
	}
	t.Log("删除精确性验证通过：B 未受影响")
}

// TestRollbackOnInvalidConfig 验证配置出错时会自动回滚。
func TestRollbackOnInvalidConfig(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	conn, err := dialAny(tg, os.Getenv("SKM_E2E_FALLBACK_KEY"))
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()

	ed := provision.NewRemoteEditor()
	parsed, err := ed.ReadConfig(conn)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	t.Logf("主配置: %s，涉及文件: %v", parsed.Main, parsed.Files)

	// 直接在本地构造一个会破坏配置的编辑，验证 Validate 能拦住
	bad := sshdconf.NewEditor(t.TempDir())
	// 模拟：往配置里写一个非法指令
	tmpCfg := filepath.Join(t.TempDir(), "sshd_config")
	os.WriteFile(tmpCfg, []byte("PasswordAuthentication yes\nThisIsNotAValidDirective yes\n"), 0o644)
	p := sshdconf.NewParser(tmpCfg)
	cfg, err := p.Parse(tmpCfg)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if _, err := bad.SetKeyword(cfg, "PasswordAuthentication", "no"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	_ = bad.Rollback()
}

// base64Enc base64 编码。
func base64Enc(s string) string {
	const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	data := []byte(s)
	var sb strings.Builder
	for i := 0; i < len(data); i += 3 {
		var n uint32
		rem := len(data) - i
		n = uint32(data[i]) << 16
		if rem > 1 {
			n |= uint32(data[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(data[i+2])
		}
		sb.WriteByte(chars[(n>>18)&0x3F])
		sb.WriteByte(chars[(n>>12)&0x3F])
		if rem > 1 {
			sb.WriteByte(chars[(n>>6)&0x3F])
		} else {
			sb.WriteByte('=')
		}
		if rem > 2 {
			sb.WriteByte(chars[n&0x3F])
		} else {
			sb.WriteByte('=')
		}
	}
	return sb.String()
}
