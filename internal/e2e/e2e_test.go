//go:build e2e

// Package e2e 提供针对真实 OpenSSH 服务器的端到端测试。
//
// 这些测试需要 docker 容器提供的 SSH 服务：
//
//	docker run -d --name skm-ssh1 -p 2222:22 skm-testssh:latest
//
// 通过环境变量 SKM_E2E_HOST / SKM_E2E_PORT / SKM_E2E_PASS 配置目标机。
package e2e

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type target struct {
	Host string
	Port int
	User string
	Pass string
}

func getTarget(t *testing.T) target {
	t.Helper()
	host := os.Getenv("SKM_E2E_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := 2222
	if p := os.Getenv("SKM_E2E_PORT"); p != "" {
		if v, err := strconv.Atoi(p); err == nil {
			port = v
		}
	}
	user := os.Getenv("SKM_E2E_USER")
	if user == "" {
		user = "root"
	}
	pass := os.Getenv("SKM_E2E_PASS")
	if pass == "" {
		pass = "TestPass123!"
	}
	return target{Host: host, Port: port, User: user, Pass: pass}
}

// waitForSSH 等待 SSH 服务就绪。
//
// 注意：前一个测试可能已经关闭了密码登录，因此这里不能只探测密码连接，
// 而是以"服务端口可达且 SSH 握手能完成"为准。
func waitForSSH(t *testing.T, tg target) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if sshReachable(tg) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("SSH 服务在超时前未就绪")
}

// sshReachable 检查 SSH 服务是否可达（不要求认证成功）。
func sshReachable(tg target) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(tg.Host, strconv.Itoa(tg.Port)), 5*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	// 发送 SSH 版本号，等待服务端回应，确认服务确实在运行
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte("SSH-2.0-probe\r\n"))
	buf := make([]byte, 64)
	if _, err := c.Read(buf); err != nil {
		return false
	}
	return strings.HasPrefix(string(buf), "SSH-")
}
