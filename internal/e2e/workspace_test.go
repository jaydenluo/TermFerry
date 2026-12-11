// 远程工作台端到端验证（Go 侧，直接调用 service 层）
//
// 覆盖：连接 → 列目录 → 读文件 → 写文件（备份）→ 执行命令 → 交互式终端（PTY）
//
// 运行：SKM_DATA_DIR=/tmp/skm-ws-test go test ./internal/e2e/ -tags e2e -run TestRemoteWorkspace -v
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termferry/internal/model"
	"termferry/internal/service"
)

func TestRemoteWorkspace(t *testing.T) {
	host := os.Getenv("SKM_WS_HOST")
	if host == "" {
		t.Skip("未设置 SKM_WS_HOST")
	}
	port := 22222
	user := "root"
	pass := "TestPass123!"

	dir := t.TempDir()
	svc, err := service.New(dir)
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	defer svc.Close()

	// 1) 添加服务器
	srv, err := svc.AddServer(service.ServerInput{
		Alias:    "ws-target",
		Host:     host,
		Port:     port,
		User:     user,
		Password: pass,
	})
	if err != nil {
		t.Fatalf("添加服务器失败: %v", err)
	}
	t.Logf("已添加服务器 %s (id=%s)", srv.Alias, srv.ID)

	// 把密码存进系统钥匙串，模拟「添加服务器时勾了记住密码」
	if err := svc.SavePassword(srv.ID, pass); err != nil {
		t.Fatalf("保存密码到钥匙串失败: %v", err)
	}
	defer svc.ForgetPassword(srv.ID)

	// 2) 建立工作台连接（不传密码，应自动从钥匙串取）
	info, err := svc.OpenWorkspace(srv.ID, "")
	if err != nil {
		t.Fatalf("建立工作台连接失败: %v", err)
	}
	t.Logf("工作台已连接：%s@%s:%d 认证方式=%s 主目录=%s",
		info.User, info.Host, info.Port, info.AuthMethod, info.HomeDir)

	// 3) 列目录
	entries, err := svc.ListRemoteDir(srv.ID, "/root")
	if err != nil {
		t.Fatalf("列目录失败: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	t.Logf("目录 /root 条目: %v", names)
	if len(entries) == 0 {
		t.Errorf("目录 /root 应有条目")
	}

	// 4) 准备一个内容已知的文件（用唯一名字，保证测试可重复）
	target := fmt.Sprintf("/root/ws-test-%d.txt", time.Now().UnixNano())
	original := "hello-from-remote\n"
	if _, err := svc.RunRemoteCommand(srv.ID, fmt.Sprintf("printf '%%s' '%s' > %s", original, target)); err != nil {
		t.Fatalf("准备测试文件失败: %v", err)
	}

	// 5) 读文件
	content, err := svc.ReadRemoteFile(srv.ID, target)
	if err != nil {
		t.Fatalf("读文件失败: %v", err)
	}
	if !strings.Contains(content, "hello-from-remote") {
		t.Errorf("读到的内容不对: %q", content)
	}
	t.Logf("读到文件内容: %q", content)

	// 6) 拒绝旧版本的保存，再用当前版本保存并检查 .bak 备份。
	newContent := "edited-by-workspace\n"
	conflict, err := svc.WriteRemoteFileIfUnchanged(srv.ID, target, newContent, "stale-version\n")
	if err != nil || !conflict.Changed || conflict.Content != content {
		t.Fatalf("旧版本保存没有返回远端内容: %+v, %v", conflict, err)
	}
	saved, err := svc.WriteRemoteFileIfUnchanged(srv.ID, target, newContent, content)
	if err != nil || saved.Changed {
		t.Fatalf("写文件失败: %+v, %v", saved, err)
	}
	again, err := svc.ReadRemoteFile(srv.ID, target)
	if err != nil {
		t.Fatalf("回读文件失败: %v", err)
	}
	if again != newContent {
		t.Errorf("写回的内容不对: %q", again)
	}
	backup, err := svc.ReadRemoteFile(srv.ID, target+".bak")
	if err != nil {
		t.Fatalf("备份文件不存在: %v", err)
	}
	if !strings.Contains(backup, "hello-from-remote") {
		t.Errorf("备份内容不对: %q", backup)
	}
	t.Logf("写回成功，备份内容: %q", strings.TrimSpace(backup))

	// 7) 执行命令
	out, err := svc.RunRemoteCommand(srv.ID, "echo ws-command-ok && whoami")
	if err != nil {
		t.Fatalf("执行命令失败: %v", err)
	}
	if !strings.Contains(out, "ws-command-ok") {
		t.Errorf("命令输出不对: %q", out)
	}
	t.Logf("命令输出: %q", strings.TrimSpace(out))

	// 8) 交互式终端（PTY）
	termID, err := svc.StartTerminal(srv.ID, 100, 30)
	if err != nil {
		t.Fatalf("开启终端失败: %v", err)
	}
	t.Logf("终端已开启: %s", termID)

	stream, ok := svc.GetTerminalStream(termID)
	if !ok {
		t.Fatalf("取不到终端流")
	}

	// 写入一条命令并读取输出
	if _, err := stream.Write([]byte("echo ws-terminal-ok; tty; exit\n")); err != nil {
		t.Fatalf("写入终端失败: %v", err)
	}

	buf := make([]byte, 4096)
	var collected strings.Builder
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		n, err := stream.Read(buf)
		if n > 0 {
			collected.Write(buf[:n])
		}
		if err != nil {
			break
		}
		if strings.Contains(collected.String(), "ws-terminal-ok") && strings.Contains(collected.String(), "/dev/pts") {
			break
		}
	}
	got := collected.String()
	t.Logf("终端输出: %q", got)
	if !strings.Contains(got, "ws-terminal-ok") {
		t.Errorf("终端未返回预期输出")
	}
	if !strings.Contains(got, "/dev/pts") {
		t.Errorf("终端未分配 PTY（tty 输出缺失）")
	}

	// 9) 上传下载
	// 上传：造一个本地文件，传到远端目录
	localFile := filepath.Join(t.TempDir(), "upload-test.txt")
	if err := os.WriteFile(localFile, []byte("uploaded-from-local\n"), 0o644); err != nil {
		t.Fatalf("准备本地文件失败: %v", err)
	}
	remotePath, err := svc.UploadFile(srv.ID, localFile, "/root")
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	t.Logf("已上传到 %s", remotePath)
	uploaded, err := svc.ReadRemoteFile(srv.ID, remotePath)
	if err != nil {
		t.Fatalf("读取上传后的文件失败: %v", err)
	}
	if !strings.Contains(uploaded, "uploaded-from-local") {
		t.Errorf("上传内容不对: %q", uploaded)
	}

	// 下载：把远端文件拉回本机
	localCopy := filepath.Join(t.TempDir(), "downloaded.txt")
	if err := svc.DownloadFile(srv.ID, remotePath, localCopy); err != nil {
		t.Fatalf("下载失败: %v", err)
	}
	data, err := os.ReadFile(localCopy)
	if err != nil {
		t.Fatalf("读取下载文件失败: %v", err)
	}
	if !strings.Contains(string(data), "uploaded-from-local") {
		t.Errorf("下载内容不对: %q", string(data))
	}
	t.Logf("已下载到 %s，内容 %q", localCopy, strings.TrimSpace(string(data)))

	// 10) 密钥使用限制：写入 authorized_keys 的前置选项
	restricted, err := svc.CreateKey(service.CreateKeyInput{
		Name:      "restricted-key",
		Comment:   "skmanager:restricted",
		Algorithm: "ed25519",
		Options:   `from="10.0.0.0/8",no-port-forwarding`,
	})
	if err != nil {
		t.Fatalf("创建受限密钥失败: %v", err)
	}
	if restricted.Options == "" {
		t.Errorf("密钥记录里没有保存使用限制")
	}
	t.Logf("受限密钥已创建，限制 = %s", restricted.Options)

	// 11) 清理
	if err := svc.StopTerminal(termID); err != nil {
		t.Errorf("关闭终端失败: %v", err)
	}
	if err := svc.CloseWorkspace(srv.ID); err != nil {
		t.Errorf("关闭工作台失败: %v", err)
	}

	// 同一服务器的两个工作台分别持有连接和终端。
	first, err := svc.OpenWorkspaceSession(srv.ID, "")
	if err != nil {
		t.Fatalf("打开第一个工作台失败: %v", err)
	}
	defer svc.CloseWorkspace(first.WorkspaceID)
	second, err := svc.OpenWorkspaceSession(srv.ID, "")
	if err != nil {
		t.Fatalf("打开第二个工作台失败: %v", err)
	}
	defer svc.CloseWorkspace(second.WorkspaceID)
	if first.WorkspaceID == second.WorkspaceID || first.ServerID != srv.ID || second.ServerID != srv.ID {
		t.Fatal("同一服务器的工作台标识应各自独立")
	}

	firstTerminal, err := svc.StartTerminal(first.WorkspaceID, 80, 24)
	if err != nil {
		t.Fatalf("启动第一个工作台的终端失败: %v", err)
	}
	secondTerminal, err := svc.StartTerminal(second.WorkspaceID, 80, 24)
	if err != nil {
		t.Fatalf("启动第二个工作台的终端失败: %v", err)
	}
	if err := svc.CloseWorkspace(first.WorkspaceID); err != nil {
		t.Fatalf("关闭第一个工作台失败: %v", err)
	}
	if _, ok := svc.GetTerminalStream(firstTerminal); ok {
		t.Error("已关闭的工作台仍有终端")
	}
	if _, ok := svc.GetTerminalStream(secondTerminal); !ok {
		t.Error("第二个工作台的终端应保持打开")
	}
	if _, err := svc.ListRemoteDir(second.WorkspaceID, second.HomeDir); err != nil {
		t.Errorf("关闭第一个工作台后，第二个工作台应能继续列目录: %v", err)
	}
	t.Run("workspace monitor", func(t *testing.T) {
		sample, err := svc.GetWorkspaceMonitor(second.WorkspaceID)
		if err != nil {
			t.Fatal(err)
		}
		if sample.System == "" || sample.Zone == "" || sample.Uptime <= 0 || len(sample.CPUs) < 2 ||
			len(sample.Network) == 0 || len(sample.Disks) == 0 || sample.MemoryTotal == 0 ||
			sample.MemoryTotal != sample.MemoryUsed+sample.MemoryCache+sample.MemoryFree {
			t.Fatalf("服务器监控指标不完整: %+v", sample)
		}
	})
	t.Run("file tree actions", func(t *testing.T) {
		action := func(name, target, value string) error {
			return svc.RemoteFileAction(second.WorkspaceID, name, target, value)
		}
		must := func(name, target, value string) {
			t.Helper()
			if err := action(name, target, value); err != nil {
				t.Fatalf("%s %s: %v", name, target, err)
			}
		}
		name := fmt.Sprintf("file-tree-%d", time.Now().UnixNano())
		folder := second.HomeDir + "/" + name
		must("createFolder", second.HomeDir, name)
		defer action("delete", folder, "")
		must("createFile", folder, "one.txt")
		if err := action("createFile", folder, "one.txt"); err == nil {
			t.Fatal("新建文件覆盖了已有文件")
		}
		must("rename", folder+"/one.txt", "two.txt")
		must("chmod", folder+"/two.txt", "0600")
		must("copy", folder+"/two.txt", folder)
		must("createFolder", folder, "child")
		if err := action("copy", folder, folder+"/child"); err == nil {
			t.Fatal("允许把目录复制到其子目录")
		}
		localSource := filepath.Join(t.TempDir(), "nested")
		if err := os.MkdirAll(filepath.Join(localSource, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(localSource, "sub", "data.txt"), []byte("transfer"), 0o640); err != nil {
			t.Fatal(err)
		}
		must("uploadFolder", folder, localSource)
		must("copy", folder+"/nested", folder+"/child")
		if err := action("copy", folder+"/nested", folder+"/child"); err == nil {
			t.Fatal("粘贴覆盖了目标目录")
		}
		dst := filepath.Join(t.TempDir(), "downloaded")
		must("downloadFolder", folder+"/child/nested", dst)
		got, err := os.ReadFile(filepath.Join(dst, "sub", "data.txt"))
		if err != nil || string(got) != "transfer" {
			t.Fatalf("文件夹传输内容不符: %q (%v)", got, err)
		}
		must("delete", folder, "")
		if _, err := svc.ListRemoteDir(second.WorkspaceID, folder); err == nil {
			t.Fatal("删除后仍可列出目录")
		}
	})
	t.Log("工作台端到端验证通过")

	_ = model.Server{}
}
