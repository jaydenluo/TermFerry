//go:build e2e

package e2e

import (
	"testing"
	"time"

	"termferry/internal/health"
	"termferry/internal/service"
)

// TestPasswordReopenedAlertRepeats 验证"密码登录被重新打开"的告警能持续触发。
//
// 这是一个真实缺陷的回归测试：
// 早期实现把 PasswordLoginDisabled 当作"探测到的瞬时状态"，
// 在检测到密码登录被重开时把它置为 false。
// 而告警条件是 enabled && PasswordLoginDisabled，
// 于是第一次告警后标记就被清掉了，后续体检再也不报警 —— 告警只响一次。
//
// 正确语义：PasswordLoginDisabled 记录的是"我们期望密码登录关闭"这一意图，
// 只有用户显式执行"开启密码登录"时才重置。
func TestPasswordReopenedAlertRepeats(t *testing.T) {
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

	key, err := svc.CreateKey(service.CreateKeyInput{Name: "alert_key", Comment: "e2e"})
	if err != nil {
		t.Fatalf("创建密钥失败: %v", err)
	}
	srv, err := svc.AddServer(service.ServerInput{
		Alias: "e2e-alert", Host: tg.Host, Port: tg.Port, User: tg.User,
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}

	// 托管并关闭密码登录
	prov, err := svc.Provision(service.ProvisionInput{
		ServerID: srv.ID, KeyID: key.ID, Password: tg.Pass,
		DisablePasswordLogin: true, SetPrimary: true,
	})
	if err != nil || !prov.Success {
		t.Fatalf("托管失败: %v %+v", err, prov)
	}
	if prov.PasswordAuthState != "disabled" {
		t.Fatalf("期望密码登录已关闭，实际 %s", prov.PasswordAuthState)
	}

	// 第一次体检：应正常
	res1, err := svc.CheckAll(nil)
	if err != nil {
		t.Fatalf("体检失败: %v", err)
	}
	if len(res1.Alerts) != 0 {
		t.Fatalf("首次体检不应有告警: %+v", res1.Alerts)
	}
	t.Log("首次体检正常")

	// 模拟"有人把密码登录重新打开"：直接在远端改回 yes
	reopenPassword(t, tg)

	// 第二次体检：应产生告警
	res2, err := svc.CheckAll(nil)
	if err != nil {
		t.Fatalf("体检失败: %v", err)
	}
	if len(res2.Alerts) != 1 {
		t.Fatalf("期望 1 条告警，实际 %d: %+v", len(res2.Alerts), res2.Results)
	}
	if res2.Alerts[0].Status != health.StatusPasswordReopened {
		t.Fatalf("告警状态错误: %s", res2.Alerts[0].Status)
	}
	t.Logf("检测到告警: %s", res2.Alerts[0].Message)

	// 关键：第三次体检仍应告警（回归点）
	res3, err := svc.CheckAll(nil)
	if err != nil {
		t.Fatalf("体检失败: %v", err)
	}
	if len(res3.Alerts) != 1 {
		t.Fatalf("告警只触发了一次 —— 回归！期望仍然告警，实际 %d 条", len(res3.Alerts))
	}
	t.Log("告警可持续触发（回归测试通过）")

	// 显式开启密码登录后，告警应停止
	if _, err := svc.EnablePasswordLogin(service.EnablePasswordLoginInput{ServerID: srv.ID}); err != nil {
		t.Fatalf("开启密码登录失败: %v", err)
	}
	res4, err := svc.CheckAll(nil)
	if err != nil {
		t.Fatalf("体检失败: %v", err)
	}
	if len(res4.Alerts) != 0 {
		t.Fatalf("用户已显式开启密码登录，不应再告警，实际 %d 条", len(res4.Alerts))
	}
	t.Log("显式开启密码登录后告警停止（符合预期）")
}

// reopenPassword 在远端把密码认证改回 yes。
func reopenPassword(t *testing.T, tg target) {
	script := `
for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do
  [ -f "$f" ] || continue
  sed -i -E 's/^[[:space:]]*PasswordAuthentication[[:space:]]+no/PasswordAuthentication yes/I' "$f" || true
done
/usr/sbin/sshd -t
p=$(pgrep -x sshd | head -1); [ -n "$p" ] && kill -HUP "$p" || true
sleep 1
`
	runInContainer(t, script)
	// 等待重载完成
	time.Sleep(500 * time.Millisecond)
}
