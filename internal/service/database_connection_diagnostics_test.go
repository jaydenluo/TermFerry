package service

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	mysql "github.com/go-sql-driver/mysql"
)

func TestMySQLConnectionDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		code         uint16
		suffix, want string
	}{
		{1044, "", "无权访问指定数据库"},
		{1045, " (using password: YES)", "已使用密码"},
		{1045, " (using password: NO)", "未使用密码"},
		{1045, "", "登录被拒绝"},
		{1130, "", "来源主机不允许连接"},
		{1698, "", "认证方式"},
		{1049, "", "找不到指定"},
		{3159, "", "TLS"},
		{1129, "", "被阻止"},
		{3118, "", "锁定"},
		{1820, "", "重置密码"},
		{1862, "", "过期"},
		{1251, "", "认证协议"},
		{1524, "", "未加载"},
		{9999, "", "服务器日志"},
	} {
		raw := &mysql.MySQLError{Number: tc.code, Message: "private-fixture" + tc.suffix}
		msg := formatDatabaseConnectionError(context.Background(), fmt.Errorf("driver: %w", raw)).Error()
		if !strings.Contains(msg, fmt.Sprintf("MySQL 响应（错误 %d）", tc.code)) || !strings.Contains(msg, tc.want) || strings.Contains(msg, "private-fixture") || strings.Contains(msg, "密码错误") {
			t.Errorf("code %d: %s", tc.code, msg)
		}
		if tc.code == 1045 && tc.suffix == "" && strings.Contains(msg, "使用密码") {
			t.Errorf("inferred password use: %s", msg)
		}
	}
}

func TestDatabaseConnectionDiagnosticProbe(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	input := DatabaseConnectionInput{Profile: DatabaseProfile{Name: "test", Engine: DatabaseMySQL, Transport: "direct", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "test"}, Password: "fixture-only", RememberPassword: true}
	saved, err := svc.CreateDatabaseProfile("", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Profile = saved
	input.Password = ""
	input.Profile.Username = "different"
	probe := func(want string) {
		t.Helper()
		_, err := svc.TestDatabaseConnection(context.Background(), directDatabaseWorkspaceID, input)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "fixture-only") {
			t.Fatalf("want %s, got %v", want, err)
		}
	}
	probe("重新输入数据库密码")
	input.Profile = saved
	input.Profile.Database = "another"
	// A MySQL server can reject the source host before requesting a password.
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		payload := append([]byte{0xff, 0x6a, 0x04}, []byte("#HY000fixture-only")...)
		_, _ = conn.Write(append([]byte{byte(len(payload)), 0, 0, 0}, payload...))
	}()
	probe("错误 1130")
	listener.Close()
	probe("尚未验证密码")
}
