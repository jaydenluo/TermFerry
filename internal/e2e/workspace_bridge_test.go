// 启动一个终端并把 WebSocket 桥接信息打印出来（供 ws-terminal-test.mjs 使用）
//
// 运行：SKM_WS_HOST=127.0.0.1 go test ./internal/e2e/ -tags e2e -run TestTerminalBridgeHandshake -v
package e2e

import (
	"fmt"
	"os"
	"testing"
	"time"

	"termferry/internal/service"
	"termferry/internal/terminal"
)

// TestTerminalBridgeHandshake 验证「终端 → WebSocket → 浏览器」整条链路。
func TestTerminalBridgeHandshake(t *testing.T) {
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
		Alias: "ws-bridge", Host: host, Port: 22222, User: "root", Password: "TestPass123!",
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}
	if err := svc.SavePassword(srv.ID, "TestPass123!"); err != nil {
		t.Fatalf("保存密码失败: %v", err)
	}
	defer svc.ForgetPassword(srv.ID)

	if _, err := svc.OpenWorkspace(srv.ID, ""); err != nil {
		t.Fatalf("建立工作台失败: %v", err)
	}

	termID, err := svc.StartTerminal(srv.ID, 100, 30)
	if err != nil {
		t.Fatalf("开启终端失败: %v", err)
	}

	// 启动 WebSocket 服务（与应用里的实现一致）
	hub := terminal.New(func(id string) (terminal.Stream, bool) {
		s, ok := svc.GetTerminalStream(id)
		if !ok {
			return nil, false
		}
		return s, true
	}, "")
	_, err = hub.Start()
	if err != nil {
		t.Fatalf("启动 WebSocket 服务失败: %v", err)
	}
	defer hub.Stop()

	fmt.Printf("WS_URL=%s\n", hub.WSURL())
	fmt.Printf("TERM_ID=%s\n", termID)
	// 等待外部客户端（scripts/ws-terminal-test.mjs）完成桥接验证
	time.Sleep(90 * time.Second)
}
