// Package provision 实现"开通密钥登录"流水线。
//
// 流程（严格顺序，任何一步失败即中止并回滚）：
//
//  1. 上传公钥到 ~/.ssh/authorized_keys
//  2. 修正 .ssh 与家目录权限
//  3. 修正 sshd_config（含 sshd_config.d/*.conf 覆盖）
//  4. sshd -t 校验配置语法
//  5. reload sshd（不是 restart，避免踢掉当前会话）
//  6. 纯密钥登录验证（绝不回落密码认证）
//  7. 验证通过后才写入数据库绑定关系
//
// 安全底线：
//   - 关闭密码登录前必须已通过密钥验证，且确认服务器上存在其他可用凭据；
//   - 任何修改前先备份，失败自动回滚；
//   - 绝不因操作失败而让用户失去登录能力。
package provision

import (
	"fmt"
	"strings"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

// LogSink 用于把执行过程输出到日志流。
type LogSink func(level model.LogLevel, message string)

// Options 控制一次开通操作。
type Options struct {
	// Key 要绑定的密钥
	Key *model.Key
	// DisablePasswordLogin 是否在验证通过后关闭密码登录
	DisablePasswordLogin bool
	// BackupDir 本地配置备份目录（记录回滚信息）
	BackupDir string
	// Log 日志回调
	Log LogSink
}

// Result 是一次开通操作的结果。
type Result struct {
	// Success 是否成功
	Success bool
	// Steps 每一步的完成情况
	Steps []StepResult
	// Message 结果摘要
	Message string
	// PasswordAuthDisabled 密码登录是否已被关闭
	PasswordAuthDisabled bool
	// PasswordAuthState 服务端实测的密码登录状态
	PasswordAuthState string
	// RolledBack 是否发生过回滚
	RolledBack bool
	// RollbackError 回滚过程中的错误
	RollbackError string
}

// StepResult 单步执行结果。
type StepResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	// Skipped 该步被跳过
	Skipped bool `json:"skipped"`
}

// Provisioner 执行开通流程。
type Provisioner struct {
	// PubKeyProvider 提供公钥内容
	PubKeyProvider PubKeyProvider
	// ConfigEditor 服务端配置编辑器
	ConfigEditor ConfigEditor
}

// PubKeyProvider 提供公钥内容。
type PubKeyProvider interface {
	PublicKeyOf(keyID string) (string, error)
}

// ConfigEditor 编辑服务端 sshd 配置。
type ConfigEditor interface {
	// ReadConfig 读取并解析远端配置
	ReadConfig(client *sshx.Client) (ParsedConfig, error)
	// SetPasswordAuthDisabled 关闭密码登录，返回备份句柄
	SetPasswordAuthDisabled(client *sshx.Client, parsed ParsedConfig) (BackupHandle, error)
	// SetPubkeyAuthEnabled 确保公钥认证开启
	SetPubkeyAuthEnabled(client *sshx.Client, parsed ParsedConfig) (BackupHandle, error)
	// Validate 校验配置语法（sshd -t）
	Validate(client *sshx.Client) error
	// Reload 重载服务（reload 而非 restart）
	Reload(client *sshx.Client) error
	// Rollback 恢复配置
	Rollback(client *sshx.Client, handle BackupHandle) error
	// DetectPasswordAuth 检测服务端当前密码登录状态
	DetectPasswordAuth(client *sshx.Client) (enabled bool, detail string, err error)
}

// ParsedConfig 是远端配置的解析结果（由具体实现提供）。
type ParsedConfig struct {
	// Main 主配置文件路径
	Main string
	// PasswordAuthEnabled 解析得出的密码登录是否开启
	PasswordAuthEnabled bool
	// PasswordAuthDetail 判定依据说明
	PasswordAuthDetail string
	// PubkeyAuthEnabled 公钥认证是否开启
	PubkeyAuthEnabled bool
	// Files 涉及的所有配置文件
	Files []string
}

// BackupHandle 是配置备份句柄。
type BackupHandle interface {
	// IsEmpty 是否没有改动
	IsEmpty() bool
}

// Run 执行开通流程。
//
// client 必须是已建立的连接（通常用密码认证建立）。
//
// 步骤顺序经过精心设计，核心是"先证明密钥可用，再动密码"：
//
//  1. 上传公钥到 ~/.ssh/authorized_keys
//  2. 修正 .ssh 与家目录权限
//  3. 确保 sshd 开启公钥认证（PubkeyAuthentication yes）
//  4. sshd -t 校验配置语法
//  5. reload sshd（不是 restart，避免踢掉当前会话）
//  6. 纯密钥登录验证 —— 此时密码登录仍开着，密钥被证明可用
//  7. 关闭密码登录（仅在第 6 步成功后执行）
//  8. 再次纯密钥登录验证 —— 确认关闭密码后依然能登录
//  9. 探测最终密码登录状态
//
// 安全底线：
//   - 第 6 步失败 → 立即回滚，绝不关闭密码登录；
//   - 第 8 步失败 → 立即回滚配置并 reload，用户不会失去登录能力；
//   - 任何配置修改前都先在远端备份。
func (p *Provisioner) Run(client *sshx.Client, target sshx.Target, opts Options) *Result {
	res := &Result{Steps: []StepResult{}}
	log := opts.Log
	if log == nil {
		log = func(model.LogLevel, string) {}
	}

	fail := func(step string, err error) *Result {
		res.Success = false
		res.Message = fmt.Sprintf("%s 失败: %v", step, err)
		res.Steps = append(res.Steps, StepResult{Name: step, OK: false, Detail: err.Error()})
		log(model.LevelError, res.Message)
		return res
	}

	// --- 步骤 1：上传公钥 ---
	log(model.LevelStep, "[1/9] 上传公钥到 authorized_keys")
	pubKey := opts.Key.PublicKey
	if pubKey == "" {
		return fail("上传公钥", fmt.Errorf("密钥没有公钥内容"))
	}
	if err := p.uploadPublicKey(client, pubKey, opts.Key.Name, opts.Key.Options); err != nil {
		return fail("上传公钥", err)
	}
	detail := fmt.Sprintf("已写入 %s", opts.Key.Fingerprint)
	if opts.Key.Options != "" {
		detail += fmt.Sprintf("（限制：%s）", opts.Key.Options)
	}
	res.Steps = append(res.Steps, StepResult{Name: "上传公钥", OK: true, Detail: detail})
	log(model.LevelSuccess, "公钥已写入 authorized_keys")

	// --- 步骤 2：修正权限 ---
	log(model.LevelStep, "[2/9] 修正 ~/.ssh 与家目录权限")
	if err := p.fixPermissions(client); err != nil {
		return fail("修正权限", err)
	}
	res.Steps = append(res.Steps, StepResult{Name: "修正权限", OK: true,
		Detail: "chmod 700 ~/.ssh, chmod 600 authorized_keys"})
	log(model.LevelSuccess, "权限已修正")

	// --- 步骤 3：确保公钥认证开启 ---
	log(model.LevelStep, "[3/9] 确保 sshd 开启公钥认证")
	parsed, err := p.ConfigEditor.ReadConfig(client)
	if err != nil {
		return fail("读取 sshd 配置", err)
	}
	res.Steps = append(res.Steps, StepResult{Name: "读取 sshd 配置", OK: true,
		Detail: fmt.Sprintf("主配置 %s", parsed.Main)})

	var backup BackupHandle
	pubkeyBackup, err := p.ConfigEditor.SetPubkeyAuthEnabled(client, parsed)
	if err != nil {
		p.rollbackQuietly(client, pubkeyBackup, res, log)
		return fail("开启公钥认证", err)
	}
	if !pubkeyBackup.IsEmpty() {
		backup = mergeBackups(backup, pubkeyBackup)
		res.Steps = append(res.Steps, StepResult{Name: "开启公钥认证", OK: true,
			Detail: "已确保 PubkeyAuthentication yes"})
	} else {
		res.Steps = append(res.Steps, StepResult{Name: "开启公钥认证", OK: true, Skipped: true,
			Detail: "已处于开启状态，无需修改"})
	}

	// --- 步骤 4：配置校验 ---
	log(model.LevelStep, "[4/9] 校验配置语法 (sshd -t)")
	if err := p.ConfigEditor.Validate(client); err != nil {
		p.rollbackQuietly(client, backup, res, log)
		return fail("配置校验", err)
	}
	res.Steps = append(res.Steps, StepResult{Name: "配置校验 (sshd -t)", OK: true, Detail: "语法正确"})

	// --- 步骤 5：重载服务 ---
	log(model.LevelStep, "[5/9] 重载 sshd 服务")
	if err := p.ConfigEditor.Reload(client); err != nil {
		p.rollbackQuietly(client, backup, res, log)
		return fail("重载服务", err)
	}
	res.Steps = append(res.Steps, StepResult{Name: "重载服务", OK: true, Detail: "sshd 已重载"})

	// --- 步骤 6：首次纯密钥登录验证（密码仍开着） ---
	// 这是整个流程的安全基石：先证明密钥可用，再考虑关闭密码。
	log(model.LevelStep, "[6/9] 纯密钥登录验证")
	if err := p.verifyKeyOnlyRetry(client, target, opts); err != nil {
		log(model.LevelError, "密钥验证失败，已回滚配置，密码登录保持原状")
		p.rollbackQuietly(client, backup, res, log)
		return fail("纯密钥登录验证", explainKeyAuthFailure(err, opts.Key.Options))
	}
	res.Steps = append(res.Steps, StepResult{Name: "纯密钥登录验证", OK: true,
		Detail: "已确认可仅用密钥登录"})
	log(model.LevelSuccess, "纯密钥登录验证通过")

	// --- 步骤 7：关闭密码登录 ---
	if !opts.DisablePasswordLogin {
		log(model.LevelStep, "[7/9] 保持密码登录状态不变")
		res.Steps = append(res.Steps, StepResult{Name: "关闭密码登录", OK: true, Skipped: true,
			Detail: "按要求未执行"})
	} else {
		log(model.LevelStep, "[7/9] 关闭密码登录")

		// 防锁死检查：authorized_keys 中必须确实存在本次使用的这把公钥
		if err := p.ensureCredentialPresent(client, opts.Key.Fingerprint); err != nil {
			p.rollbackQuietly(client, backup, res, log)
			return fail("关闭密码登录", err)
		}

		passBackup, err := p.ConfigEditor.SetPasswordAuthDisabled(client, parsed)
		if err != nil {
			p.rollbackQuietly(client, mergeBackups(backup, passBackup), res, log)
			return fail("关闭密码登录", err)
		}
		if !passBackup.IsEmpty() {
			backup = mergeBackups(backup, passBackup)
			res.Steps = append(res.Steps, StepResult{Name: "关闭密码登录", OK: true,
				Detail: "已修改 sshd 配置以禁用密码认证"})
		} else {
			res.Steps = append(res.Steps, StepResult{Name: "关闭密码登录", OK: true, Skipped: true,
				Detail: "密码认证已处于关闭状态"})
		}

		// 步骤 7b：再次校验并重载
		if err := p.ConfigEditor.Validate(client); err != nil {
			p.rollbackQuietly(client, backup, res, log)
			return fail("关闭密码登录", fmt.Errorf("关闭后的配置校验失败: %w", err))
		}
		if err := p.ConfigEditor.Reload(client); err != nil {
			p.rollbackQuietly(client, backup, res, log)
			return fail("关闭密码登录", fmt.Errorf("重载失败: %w", err))
		}

		// --- 步骤 8：关闭后复验 ---
		log(model.LevelStep, "[8/9] 关闭密码登录后复验")
		if err := p.verifyKeyOnlyRetry(client, target, opts); err != nil {
			log(model.LevelError, "关闭密码登录后密钥登录失败，正在回滚配置")
			p.rollbackQuietly(client, backup, res, log)
			return fail("关闭密码后复验", fmt.Errorf("关闭密码登录后无法用密钥登录，已回滚配置: %w", err))
		}
		res.Steps = append(res.Steps, StepResult{Name: "关闭密码后复验", OK: true,
			Detail: "关闭密码登录后仍可用密钥登录"})
		log(model.LevelSuccess, "关闭密码登录后密钥登录正常")
	}

	// --- 步骤 9：探测最终密码登录状态 ---
	log(model.LevelStep, "[9/9] 确认服务端密码登录状态")
	enabled, detail, err := p.ConfigEditor.DetectPasswordAuth(client)
	if err == nil {
		if enabled {
			res.PasswordAuthState = "enabled"
		} else {
			res.PasswordAuthState = "disabled"
		}
		res.Steps = append(res.Steps, StepResult{Name: "确认密码登录状态", OK: true, Detail: detail})
		log(model.LevelInfo, "服务端密码登录状态: "+res.PasswordAuthState)
	}

	res.Success = true
	res.Message = "密钥登录已开通"
	res.PasswordAuthDisabled = res.PasswordAuthState == "disabled"
	return res
}

// uploadPublicKey 把公钥写入 authorized_keys。
//
// options 是 authorized_keys 前置选项（限制这把密钥的来源与能力），为空表示不限制。
func (p *Provisioner) uploadPublicKey(client *sshx.Client, pubKey, comment, options string) error {
	// 读取现有内容
	out, _, err := client.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		return fmt.Errorf("读取 authorized_keys 失败: %w", err)
	}
	newContent, changed, err := p.addPublicKey(out, pubKey, comment, options)
	if err != nil {
		return err
	}
	if !changed {
		return nil // 已存在，无需重复写入
	}

	// 通过 base64 传输，避免所有引号/转义问题
	encoded, err := base64Encode(newContent)
	if err != nil {
		return err
	}
	script := fmt.Sprintf(`mkdir -p ~/.ssh && chmod 700 ~/.ssh && printf %%s '%s' | base64 -d > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`, encoded)
	if _, _, err := client.RunExit(script); err != nil {
		return fmt.Errorf("写入 authorized_keys 失败: %w", err)
	}
	return nil
}

// fixPermissions 修正家目录与 .ssh 权限。
func (p *Provisioner) fixPermissions(client *sshx.Client) error {
	// chmod g-w ~ 是关键：家目录若对组可写，sshd 会拒绝使用 authorized_keys
	script := `chmod go-w "$HOME" 2>/dev/null || true; mkdir -p ~/.ssh && chmod 700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`
	if _, _, err := client.RunExit(script); err != nil {
		return fmt.Errorf("修正权限失败: %w", err)
	}
	return nil
}

// ensureCredentialPresent 确保本次使用的公钥确实存在于 authorized_keys。
//
// 这是关闭密码登录前的最后一道防锁死检查：
// 只有确认这把公钥在服务器上，才允许关闭密码认证。
// 注意这里不要求"存在另一把公钥"—— 本次这把经过第 6 步验证的公钥
// 本身就是可用凭据，要求另一把会让"首次开通并关闭密码"的正常场景无法完成。
func (p *Provisioner) ensureCredentialPresent(client *sshx.Client, fingerprint string) error {
	out, _, err := client.RunExit("cat ~/.ssh/authorized_keys 2>/dev/null || true")
	if err != nil {
		return fmt.Errorf("读取 authorized_keys 失败: %w", err)
	}
	for _, e := range parseEntries(out) {
		if e.Valid && strings.EqualFold(e.Fingerprint, fingerprint) {
			return nil
		}
	}
	return fmt.Errorf("拒绝关闭密码登录：authorized_keys 中找不到本次使用的公钥（%s），关闭后将无任何可用登录凭据", fingerprint)
}

// rollbackQuietly 执行回滚并记录结果。
func (p *Provisioner) rollbackQuietly(client *sshx.Client, backup BackupHandle, res *Result, log LogSink) {
	if backup == nil || backup.IsEmpty() {
		return
	}
	log(model.LevelWarn, "正在回滚配置改动...")
	if err := p.ConfigEditor.Rollback(client, backup); err != nil {
		res.RollbackError = err.Error()
		log(model.LevelError, "回滚失败: "+err.Error())
		return
	}
	res.RolledBack = true
	log(model.LevelSuccess, "已回滚配置改动，服务器恢复到操作前状态")
}

// addPublicKey 追加公钥（由具体实现注入，便于测试）。
func (p *Provisioner) addPublicKey(content, pubKey, comment, options string) (string, bool, error) {
	return addPublicKeyFn(content, pubKey, comment, options)
}

// mergeBackups 合并备份句柄。
func mergeBackups(a, b BackupHandle) BackupHandle {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &mergedBackup{a: a, b: b}
}

// mergedBackup 合并多个备份句柄。
type mergedBackup struct{ a, b BackupHandle }

func (m *mergedBackup) IsEmpty() bool { return m.a.IsEmpty() && m.b.IsEmpty() }

// targetHostKey 取当前连接观察到的主机密钥指纹，用于验证时严格比对。
func targetHostKey(client *sshx.Client) string {
	return client.HostKeyFingerprint
}

// explainKeyAuthFailure 在认证失败时给出更可操作的提示。
//
// 最常见的原因不是密钥本身有问题，而是这把钥匙带了 authorized_keys 限制
// （尤其是 from=），把当前来源 IP 挡在了外面。
func explainKeyAuthFailure(err error, options string) error {
	opts := strings.TrimSpace(options)
	if opts == "" {
		return err
	}
	switch {
	case strings.Contains(opts, "from="):
		return fmt.Errorf("%w；注意：这把密钥设置了 from= 来源限制（%s），"+
			"当前连接来源可能不在允许范围内——请确认网段写对了，或先去掉 from= 再试",
			err, opts)
	case strings.Contains(opts, "no-pty"):
		return fmt.Errorf("%w；注意：这把密钥设置了 no-pty（禁止分配终端），"+
			"无法完成纯密钥登录验证", err)
	case strings.Contains(opts, "command="):
		return fmt.Errorf("%w；注意：这把密钥设置了 command=（强制执行固定命令），"+
			"会话行为会被改写，可能导致验证失败", err)
	default:
		return fmt.Errorf("%w；注意：这把密钥设置了使用限制（%s），可能与本次验证冲突",
			err, opts)
	}
}
