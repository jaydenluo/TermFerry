package sshdconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFile 写测试文件。
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveFirstMatchWins(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sshd_config")
	writeFile(t, main, "Port 22\nPasswordAuthentication yes\nPasswordAuthentication no\n")

	cfg, err := NewParser(main).Parse(main)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	// 第一个出现的值必须胜出
	v, d, ok := cfg.Effective("PasswordAuthentication")
	if !ok || v != "yes" {
		t.Fatalf("期望第一个值 yes 生效，实际 %q ok=%v", v, ok)
	}
	if d.Line != 2 {
		t.Fatalf("期望命中第 2 行，实际 %d", d.Line)
	}
}

func TestIncludeOverridesMainFirstMatch(t *testing.T) {
	dir := t.TempDir()
	dropin := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(dropin, "50-hardening.conf"), "PasswordAuthentication no\n")
	main := filepath.Join(dir, "sshd_config")
	// Include 在最前 → 被包含文件里的值先被读到 → 它胜出
	writeFile(t, main, "Include "+dropin+"/*.conf\nPasswordAuthentication yes\n")

	cfg, err := NewParser(main).Parse(main)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	v, d, ok := cfg.Effective("PasswordAuthentication")
	if !ok || v != "no" {
		t.Fatalf("Include 中的值应胜出，期望 no，实际 %q", v)
	}
	if filepath.Base(d.File) != "50-hardening.conf" {
		t.Fatalf("期望命中 drop-in 文件，实际 %s", d.File)
	}
}

func TestIncludeAfterMainDoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	dropin := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(dropin, "50-hardening.conf"), "PasswordAuthentication no\n")
	main := filepath.Join(dir, "sshd_config")
	// 主配置先声明 yes，Include 在后 → 主配置的 yes 胜出
	writeFile(t, main, "PasswordAuthentication yes\nInclude "+dropin+"/*.conf\n")

	cfg, err := NewParser(main).Parse(main)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	v, _, _ := cfg.Effective("PasswordAuthentication")
	if v != "yes" {
		t.Fatalf("主配置在前应胜出，期望 yes，实际 %q", v)
	}
}

func TestMatchBlockIsolated(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sshd_config")
	writeFile(t, main, "PasswordAuthentication yes\nMatch User root\n    PasswordAuthentication no\n")

	cfg, err := NewParser(main).Parse(main)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	// Match 块内的值不构成全局默认
	v, d, _ := cfg.Effective("PasswordAuthentication")
	if v != "yes" {
		t.Fatalf("期望全局仍为 yes，实际 %q", v)
	}
	if d.Line != 1 {
		t.Fatalf("期望命中第 1 行，实际 %d", d.Line)
	}
	if !cfg.HasMatchBlock() {
		t.Fatal("应识别到 Match 块")
	}
	if all := cfg.EffectiveAll("PasswordAuthentication"); len(all) != 1 {
		t.Fatalf("期望 1 条 Match 内记录，实际 %d", len(all))
	}
}

func TestPasswordAuthEnabledConsidersKbdInteractive(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sshd_config")
	// 即使 PasswordAuthentication no，KbdInteractive yes 仍可能允许密码登录
	writeFile(t, main, "PasswordAuthentication no\nKbdInteractiveAuthentication yes\n")

	cfg, _ := NewParser(main).Parse(main)
	enabled, reason := cfg.PasswordAuthEnabled()
	if !enabled {
		t.Fatalf("应判定密码登录仍开启，实际关闭。reason=%s", reason)
	}
	if !strings.Contains(reason, "KbdInteractive") {
		t.Fatalf("原因应提及 KbdInteractive，实际 %s", reason)
	}
}

func TestSetKeywordPatchesWinningLine(t *testing.T) {
	dir := t.TempDir()
	dropin := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(dropin, "50-hardening.conf"), "# 注释行\nPasswordAuthentication yes\n")
	main := filepath.Join(dir, "sshd_config")
	writeFile(t, main, "Include "+dropin+"/*.conf\nPasswordAuthentication yes\n")

	cfg, _ := NewParser(main).Parse(main)
	ed := NewEditor(filepath.Join(dir, "backups"))
	changed, err := ed.SetKeyword(cfg, "PasswordAuthentication", "no")
	if err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	if !changed {
		t.Fatal("期望发生修改")
	}

	// 重新解析验证新值真正生效
	cfg2, _ := NewParser(main).Parse(main)
	v, d, _ := cfg2.Effective("PasswordAuthentication")
	if v != "no" {
		t.Fatalf("修改后应生效为 no，实际 %q", v)
	}
	if filepath.Base(d.File) != "50-hardening.conf" {
		t.Fatalf("应修改 drop-in 文件，实际 %s", d.File)
	}
	// 注释应保留
	data, _ := os.ReadFile(filepath.Join(dropin, "50-hardening.conf"))
	if !strings.Contains(string(data), "# 注释行") {
		t.Fatal("注释行被破坏")
	}
}

func TestSetKeywordInsertsBeforeInclude(t *testing.T) {
	dir := t.TempDir()
	dropin := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(dropin, "50-hardening.conf"), "PasswordAuthentication yes\n")
	main := filepath.Join(dir, "sshd_config")
	writeFile(t, main, "Include "+dropin+"/*.conf\nPort 22\n")

	cfg, _ := NewParser(main).Parse(main)
	ed := NewEditor(filepath.Join(dir, "backups"))
	if _, err := ed.SetKeyword(cfg, "PasswordAuthentication", "no"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	cfg2, _ := NewParser(main).Parse(main)
	v, _, _ := cfg2.Effective("PasswordAuthentication")
	if v != "no" {
		t.Fatalf("插入后应生效为 no，实际 %q", v)
	}
}

func TestRollbackRestoresOriginal(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sshd_config")
	original := "PasswordAuthentication yes\nPort 22\n"
	writeFile(t, main, original)

	cfg, _ := NewParser(main).Parse(main)
	ed := NewEditor(filepath.Join(dir, "backups"))
	if _, err := ed.SetKeyword(cfg, "PasswordAuthentication", "no"); err != nil {
		t.Fatalf("设置失败: %v", err)
	}
	data, _ := os.ReadFile(main)
	if strings.Contains(string(data), "yes") {
		t.Fatal("修改未生效：文件中仍存在 yes")
	}
	if err := ed.Rollback(); err != nil {
		t.Fatalf("回滚失败: %v", err)
	}
	back, _ := os.ReadFile(main)
	if string(back) != original {
		t.Fatalf("回滚后内容不一致:\n期望 %q\n实际 %q", original, string(back))
	}
}

func TestIncludeCycleDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.conf")
	b := filepath.Join(dir, "b.conf")
	writeFile(t, a, "Include "+b+"\n")
	writeFile(t, b, "Include "+a+"\n")
	done := make(chan struct{})
	go func() {
		_, _ = NewParser(a).Parse(a)
		close(done)
	}()
	select {
	case <-done:
	case <-timeAfter():
		t.Fatal("Include 循环引用导致挂起")
	}
}

// timeAfter 返回一个超时 channel，用于检测死循环。
func timeAfter() <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		time.Sleep(5 * time.Second)
		close(ch)
	}()
	return ch
}
