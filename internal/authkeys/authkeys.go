// Package authkeys 负责服务器端 authorized_keys 的精确增删。
//
// 所有删除操作都按"公钥指纹"定位，而不是按行号或注释文本，
// 避免在用户手工编辑过的文件上删错行。
package authkeys

import (
	"fmt"
	"strings"

	"termferry/internal/sshx"
)

// Entry 是 authorized_keys 中的一条记录。
type Entry struct {
	// Line 原始行文本
	Line string
	// KeyType 密钥类型
	KeyType string
	// Blob base64 公钥内容
	Blob string
	// Comment 注释部分
	Comment string
	// Fingerprint SHA256 指纹
	Fingerprint string
	// Options 前置选项（如 command=, from=）
	Options string
	// Valid 是否为合法公钥行
	Valid bool
}

// Parse 解析 authorized_keys 内容。
func Parse(content string) []Entry {
	var out []Entry
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		e := Entry{Line: line}
		rest := trimmed
		// 处理前置选项：以空白分隔且不是 keytype 的部分
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		// 已知公钥类型前缀
		if isKeyType(fields[0]) {
			e.KeyType = fields[0]
			if len(fields) > 1 {
				e.Blob = fields[1]
			}
			if len(fields) > 2 {
				e.Comment = strings.Join(fields[2:], " ")
			}
		} else {
			// 有前置选项：跳过选项部分找 keytype
			idx := -1
			for i, f := range fields {
				if isKeyType(f) {
					idx = i
					break
				}
			}
			if idx < 0 {
				continue // 无法识别，保留但标记为无效
			}
			e.Options = strings.Join(fields[:idx], " ")
			e.KeyType = fields[idx]
			if len(fields) > idx+1 {
				e.Blob = fields[idx+1]
			}
			if len(fields) > idx+2 {
				e.Comment = strings.Join(fields[idx+2:], " ")
			}
		}
		if e.Blob != "" {
			if fp, err := sshx.FingerprintOfKeyString(e.KeyType + " " + e.Blob); err == nil {
				e.Fingerprint = fp
				e.Valid = true
			}
		}
		out = append(out, e)
	}
	return out
}

// isKeyType 判断是否是已知的公钥类型。
func isKeyType(s string) bool {
	switch {
	case strings.HasPrefix(s, "ssh-"),
		strings.HasPrefix(s, "ecdsa-"),
		strings.HasPrefix(s, "sk-"),
		strings.HasPrefix(s, "sk-ssh-"),
		strings.HasPrefix(s, "cert-"):
		return true
	}
	return false
}

// Contains 判断某指纹是否已存在。
func Contains(entries []Entry, fingerprint string) bool {
	for _, e := range entries {
		if e.Valid && strings.EqualFold(e.Fingerprint, fingerprint) {
			return true
		}
	}
	return false
}

// AddPublicKey 把公钥追加到 authorized_keys 内容中。
//
// options 是 authorized_keys 的前置选项（如 from="10.0.0.0/8",no-port-forwarding），
// 用来限制这把密钥的使用范围与能力。为空则不加任何限制。
//
// 若指纹已存在：
//   - 选项一致 → 不重复添加，返回 (原内容, false)
//   - 选项不同 → 就地更新那一行的选项，返回 (新内容, true)
func AddPublicKey(content, publicKey, comment string, options string) (string, bool, error) {
	fp, err := sshx.FingerprintOfKeyString(publicKey)
	if err != nil {
		return content, false, err
	}
	entries := Parse(content)
	opts := normalizeOptions(options)

	for _, e := range entries {
		if !e.Valid || !strings.EqualFold(e.Fingerprint, fp) {
			continue
		}
		if strings.TrimSpace(e.Options) == opts {
			return content, false, nil // 已存在且限制相同
		}
		// 限制变了：替换这一行的前置选项，其余内容保持原样
		updated, err := replaceOptions(content, e, opts)
		if err != nil {
			return content, false, err
		}
		return updated, true, nil
	}

	line := strings.TrimSpace(publicKey)
	if comment != "" && !strings.Contains(line, comment) {
		line = line + " " + comment
	}
	if opts != "" {
		line = opts + " " + line
	}

	// 规范化末尾换行
	normalized := content
	if normalized != "" && !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	return normalized + line + "\n", true, nil
}

// normalizeOptions 规范化前置选项字符串：去掉首尾空白与多余空格。
func normalizeOptions(options string) string {
	return strings.Join(strings.Fields(options), " ")
}

// replaceOptions 替换指定行的前置选项。
func replaceOptions(content string, e Entry, options string) (string, error) {
	body := e.Line
	// 去掉原来的选项前缀，保留 keytype 之后的部分
	if e.Options != "" {
		idx := strings.Index(body, e.Options)
		if idx >= 0 {
			body = strings.TrimSpace(body[:idx] + body[idx+len(e.Options):])
		}
	}
	if options != "" {
		body = options + " " + body
	}

	lines := strings.Split(content, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == strings.TrimSpace(e.Line) {
			lines[i] = body
			break
		}
	}
	return strings.Join(lines, "\n"), nil
}

// RemovePublicKey 从 authorized_keys 中移除指定指纹的公钥。
//
// 返回 (新内容, 是否发生变化)。只删除匹配指纹的行，
// 其他用户的公钥、注释、格式一律原样保留。
func RemovePublicKey(content, fingerprint string) (string, bool, error) {
	if fingerprint == "" {
		return content, false, fmt.Errorf("指纹为空，拒绝执行删除")
	}
	entries := Parse(content)
	removed := false
	kept := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Valid && strings.EqualFold(e.Fingerprint, fingerprint) {
			removed = true
			continue
		}
		kept = append(kept, e.Line)
	}
	if !removed {
		return content, false, nil
	}
	if len(kept) == 0 {
		return "", true, nil
	}
	return strings.Join(kept, "\n") + "\n", true, nil
}

// ListFingerprints 返回所有已登记公钥的指纹。
func ListFingerprints(content string) []string {
	var out []string
	for _, e := range Parse(content) {
		if e.Valid {
			out = append(out, e.Fingerprint)
		}
	}
	return out
}
