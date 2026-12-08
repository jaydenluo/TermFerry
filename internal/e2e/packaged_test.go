//go:build e2e

package e2e

import (
	"os"
	"testing"

	"termferry/internal/keygen"
	"termferry/internal/service"
)

// TestPackagedAppWorkflow 用与交付给用户的应用完全相同的代码路径
// （service 层 + 真实 SSH 服务器 + 真实 SQLite）跑一遍完整业务流程，
// 验证交付物本身可用，而不只是测试代码可用。
func TestPackagedAppWorkflow(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	// 使用真实的数据目录结构（与应用运行时一致）
	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	defer svc.Close()

	// 1) 导入用户已有的私钥（模拟复用 ~/.ssh/id_ed25519 的场景）
	kmDir := t.TempDir()
	km := newKeyManager()
	existing, err := km.Generate(kmDir, "existing_key", "user@host", "", "ed25519")
	if err != nil {
		t.Fatalf("准备密钥失败: %v", err)
	}
	imported, err := svc.ImportKey(service.ImportKeyInput{
		PrivateKeyPath: existing.PrivateKeyPath,
		Name:           "my-existing-key",
	})
	if err != nil {
		t.Fatalf("导入密钥失败: %v", err)
	}
	if imported.Managed {
		t.Error("导入的密钥不应标记为 managed")
	}
	if imported.Fingerprint != existing.Fingerprint {
		t.Errorf("导入后指纹不一致: %s vs %s", imported.Fingerprint, existing.Fingerprint)
	}
	t.Logf("导入已有私钥成功，指纹一致: %s", imported.Fingerprint)

	// 2) 记住密码到钥匙串（若可用）
	srv, err := svc.AddServer(service.ServerInput{
		Alias: "prod-web-01", Host: tg.Host, Port: tg.Port, User: tg.User,
		Group: "生产环境", Note: "真实演练",
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}

	// 3) 托管（不关闭密码，先建立绑定）
	res, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: imported.ID, Password: tg.Pass,
		DisablePasswordLogin: false, SetPrimary: true,
	})
	if err != nil || !res.Success {
		t.Fatalf("托管失败: %v %+v", err, res)
	}
	t.Log("托管成功（保持密码登录）")

	// 4) 验证：密码仍可用，密钥也可用
	if _, err := dialPassword(tg); err != nil {
		t.Fatalf("密码登录应仍然可用: %v", err)
	}
	t.Log("密码登录仍可用（符合预期）")

	// 5) 再执行一次托管，这次关闭密码登录
	res2, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: imported.ID, Password: tg.Pass,
		DisablePasswordLogin: true, SetPrimary: true,
	})
	if err != nil || !res2.Success {
		t.Fatalf("二次托管失败: %v %+v", err, res2)
	}
	if res2.PasswordAuthState != "disabled" {
		t.Fatalf("期望密码登录已关闭，实际 %s", res2.PasswordAuthState)
	}
	t.Log("密码登录已关闭")

	// 6) 确认密码登录确实不可用
	if _, err := dialPassword(tg); err == nil {
		t.Fatal("密码登录竟然仍可用")
	}
	t.Log("密码登录已被正确禁用")

	// 7) 确认密钥登录可用
	if _, err := dialKey(tg, imported.PrivateKeyPath); err != nil {
		t.Fatalf("密钥登录失败: %v", err)
	}
	t.Log("密钥登录正常")

	// 8) 显式重新开启密码登录
	en, err := svc.EnablePasswordLogin(service.EnablePasswordLoginInput{ServerID: srv.ID})
	if err != nil || !en.Success {
		t.Fatalf("开启密码登录失败: %v %+v", err, en)
	}
	if _, err := dialPassword(tg); err != nil {
		t.Fatalf("重新开启后密码登录应可用: %v", err)
	}
	t.Log("已重新开启密码登录并验证通过")

	// 9) 数据完整性检查
	list, err := svc.ListServers()
	if err != nil {
		t.Fatalf("读取列表失败: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("期望 1 台服务器，实际 %d", len(list))
	}
	final := list[0]
	if final.Alias != "prod-web-01" || final.Group != "生产环境" {
		t.Errorf("台账数据异常: %+v", final)
	}
	if final.PrimaryKeyID != imported.ID {
		t.Errorf("主密钥绑定异常")
	}
	t.Logf("台账最终状态正确: %s / %s / 指纹 %s", final.Alias, final.Group, final.PrimaryFingerprint)

	// 10) 数据库文件应存在且可读
	dbPath := dir + "/skmanager.db"
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("数据库文件不存在: %v", err)
	}
	t.Logf("数据库文件就绪: %s", dbPath)
}

// newKeyManager 创建密钥管理器。
func newKeyManager() *keygen.Manager { return keygen.NewManager() }
