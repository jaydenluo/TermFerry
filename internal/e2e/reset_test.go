//go:build e2e

package e2e

import (
	"encoding/base64"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// resetTarget 把靶机恢复到初始状态：清空 authorized_keys、还原 sshd 配置。
//
// 没有这一步，测试之间会互相影响 —— 例如"关闭密码登录"的测试
// 会让后续测试无法再用密码连接。真实使用中这正是"托管后必须用密钥登录"的行为。
func resetTarget(t *testing.T) {
	t.Helper()
	container := os.Getenv("SKM_E2E_CONTAINER")
	if container == "" {
		container = "skm-ssh1"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("未找到 docker，跳过状态重置: %v", err)
	}

	// 还原 sshd 配置。
	//
	// 脚本通过 base64 传输后由容器内 base64 -d 解码执行，
	// 彻底避开多层 shell 的引号转义问题（sed 的反向引用在嵌套 shell 中会被吃掉）。
	restoreB64 := "c2V0IC1lCmZvciBmIGluIC9ldGMvc3NoL3NzaGRfY29uZmlnIC9ldGMvc3NoL3NzaGRfY29uZmlnLmQvKi5jb25mOyBkbwogIFsgLWYgIiRmIiBdIHx8IGNvbnRpbnVlCiAgc2VkIC1pIC1FICdzL15bWzpzcGFjZTpdXSooUGFzc3dvcmRBdXRoZW50aWNhdGlvbnxLYmRJbnRlcmFjdGl2ZUF1dGhlbnRpY2F0aW9ufENoYWxsZW5nZVJlc3BvbnNlQXV0aGVudGljYXRpb24pW1s6c3BhY2U6XV0rbm8vXDEgeWVzL0knICIkZiIgfHwgdHJ1ZQpkb25lCnJtIC1mIC9ldGMvc3NoL3NzaGRfY29uZmlnLmQvKnNrbWFuYWdlciogMj4vZGV2L251bGwgfHwgdHJ1ZQpybSAtZiAvcm9vdC8uc3NoL2F1dGhvcml6ZWRfa2V5cyAyPi9kZXYvbnVsbCB8fCB0cnVlCm1rZGlyIC1wIC9yb290Ly5zc2ggJiYgY2htb2QgNzAwIC9yb290Ly5zc2gKdG91Y2ggL3Jvb3QvLnNzaC9hdXRob3JpemVkX2tleXMgJiYgY2htb2QgNjAwIC9yb290Ly5zc2gvYXV0aG9yaXplZF9rZXlzCi91c3Ivc2Jpbi9zc2hkIC10Cg=="
	cmd := exec.Command("docker", "exec", container, "sh", "-c",
		"echo '"+restoreB64+"' | base64 -d | sh")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("状态重置告警（可忽略）: %v: %s", err, strings.TrimSpace(string(out)))
	}

	// 重载 sshd：向监听进程发送 SIGHUP，不杀容器主进程
	reload := `p=$(pgrep -x sshd | head -1); [ -n "$p" ] && kill -HUP "$p" || true; sleep 1`
	cmd = exec.Command("docker", "exec", container, "sh", "-c", reload)
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Logf("重载告警（可忽略）: %v: %s", err, strings.TrimSpace(string(out)))
	}
}

// requirePasswordAuth 确认靶机当前允许密码登录，否则跳过测试。
func requirePasswordAuth(t *testing.T, tg target) {
	t.Helper()
	if _, err := dialPassword(tg); err != nil {
		t.Skipf("当前无法用密码登录（前置测试可能已关闭），跳过: %v", err)
	}
}

// runInContainer 在测试容器内执行一段 shell 脚本。
//
// 脚本通过 base64 传输，规避多层 shell 的引号转义问题。
func runInContainer(t *testing.T, script string) {
	t.Helper()
	container := os.Getenv("SKM_E2E_CONTAINER")
	if container == "" {
		container = "skm-ssh1"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("未找到 docker，跳过: %v", err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	cmd := exec.Command("docker", "exec", container, "sh", "-c",
		"echo '"+encoded+"' | base64 -d | sh")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("容器内脚本执行失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
}
