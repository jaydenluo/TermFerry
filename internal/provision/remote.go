package provision

import (
	"encoding/base64"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"termferry/internal/authkeys"
	"termferry/internal/model"
	"termferry/internal/sshdconf"
	"termferry/internal/sshx"
)

// addPublicKeyFn 是可替换的公钥追加实现。
var addPublicKeyFn = func(content, pubKey, comment, options string) (string, bool, error) {
	return authkeys.AddPublicKey(content, pubKey, comment, options)
}

// parseEntries 解析 authorized_keys 条目。
func parseEntries(content string) []authkeys.Entry {
	return authkeys.Parse(content)
}

// base64Encode 编码为标准 base64。
func base64Encode(s string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(s)), nil
}

// shellQuote 单引号转义。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RemoteFS 是通过 SSH 操作远端文件的文件系统实现。
//
// 它实现 sshdconf.FileSystem 接口，使配置编辑逻辑在本地与远端完全一致，
// 不会出现"编辑远端配置却读到本机文件"这类危险缺陷。
type RemoteFS struct {
	client *sshx.Client
}

// NewRemoteFS 创建远端文件系统。
func NewRemoteFS(client *sshx.Client) *RemoteFS { return &RemoteFS{client: client} }

// ReadFile 读取远端文件内容。
func (f *RemoteFS) ReadFile(path string) ([]byte, error) {
	out, _, err := f.client.RunExit(fmt.Sprintf("cat %s 2>/dev/null", shellQuote(path)))
	if err != nil {
		return nil, fmt.Errorf("读取远端文件失败 %s: %w", path, err)
	}
	return []byte(out), nil
}

// WriteFile 写入远端文件内容。
func (f *RemoteFS) WriteFile(path string, data []byte, perm os.FileMode) error {
	encoded, err := base64Encode(string(data))
	if err != nil {
		return err
	}
	mode := strconv.FormatUint(uint64(perm), 8)
	script := fmt.Sprintf(
		"mkdir -p $(dirname %s) 2>/dev/null; printf %%s '%s' | base64 -d > %s && chmod %s %s",
		shellQuote(path), encoded, shellQuote(path), mode, shellQuote(path))
	out, code, err := f.client.RunExit(script)
	if err != nil {
		return fmt.Errorf("写入远端文件失败 %s: %w", path, err)
	}
	if code != 0 {
		return fmt.Errorf("写入远端文件失败 %s: %s", path, strings.TrimSpace(out))
	}
	return nil
}

// Stat 获取远端文件信息。
func (f *RemoteFS) Stat(path string) (os.FileInfo, error) {
	script := fmt.Sprintf(
		"if [ -e %s ]; then stat -c '%%s %%f' %s 2>/dev/null || stat -f '%%z %%p' %s 2>/dev/null; else exit 1; fi",
		shellQuote(path), shellQuote(path), shellQuote(path))
	out, code, err := f.client.RunExit(script)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, os.ErrNotExist
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 2 {
		return nil, os.ErrNotExist
	}
	size, _ := strconv.ParseInt(fields[0], 10, 64)
	permBits, _ := strconv.ParseUint(fields[1], 8, 32)
	return &remoteFileInfo{size: size, perm: os.FileMode(permBits & 0o777)}, nil
}

// MkdirAll 创建远端目录。
func (f *RemoteFS) MkdirAll(path string, perm os.FileMode) error {
	mode := strconv.FormatUint(uint64(perm), 8)
	_, _, err := f.client.RunExit(fmt.Sprintf("mkdir -p %s && chmod %s %s",
		shellQuote(path), mode, shellQuote(path)))
	return err
}

// remoteFileInfo 实现 os.FileInfo 的最小子集。
type remoteFileInfo struct {
	size int64
	perm os.FileMode
}

func (i *remoteFileInfo) Name() string       { return "" }
func (i *remoteFileInfo) Size() int64        { return i.size }
func (i *remoteFileInfo) Mode() os.FileMode  { return i.perm }
func (i *remoteFileInfo) ModTime() time.Time { return time.Time{} }
func (i *remoteFileInfo) IsDir() bool        { return false }
func (i *remoteFileInfo) Sys() any           { return nil }

// RemoteEditor 是通过 SSH 操作远端 sshd 配置的实现。
type RemoteEditor struct {
	// MainPath 主配置文件路径（留空则自动探测）
	MainPath string
}

// NewRemoteEditor 创建远端配置编辑器。
func NewRemoteEditor() *RemoteEditor {
	return &RemoteEditor{MainPath: ""}
}

// detectMainPath 探测系统上 sshd 配置的可能位置。
func detectMainPath(client *sshx.Client) string {
	out, _, err := client.RunExit(
		"for p in /etc/ssh/sshd_config /etc/sshd_config /usr/local/etc/ssh/sshd_config; do " +
			"[ -f \"$p\" ] && echo \"$p\" && break; done")
	if err == nil {
		if p := strings.TrimSpace(out); p != "" {
			return strings.Split(p, "\n")[0]
		}
	}
	return "/etc/ssh/sshd_config"
}

// ReadConfig 读取并解析远端 sshd 配置。
func (e *RemoteEditor) ReadConfig(client *sshx.Client) (ParsedConfig, error) {
	main := e.MainPath
	if main == "" {
		main = detectMainPath(client)
	}

	out, _, err := client.RunExit(buildReadScript(main))
	if err != nil {
		return ParsedConfig{}, fmt.Errorf("读取远端配置失败: %w", err)
	}

	files, directives, err := parseRemoteConfig(out)
	if err != nil {
		return ParsedConfig{}, err
	}

	cfg := &sshdconf.Config{Main: main, Directives: directives, Files: files}
	passEnabled, detail := cfg.PasswordAuthEnabled()
	pubEnabled, _, _ := cfg.Effective("PubkeyAuthentication")
	if pubEnabled == "" {
		pubEnabled = "yes" // OpenSSH 默认值
	}

	return ParsedConfig{
		Main:                main,
		PasswordAuthEnabled: passEnabled,
		PasswordAuthDetail:  detail,
		PubkeyAuthEnabled:   sshdconf.IsYes(pubEnabled),
		Files:               files,
	}, nil
}

// SetPasswordAuthDisabled 关闭密码登录。
//
// 实现要点：
//   - 读取远端配置并解析出真正生效的值；
//   - 备份将被修改的文件（备份也写在远端）；
//   - 原地修改生效的那一行（而非追加一行被覆盖的死配置）；
//   - 同时确保 PubkeyAuthentication yes，否则密钥登录会失效。
func (e *RemoteEditor) SetPasswordAuthDisabled(client *sshx.Client, parsed ParsedConfig) (BackupHandle, error) {
	return e.setAuthKeywords(client, parsed, "no")
}

// SetPubkeyAuthEnabled 确保公钥认证处于开启状态。
func (e *RemoteEditor) SetPubkeyAuthEnabled(client *sshx.Client, parsed ParsedConfig) (BackupHandle, error) {
	files, directives, err := e.loadDirectives(client, parsed.Main)
	if err != nil {
		return nil, err
	}
	cfg := &sshdconf.Config{Main: parsed.Main, Directives: directives, Files: files}

	backup := &remoteBackup{editor: sshdconf.NewEditorWithFS(remoteBackupDir, NewRemoteFS(client))}
	_, err = backup.editor.SetKeyword(cfg, "PubkeyAuthentication", "yes")
	return backup, err
}

// Validate 校验配置语法。
func (e *RemoteEditor) Validate(client *sshx.Client) error {
	// sshd -t 校验语法；需要 root 才能执行完整校验
	out, code, err := client.RunExit("PATH=/usr/sbin:/usr/local/sbin:$PATH sshd -t 2>&1")
	if err != nil {
		return fmt.Errorf("执行 sshd -t 失败: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("配置语法错误: %s", strings.TrimSpace(out))
	}
	return nil
}

// Reload 重载 sshd 服务。
//
// 关键：优先用 reload（SIGHUP），它不会断开已有会话；
// restart 在部分系统上会终止所有会话，包括我们正在用的这条连接。
func (e *RemoteEditor) Reload(client *sshx.Client) error {
	script := `
PATH=/usr/sbin:/sbin:/usr/bin:/bin:$PATH
if command -v systemctl >/dev/null 2>&1; then
  if systemctl reload sshd 2>/dev/null; then echo "OK:systemctl reload sshd"; exit 0; fi
  if systemctl reload ssh 2>/dev/null; then echo "OK:systemctl reload ssh"; exit 0; fi
fi
if command -v rc-service >/dev/null 2>&1; then
  if rc-service sshd reload 2>/dev/null; then echo "OK:rc-service sshd reload"; exit 0; fi
  if rc-service ssh reload 2>/dev/null; then echo "OK:rc-service ssh reload"; exit 0; fi
fi
if command -v service >/dev/null 2>&1; then
  if service sshd reload 2>/dev/null; then echo "OK:service sshd reload"; exit 0; fi
  if service ssh reload 2>/dev/null; then echo "OK:service ssh reload"; exit 0; fi
fi
for init in /etc/init.d/sshd /etc/init.d/ssh; do
  if [ -x "$init" ] && "$init" reload 2>/dev/null; then echo "OK:$init reload"; exit 0; fi
done
echo "找不到可重载的 OpenSSH 服务（sshd 或 ssh）"
exit 1`
	out, code, err := client.RunExit(script)
	if err != nil {
		return fmt.Errorf("重载服务失败: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("重载服务失败: %s", strings.TrimSpace(out))
	}
	return nil
}

// EffectiveAuth reports OpenSSH's effective global authentication policy.
func (e *RemoteEditor) EffectiveAuth(client *sshx.Client) (pubkey, password bool, err error) {
	out, code, err := client.RunExit("PATH=/usr/sbin:/usr/local/sbin:$PATH sshd -T")
	if err != nil {
		return false, false, err
	}
	if code != 0 {
		return false, false, fmt.Errorf("读取生效的 SSH 配置失败: %s", strings.TrimSpace(out))
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "pubkeyauthentication":
			pubkey = sshdconf.IsYes(fields[1])
		case "passwordauthentication", "kbdinteractiveauthentication", "challengeresponseauthentication":
			password = password || sshdconf.IsYes(fields[1])
		}
	}
	return pubkey, password, nil
}

// DetectPasswordAuth 检测服务端当前是否允许密码登录。
//
// 用 sshd -T 输出的是"最终生效配置"，比解析文件更权威。
func (e *RemoteEditor) DetectPasswordAuth(client *sshx.Client) (bool, string, error) {
	out, code, err := client.RunExit("sshd -T 2>/dev/null | grep -Ei '^(passwordauthentication|kbdinteractiveauthentication|challengeresponseauthentication)' || true")
	if err != nil {
		return false, "", fmt.Errorf("检测密码登录状态失败: %w", err)
	}
	if code != 0 {
		return false, "", fmt.Errorf("检测密码登录状态失败: %s", strings.TrimSpace(out))
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var reasons []string
	for _, ln := range lines {
		parts := strings.Fields(strings.TrimSpace(ln))
		if len(parts) < 2 {
			continue
		}
		if !strings.EqualFold(parts[1], "no") {
			reasons = append(reasons, parts[0]+"="+parts[1])
		}
	}
	if len(reasons) == 0 {
		if len(lines) == 0 {
			// sshd -T 不可用（非 root），退回文件解析
			return true, "无法执行 sshd -T（可能需要 root），以配置文件推断", nil
		}
		return false, "sshd -T: 密码认证相关项全部为 no", nil
	}
	return true, "sshd -T: " + strings.Join(reasons, ", "), nil
}

// Rollback 恢复配置。
func (e *RemoteEditor) Rollback(client *sshx.Client, handle BackupHandle) error {
	rb, ok := handle.(*remoteBackup)
	if !ok || rb == nil || rb.editor == nil {
		return nil
	}
	backups := rb.editor.Backups()
	if len(backups) == 0 {
		return nil
	}

	// 把备份内容写回远端
	fs := NewRemoteFS(client)
	for _, b := range backups {
		if !b.Existed {
			// 原本不存在 → 删除该文件
			_, _, _ = client.RunExit(fmt.Sprintf("rm -f %s", shellQuote(b.Path)))
			continue
		}
		if err := fs.WriteFile(b.Path, b.Data, 0o600); err != nil {
			return err
		}
	}
	// 重载使回滚生效
	return e.Reload(client)
}

// loadDirectives 读取远端配置并解析。
func (e *RemoteEditor) loadDirectives(client *sshx.Client, main string) ([]string, []sshdconf.Directive, error) {
	out, _, err := client.RunExit(buildReadScript(main))
	if err != nil {
		return nil, nil, fmt.Errorf("读取远端配置失败: %w", err)
	}
	return parseRemoteConfig(out)
}

// remoteBackupDir 远端备份目录。
const remoteBackupDir = "/var/backups/skmanager"

// remoteBackup 是远端备份句柄。
type remoteBackup struct {
	editor *sshdconf.Editor
}

func (r *remoteBackup) IsEmpty() bool {
	return r == nil || r.editor == nil || len(r.editor.Backups()) == 0
}

// buildReadScript 生成读取主配置及其所有 Include 内容的脚本。
//
// 输出使用分隔符，便于精确切分多个文件内容。
func buildReadScript(main string) string {
	return `
main="` + main + `"
emit() {
  echo "@@FILE:$1"
  cat "$1" 2>/dev/null || true
  echo "@@ENDFILE"
}
list_includes() {
  cur="$1"
  grep -iE '^[[:space:]]*Include[[:space:]]' "$cur" 2>/dev/null | sed -E 's/^[[:space:]]*[Ii]nclude[[:space:]]+//I' | tr -d '"' | tr "'" '\n' || true
}
walk() {
  f="$1"
  [ -f "$f" ] || return 0
  case " $seen " in *" $f "*) return 0;; esac
  seen="$seen $f"
  emit "$f"
  incs=$(list_includes "$f")
  base=$(dirname "$f")
  for pat in $incs; do
    case "$pat" in
      /*) abs="$pat" ;;
      *)  abs="$base/$pat" ;;
    esac
    for m in $abs; do
      [ -f "$m" ] && walk "$m"
    done
  done
}
seen=""
walk "$main"
`
}

// parseRemoteConfig 解析 readScript 的输出。
func parseRemoteConfig(out string) ([]string, []sshdconf.Directive, error) {
	var files []string
	var directives []sshdconf.Directive

	lines := strings.Split(out, "\n")
	i := 0
	for i < len(lines) {
		ln := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(ln, "@@FILE:") {
			i++
			continue
		}
		path := strings.TrimPrefix(ln, "@@FILE:")
		i++
		var content []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "@@ENDFILE" {
			content = append(content, lines[i])
			i++
		}
		i++ // 跳过 @@ENDFILE
		files = append(files, path)
		directives = append(directives, parseDirectiveLines(path, content)...)
	}
	return files, directives, nil
}

// parseDirectiveLines 解析单个文件的内容为指令列表。
func parseDirectiveLines(path string, lines []string) []sshdconf.Directive {
	var out []sshdconf.Directive
	inMatch := false
	matchCriteria := ""
	for idx, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kw, args := splitDirective(line)
		if kw == "" {
			continue
		}
		lower := strings.ToLower(kw)
		if lower == "include" {
			// Include 的内容已由 readScript 展开，这里跳过重复处理
			continue
		}
		if lower == "match" {
			out = append(out, sshdconf.Directive{
				Keyword: kw, Args: args, File: path, Line: idx + 1,
				InMatch: true, MatchCriteria: args, Raw: raw,
			})
			inMatch = true
			matchCriteria = args
			continue
		}
		out = append(out, sshdconf.Directive{
			Keyword: kw, Value: firstWord(args), Args: args, File: path, Line: idx + 1,
			InMatch: inMatch, MatchCriteria: matchCriteria, Raw: raw,
		})
	}
	return out
}

// splitDirective 拆分关键字与参数。
func splitDirective(line string) (string, string) {
	line = strings.TrimSpace(line)
	idx := strings.IndexAny(line, " \t")
	if idx < 0 {
		return line, ""
	}
	kw := line[:idx]
	args := strings.TrimSpace(line[idx+1:])
	if c := strings.Index(args, " #"); c >= 0 {
		args = strings.TrimSpace(args[:c])
	}
	return kw, args
}

// firstWord 取第一个词。
func firstWord(args string) string {
	f := strings.Fields(args)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// compile-time 断言
var _ = model.AlgoED25519

// SetPasswordAuthEnabled 重新开启密码登录。
//
// 与关闭操作对称，同样需要原地修改真正生效的那一行，
// 并同时把 KbdInteractive / ChallengeResponse 一并恢复为 yes。
func (e *RemoteEditor) SetPasswordAuthEnabled(client *sshx.Client, parsed ParsedConfig) (BackupHandle, error) {
	return e.setAuthKeywords(client, parsed, "yes")
}

// setAuthKeywords reparses after each write because inserting a directive shifts line numbers.
func (e *RemoteEditor) setAuthKeywords(client *sshx.Client, parsed ParsedConfig, password string) (BackupHandle, error) {
	backup := &remoteBackup{editor: sshdconf.NewEditorWithFS(remoteBackupDir, NewRemoteFS(client))}
	for _, keyword := range []string{"PasswordAuthentication", "KbdInteractiveAuthentication", "ChallengeResponseAuthentication", "PubkeyAuthentication"} {
		files, directives, err := e.loadDirectives(client, parsed.Main)
		if err != nil {
			return backup, err
		}
		cfg := &sshdconf.Config{Main: parsed.Main, Directives: directives, Files: files}
		value := password
		if keyword == "PubkeyAuthentication" {
			value = "yes"
		}
		if _, err := backup.editor.SetKeyword(cfg, keyword, value); err != nil {
			return backup, fmt.Errorf("设置 %s 失败: %w", keyword, err)
		}
	}
	return backup, nil
}
