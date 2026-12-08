//go:build e2e

package e2e

import (
	"os"
	"testing"
	"time"

	"termferry/internal/service"
)

// TestServiceFullWorkflow 用真实的 service 层走完整业务流程：
// 建密钥 → 加服务器 → 托管 → 校验绑定 → 体检 → 换钥 → 反查 → 导出。
//
// 这一层验证的是"各模块能否正确协同"，与前面的单元/流程测试互补。
func TestServiceFullWorkflow(t *testing.T) {
	tg := getTarget(t)
	waitForSSH(t, tg)
	resetTarget(t)
	waitForSSH(t, tg)

	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	defer svc.Close()

	// --- 1. 创建密钥 ---
	key, err := svc.CreateKey(service.CreateKeyInput{
		Name:       "e2e_service_key",
		Comment:    "e2e",
		Passphrase: "",
	})
	if err != nil {
		t.Fatalf("创建密钥失败: %v", err)
	}
	t.Logf("创建密钥: %s (%s)", key.Name, key.Fingerprint)

	// --- 2. 添加服务器 ---
	srv, err := svc.AddServer(service.ServerInput{
		Alias:    "e2e-svc",
		Host:     tg.Host,
		Port:     tg.Port,
		User:     tg.User,
		Group:    "测试",
		Password: tg.Pass,
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}
	t.Logf("添加服务器: %s", srv.Alias)

	// --- 3. 一键托管（含关闭密码登录）---
	prov, err := svc.Provision(service.ProvisionInput{
		ServerID:             srv.ID,
		KeyID:                key.ID,
		Password:             tg.Pass,
		DisablePasswordLogin: true,
		SetPrimary:           true,
	})
	if err != nil {
		t.Fatalf("托管失败: %v", err)
	}
	if !prov.Success {
		t.Fatalf("托管未成功: %s", prov.Message)
	}
	if prov.PasswordAuthState != "disabled" {
		t.Fatalf("期望密码登录已关闭，实际 %s", prov.PasswordAuthState)
	}
	t.Logf("托管完成，密码登录状态: %s", prov.PasswordAuthState)

	// --- 4. 校验绑定关系已落库 ---
	servers, err := svc.ListServers()
	if err != nil {
		t.Fatalf("读取服务器列表失败: %v", err)
	}
	if len(servers) != 1 {
		t.Fatalf("期望 1 台服务器，实际 %d", len(servers))
	}
	s := servers[0]
	if s.PrimaryKeyID != key.ID {
		t.Fatalf("期望主密钥为 %s，实际 %s", key.ID, s.PrimaryKeyID)
	}
	if !s.PasswordLoginDisabled {
		t.Fatal("期望服务器记录标记为已关闭密码登录")
	}
	t.Logf("绑定关系已落库，主密钥指纹: %s", s.PrimaryFingerprint)

	// --- 5. 体检（此时密码已关闭，体检必须依然能用密钥工作）---
	check, err := svc.CheckAll(nil)
	if err != nil {
		t.Fatalf("体检失败: %v", err)
	}
	if check.Success != 1 {
		t.Fatalf("体检期望 1 台正常，实际 %d 正常 / %d 失败: %+v",
			check.Success, check.Failed, check.Results)
	}
	if check.Results[0].Status != "ok" {
		t.Fatalf("体检状态异常: %s - %s", check.Results[0].Status, check.Results[0].Message)
	}
	t.Logf("体检通过: %s", check.Results[0].Message)

	// --- 6. 换钥 ---
	newKey, err := svc.CreateKey(service.CreateKeyInput{Name: "e2e_rotated_key", Comment: "e2e"})
	if err != nil {
		t.Fatalf("创建新密钥失败: %v", err)
	}
	rot, err := svc.Rotate(service.RotateInput{
		ServerIDs: []string{srv.ID},
		NewKeyID:  newKey.ID,
	})
	if err != nil {
		t.Fatalf("换钥失败: %v", err)
	}
	if rot.Failed > 0 {
		t.Fatalf("换钥失败: %+v", rot.Results[0])
	}
	t.Logf("换钥完成: %s", rot.Results[0].Message)

	// --- 7. 反查密钥使用情况 ---
	usage, err := svc.GetKeyUsage(newKey.ID)
	if err != nil {
		t.Fatalf("反查密钥失败: %v", err)
	}
	if usage.ServerCount != 1 {
		t.Fatalf("期望新密钥被 1 台服务器使用，实际 %d", usage.ServerCount)
	}
	oldUsage, err := svc.GetKeyUsage(key.ID)
	if err != nil {
		t.Fatalf("反查旧密钥失败: %v", err)
	}
	if oldUsage.ServerCount != 0 {
		t.Fatalf("期望旧密钥已无服务器使用，实际 %d", oldUsage.ServerCount)
	}
	t.Logf("反查正确：新密钥 %d 台在用，旧密钥 %d 台在用", usage.ServerCount, oldUsage.ServerCount)

	// --- 8. 删除受保护的密钥应被拒绝 ---
	if err := svc.DeleteKey(newKey.ID); err == nil {
		t.Fatal("仍在使用的密钥竟然可以被删除，保护逻辑失效")
	} else {
		t.Logf("删除保护生效: %v", err)
	}

	// --- 9. 导出 ssh config ---
	cfg, err := svc.ExportSSHCfg(service.ExportSSHCfgInput{})
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	if len(cfg) == 0 {
		t.Fatal("导出内容为空")
	}
	t.Logf("导出 ssh config 片段:\n%s", cfg)

	// --- 10. 审计日志应记录全过程 ---
	audit, err := svc.RecentAudit(50)
	if err != nil {
		t.Fatalf("读取审计失败: %v", err)
	}
	if len(audit) < 4 {
		t.Fatalf("审计记录过少: %d", len(audit))
	}
	t.Logf("审计记录 %d 条", len(audit))
	for _, a := range audit {
		t.Logf("  [%s] %s → %s: %s", a.Time.Format("15:04:05"), a.Action, a.Result, a.Message)
	}

	_ = os.Getenv("SKM_E2E_HOST")
	_ = time.Now
}
