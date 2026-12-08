package sshdconf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileSystem 是配置文件读写抽象。
//
// 抽象这一层的原因：sshd 配置既可能在本地磁盘，也可能在远端服务器上。
// 早期版本直接把编辑器绑死在本地文件系统上，导致编辑远端配置时
// 误读了本机的 /etc/ssh/sshd_config —— 一个极其危险的缺陷。
// 抽出接口后，本地与远端各自实现，行为完全一致。
type FileSystem interface {
	// ReadFile 读取文件内容
	ReadFile(path string) ([]byte, error)
	// WriteFile 写入文件内容
	WriteFile(path string, data []byte, perm os.FileMode) error
	// Stat 获取文件信息
	Stat(path string) (os.FileInfo, error)
	// MkdirAll 创建目录
	MkdirAll(path string, perm os.FileMode) error
}

// LocalFS 是本地文件系统实现。
type LocalFS struct{}

// ReadFile 读取本地文件。
func (LocalFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// WriteFile 写入本地文件。
func (LocalFS) WriteFile(path string, data []byte, perm os.FileMode) error {
	return os.WriteFile(path, data, perm)
}

// Stat 获取本地文件信息。
func (LocalFS) Stat(path string) (os.FileInfo, error) { return os.Stat(path) }

// MkdirAll 创建本地目录。
func (LocalFS) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }

// FileBackup 记录一次配置文件的备份信息，用于回滚。
type FileBackup struct {
	// Path 被修改的原始文件路径
	Path string
	// BackupPath 备份文件路径
	BackupPath string
	// Existed 备份时原文件是否存在（false 表示该文件原本不存在，回滚时应删除）
	Existed bool
	// Data 备份内容（远端实现直接内联保存，避免二次读取）
	Data []byte
}

// Editor 负责安全地编辑 sshd 配置。
type Editor struct {
	// backupDir 备份存放目录
	backupDir string
	// fs 文件系统抽象
	fs FileSystem
	// backups 本次会话产生的全部备份
	backups []FileBackup
}

// NewEditor 创建使用本地文件系统的编辑器。
func NewEditor(backupDir string) *Editor {
	return &Editor{backupDir: backupDir, fs: LocalFS{}}
}

// NewEditorWithFS 创建使用指定文件系统的编辑器。
func NewEditorWithFS(backupDir string, fs FileSystem) *Editor {
	if fs == nil {
		fs = LocalFS{}
	}
	return &Editor{backupDir: backupDir, fs: fs}
}

// Backups 返回本次会话产生的备份列表。
func (e *Editor) Backups() []FileBackup { return e.backups }

// SetKeyword 把某关键字设置为指定值。
//
// 策略（关键）：
//  1. 若该关键字当前已生效且值相同 → 无需改动，返回 nil。
//  2. 若生效值来自某个具体文件 → 原地修改那一行，保留其余内容与注释。
//  3. 若关键字完全未出现 → 追加到"最早生效"的位置：
//     主配置文件的第一个 Include 之前，因为后续所有值都晚于它，first-match-wins 才会让它生效。
//
// 这样修改一定真正生效，而不会变成一行被前面规则覆盖的死配置。
func (e *Editor) SetKeyword(cfg *Config, keyword, value string) (changed bool, err error) {
	current, dir, found := cfg.Effective(keyword)

	if found && strings.EqualFold(current, value) {
		return false, nil
	}

	if found && dir != nil {
		// 原地修改决定生效值的那个文件
		return true, e.patchFile(dir.File, dir.Line, keyword, value)
	}

	// 关键字未出现：需要在最早生效的位置插入
	insertAt := e.insertionPoint(cfg)
	return true, e.insertKeyword(insertAt.file, insertAt.line, keyword, value)
}

// insertionPoint 表示应插入新指令的位置。
type insertionPoint struct {
	file string
	// line 在该行之前插入；0 表示文件开头
	line int
}

// insertionPoint 计算新指令的最早生效插入位置。
func (e *Editor) insertionPoint(cfg *Config) insertionPoint {
	main := cfg.Main
	lines, err := e.readLines(main)
	if err != nil {
		return insertionPoint{file: main, line: 0}
	}
	for i, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		kw, _ := splitKeyword(trimmed)
		if strings.EqualFold(kw, "Include") {
			// 插在 Include 之前，确保新值先于被包含文件中的同名值
			return insertionPoint{file: main, line: i + 1}
		}
	}
	return insertionPoint{file: main, line: 1}
}

// patchFile 修改文件中指定行，把该行的关键字值替换为新值。
func (e *Editor) patchFile(path string, lineNo int, keyword, value string) error {
	lines, err := e.readLines(path)
	if err != nil {
		return err
	}
	if lineNo < 1 || lineNo > len(lines) {
		return fmt.Errorf("行号 %d 超出文件 %s 范围", lineNo, path)
	}
	orig := lines[lineNo-1]
	trimmed := strings.TrimSpace(orig)
	indent := orig[:len(orig)-len(strings.TrimLeft(orig, " \t"))]

	// 保留原有的关键字书写风格（大小写）
	kw, _ := splitKeyword(trimmed)
	if kw == "" {
		return fmt.Errorf("无法解析目标行: %s", trimmed)
	}
	newLine := fmt.Sprintf("%s%s %s", indent, kw, value)

	if err := e.backup(path); err != nil {
		return err
	}
	lines[lineNo-1] = newLine
	return e.writeLines(path, lines)
}

// insertKeyword 在指定文件的指定行之前插入一条指令。
func (e *Editor) insertKeyword(path string, beforeLine int, keyword, value string) error {
	lines, err := e.readLines(path)
	if err != nil {
		return err
	}
	if err := e.backup(path); err != nil {
		return err
	}
	idx := beforeLine - 1
	if idx < 0 {
		idx = 0
	}
	if idx > len(lines) {
		idx = len(lines)
	}
	newLine := fmt.Sprintf("%s %s", keyword, value)
	updated := make([]string, 0, len(lines)+1)
	updated = append(updated, lines[:idx]...)
	updated = append(updated, newLine)
	updated = append(updated, lines[idx:]...)
	return e.writeLines(path, updated)
}

// backup 备份目标文件。
func (e *Editor) backup(path string) error {
	data, err := e.fs.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			e.backups = append(e.backups, FileBackup{Path: path, Existed: false})
			return nil
		}
		return fmt.Errorf("读取配置失败 %s: %w", path, err)
	}
	if err := e.fs.MkdirAll(e.backupDir, 0o700); err != nil {
		return fmt.Errorf("创建备份目录失败: %w", err)
	}
	// 备份文件名带上内容哈希，避免同名覆盖
	name := fmt.Sprintf("%s.%s.bak", filepath.Base(path), shortHash(data))
	bp := filepath.Join(e.backupDir, name)
	if err := e.fs.WriteFile(bp, data, 0o600); err != nil {
		return fmt.Errorf("写入备份失败 %s: %w", bp, err)
	}
	e.backups = append(e.backups, FileBackup{Path: path, BackupPath: bp, Existed: true, Data: data})
	return nil
}

// Rollback 把所有被修改的文件恢复原状。
func (e *Editor) Rollback() error {
	var errs []string
	// 逆序回滚
	for i := len(e.backups) - 1; i >= 0; i-- {
		b := e.backups[i]
		if !b.Existed {
			// 原本不存在 → 删除本次创建的文件
			if err := e.fs.WriteFile(b.Path, nil, 0o600); err != nil {
				errs = append(errs, fmt.Sprintf("删除 %s 失败: %v", b.Path, err))
			}
			continue
		}
		if err := e.fs.WriteFile(b.Path, b.Data, 0o600); err != nil {
			errs = append(errs, fmt.Sprintf("恢复 %s 失败: %v", b.Path, err))
		}
	}
	e.backups = nil
	if len(errs) > 0 {
		return fmt.Errorf("回滚存在问题: %s", strings.Join(errs, "; "))
	}
	return nil
}

// readLines 通过文件系统抽象读取文件所有行。
func (e *Editor) readLines(path string) ([]string, error) {
	data, err := e.fs.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败 %s: %w", path, err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{}, nil
	}
	return strings.Split(text, "\n"), nil
}

// writeLines 通过文件系统抽象写回文件，保持原有权限。
func (e *Editor) writeLines(path string, lines []string) error {
	perm := os.FileMode(0o644)
	if info, err := e.fs.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := e.fs.WriteFile(path, []byte(content), perm); err != nil {
		return fmt.Errorf("写入文件失败 %s: %w", path, err)
	}
	return nil
}

// shortHash 生成内容短哈希，用于备份文件命名。
func shortHash(data []byte) string {
	const hex = "0123456789abcdef"
	var h uint64 = 14695981039346656037
	for _, b := range data {
		h ^= uint64(b)
		h *= 1099511628211
	}
	out := make([]byte, 16)
	for i := 15; i >= 0; i-- {
		out[i] = hex[h&0xf]
		h >>= 4
	}
	return string(out)
}
