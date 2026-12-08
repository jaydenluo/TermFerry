package authkeys

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testPubKey 生成一把真实的 ed25519 公钥（authorized_keys 里的 base64 必须是合法公钥）。
func testPubKey(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成测试密钥失败: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("转换公钥失败: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

// TestAddPublicKeyWithOptions 验证前置选项（权限限制）能正确写入 authorized_keys。
func TestAddPublicKeyWithOptions(t *testing.T) {
	pub := testPubKey(t) + " skmanager:test"

	// 1) 无限制：只有公钥和注释
	content, changed, err := AddPublicKey("", pub, "skmanager:test", "")
	if err != nil {
		t.Fatalf("添加失败: %v", err)
	}
	if !changed {
		t.Errorf("首次添加应报告有变化")
	}
	if strings.Contains(content, "from=") {
		t.Errorf("无限制时不应写入选项: %q", content)
	}

	// 2) 带限制：选项写在公钥前面
	opts := `from="10.0.0.0/8",no-port-forwarding,no-agent-forwarding`
	content2, changed2, err := AddPublicKey(content, pub, "skmanager:test", opts)
	if err != nil {
		t.Fatalf("带选项添加失败: %v", err)
	}
	if !changed2 {
		t.Errorf("带限制添加应报告有变化")
	}
	entries := Parse(content2)
	if len(entries) != 1 {
		t.Fatalf("应有 1 条记录，实际 %d 条", len(entries))
	}
	if entries[0].Options != opts {
		t.Errorf("选项解析错误: %q，期望 %q", entries[0].Options, opts)
	}
	if !entries[0].Valid {
		t.Errorf("记录应被识别为合法公钥")
	}
	t.Logf("写入结果: %q", strings.TrimSpace(content2))

	// 3) 重复添加同样限制：不应变化
	_, changed3, err := AddPublicKey(content2, pub, "skmanager:test", opts)
	if err != nil {
		t.Fatalf("重复添加失败: %v", err)
	}
	if changed3 {
		t.Errorf("选项相同的重复添加不应有变化")
	}

	// 4) 限制变了：就地更新那一行，而不是追加第二条
	newOpts := `from="192.168.1.0/24",no-pty`
	content4, changed4, err := AddPublicKey(content2, pub, "skmanager:test", newOpts)
	if err != nil {
		t.Fatalf("更新选项失败: %v", err)
	}
	if !changed4 {
		t.Errorf("限制变化应报告有变化")
	}
	entries4 := Parse(content4)
	if len(entries4) != 1 {
		t.Fatalf("更新后仍应只有 1 条记录，实际 %d 条: %q", len(entries4), content4)
	}
	if entries4[0].Options != newOpts {
		t.Errorf("选项未更新: %q，期望 %q", entries4[0].Options, newOpts)
	}
	t.Logf("更新后: %q", strings.TrimSpace(content4))

	// 5) 去掉限制：选项应被清空
	content5, changed5, err := AddPublicKey(content4, pub, "skmanager:test", "")
	if err != nil {
		t.Fatalf("清除选项失败: %v", err)
	}
	if !changed5 {
		t.Errorf("清除限制应报告有变化")
	}
	entries5 := Parse(content5)
	if len(entries5) != 1 {
		t.Fatalf("清除后应只有 1 条记录，实际 %d 条", len(entries5))
	}
	if entries5[0].Options != "" {
		t.Errorf("选项应被清空，实际 %q", entries5[0].Options)
	}
}

// TestAddPublicKeyKeepsOtherLines 验证不会误伤其他用户的公钥。
func TestAddPublicKeyKeepsOtherLines(t *testing.T) {
	other := testPubKey(t) + " another@hacker"
	existing := other + "\n"

	pub := testPubKey(t) + " skmanager:mine"
	content, _, err := AddPublicKey(existing, pub, "skmanager:mine", `no-pty`)
	if err != nil {
		t.Fatalf("添加失败: %v", err)
	}
	if !strings.Contains(content, "another@hacker") {
		t.Errorf("其他用户的公钥被破坏了: %q", content)
	}
	if !strings.Contains(content, "no-pty "+pub) {
		t.Errorf("新公钥没有带上限制: %q", content)
	}
}
