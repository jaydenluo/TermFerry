// 验证密钥使用限制（authorized_keys 前置选项）真的写到了远端。
//
// 运行：SKM_WS_HOST=127.0.0.1 go test ./internal/e2e/ -tags e2e -run TestKeyOptionsOnRemote -v
package e2e

import (
	"os"
	"strings"
	"testing"

	"termferry/internal/service"
)

// TestKeyOptionsOnRemote 走完整流程：开通 → 检查远端 authorized_keys 是否带限制。
func TestKeyOptionsOnRemote(t *testing.T) {
	host := os.Getenv("SKM_WS_HOST")
	if host == "" {
		t.Skip("未设置 SKM_WS_HOST")
	}

	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	defer svc.Close()

	srv, err := svc.AddServer(service.ServerInput{
		Alias: "opts", Host: host, Port: 22222, User: "root", Password: "TestPass123!",
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}
	if err := svc.SavePassword(srv.ID, "TestPass123!"); err != nil {
		t.Fatalf("保存密码失败: %v", err)
	}
	defer svc.ForgetPassword(srv.ID)

	// 建一把带限制的密钥
	key, err := svc.CreateKey(service.CreateKeyInput{
		Name:      "opts-key",
		Comment:   "skmanager:opts-key",
		Algorithm: "ed25519",
		Options:   `no-port-forwarding,no-agent-forwarding`,
	})
	if err != nil {
		t.Fatalf("创建密钥失败: %v", err)
	}
	t.Logf("密钥 %s 的限制：%s", key.Name, key.Options)

	// 开通密钥登录
	res, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: key.ID, Password: "TestPass123!",
	})
	if err != nil {
		t.Fatalf("开通失败: %v", err)
	}
	if !res.Success {
		t.Fatalf("开通未成功: %s", res.Message)
	}

	// 建立工作台连接（用于执行远程命令查看 authorized_keys）
	if _, err := svc.OpenWorkspace(srv.ID, ""); err != nil {
		t.Fatalf("建立工作台失败: %v", err)
	}
	defer svc.CloseWorkspace(srv.ID)

	// 检查远端 authorized_keys
	out, err := svc.RunRemoteCommand(srv.ID, "cat ~/.ssh/authorized_keys")
	if err != nil {
		t.Fatalf("读取远端 authorized_keys 失败: %v", err)
	}
	t.Logf("远端 authorized_keys:\n%s", strings.TrimSpace(out))

	if !strings.Contains(out, "no-port-forwarding") {
		t.Errorf("远端 authorized_keys 缺少 no-port-forwarding 限制:\n%s", out)
	}
	// 限制必须写在公钥前面
	idxLimit := strings.Index(out, "no-port-forwarding")
	idxKey := strings.Index(out, "ssh-ed25519")
	if idxLimit < 0 || idxKey < 0 || idxLimit > idxKey {
		t.Errorf("限制选项应写在公钥前面，实际:\n%s", out)
	}

	// 重新开通（限制不变）不应重复写入
	res2, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: key.ID, Password: "TestPass123!",
	})
	if err != nil {
		t.Fatalf("重复开通失败: %v", err)
	}
	if !res2.Success {
		t.Fatalf("重复开通未成功: %s", res2.Message)
	}
	out2, _ := svc.RunRemoteCommand(srv.ID, "cat ~/.ssh/authorized_keys")
	if strings.Count(out2, "ssh-ed25519") != 1 {
		t.Errorf("重复开通后公钥应仍只有一条，实际 %d 条:\n%s", strings.Count(out2, "ssh-ed25519"), out2)
	}

	t.Log("✅ 使用限制已正确写入远端 authorized_keys")

	// 12) 会挡住自己的限制（from= 排除当前来源）应当导致验证失败并回滚
	blocked, err := svc.CreateKey(service.CreateKeyInput{
		Name:      "blocked-key",
		Comment:   "skmanager:blocked",
		Algorithm: "ed25519",
		Options:   `from="10.255.255.0/24"`,
	})
	if err != nil {
		t.Fatalf("创建受限密钥失败: %v", err)
	}
	res3, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: blocked.ID, Password: "TestPass123!",
	})
	if err != nil {
		t.Fatalf("开通失败: %v", err)
	}
	if res3.Success {
		t.Errorf("来源被 from= 挡住时不应该判定为成功")
	}
	if !strings.Contains(res3.Message, "from=") {
		t.Errorf("失败信息应提示 from= 限制，实际: %s", res3.Message)
	}
	t.Logf("✅ from= 挡住自己时正确失败并给出提示: %s", res3.Message)

	// 回滚后密码登录应仍然可用（不能把人锁在门外）
	out3, err := svc.RunRemoteCommand(srv.ID, "echo still-alive")
	if err != nil {
		t.Fatalf("回滚后密码登录不可用: %v", err)
	}
	if !strings.Contains(out3, "still-alive") {
		t.Errorf("回滚后密码登录异常: %q", out3)
	}
	t.Log("✅ 失败后已回滚，密码登录仍然可用")
}
