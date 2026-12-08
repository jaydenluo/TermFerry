// Package sshdconf 解析和编辑 OpenSSH 服务端配置。
//
// 核心难点是 OpenSSH 的 "first match wins" 语义：
//
//	sshd_config 中同一关键字出现多次时，第一个生效，后续的被忽略。
//	Include 指令会按 glob 展开顺序把其他文件的内容"内联"到当前位置参与比较。
//	Match 块开启后，其中的关键字只对该条件集生效，且 Match 块结束后
//	全局设置不再被后续全局项覆盖（Match 内的赋值有独立作用域）。
//
// 因此"在文件末尾追加 PasswordAuthentication no"通常不会生效 ——
// 必须找到真正决定生效值的那一行，或者在最早生效的位置写入。
package sshdconf

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Directive 是一条配置指令。
type Directive struct {
	// Keyword 关键字，如 PasswordAuthentication
	Keyword string
	// Value 关键字的值，如 yes
	Value string
	// Args 完整参数（Match 块除外）
	Args string
	// File 所在文件的绝对路径
	File string
	// Line 行号（1 起）
	Line int
	// InMatch 是否位于某个 Match 块内
	InMatch bool
	// MatchCriteria 若 InMatch 为 true，这里是 Match 的条件串
	MatchCriteria string
	// Raw 原始行文本
	Raw string
}

// Config 是一个已解析的 sshd 配置集合。
type Config struct {
	// Main 主配置文件路径
	Main string
	// Directives 按生效顺序展开后的全部指令
	Directives []Directive
	// Files 解析过程中涉及的所有文件（按访问顺序）
	Files []string
}

// Parser 负责解析 sshd 配置。
type Parser struct {
	// BaseDir 解析相对 Include 路径时使用的基准目录
	BaseDir string
	// MaxDepth Include 递归深度上限，防止配置互相 include 造成死循环
	MaxDepth int
	// visited 记录已访问的 (文件, 深度) 以检测环
	visited map[string]bool
}

// NewParser 创建解析器。
func NewParser(mainPath string) *Parser {
	return &Parser{
		BaseDir:  filepath.Dir(mainPath),
		MaxDepth: 16,
		visited:  map[string]bool{},
	}
}

// Parse 解析主配置文件及其所有 Include。
func (p *Parser) Parse(mainPath string) (*Config, error) {
	p.visited = map[string]bool{}
	cfg := &Config{Main: mainPath}
	if err := p.parseFile(cfg, mainPath, 0, false, ""); err != nil {
		return nil, err
	}
	return cfg, nil
}

// parseFile 解析单个文件。
// inMatch 表示当前处于某个 Match 块的作用域中（继承自包含它的文件）。
func (p *Parser) parseFile(cfg *Config, path string, depth int, inMatch bool, matchCriteria string) error {
	if depth > p.MaxDepth {
		return fmt.Errorf("Include 嵌套层级过深（>%d），疑似循环引用: %s", p.MaxDepth, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("解析路径失败 %s: %w", path, err)
	}
	if p.visited[abs] {
		// 已包含过：OpenSSH 允许重复 Include，但为避免死循环这里跳过
		return nil
	}
	p.visited[abs] = true
	cfg.Files = append(cfg.Files, abs)

	f, err := os.Open(abs)
	if err != nil {
		return fmt.Errorf("打开配置文件失败 %s: %w", abs, err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := sc.Text()
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// 以 # 开头的行是注释；行内注释仅在关键字之后的参数处才处理
		kw, args := splitKeyword(line)
		if kw == "" {
			continue
		}

		switch strings.ToLower(kw) {
		case "include":
			includes, err := p.expandIncludes(args, abs)
			if err != nil {
				return err
			}
			for _, inc := range includes {
				if err := p.parseFile(cfg, inc, depth+1, inMatch, matchCriteria); err != nil {
					return err
				}
			}
			continue
		case "match":
			// Match 开启新的作用域，块内指令不参与全局关键字的比较
			cfg.Directives = append(cfg.Directives, Directive{
				Keyword: kw, Value: "", Args: args, File: abs, Line: lineNo,
				InMatch: true, MatchCriteria: args, Raw: raw,
			})
			inMatch = true
			matchCriteria = args
			continue
		}

		cfg.Directives = append(cfg.Directives, Directive{
			Keyword: kw, Value: firstWord(args), Args: args, File: abs, Line: lineNo,
			InMatch: inMatch, MatchCriteria: matchCriteria, Raw: raw,
		})
	}
	return sc.Err()
}

// splitKeyword 把一行拆成关键字与参数。
func splitKeyword(line string) (string, string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", ""
	}
	idx := strings.IndexAny(line, " \t")
	if idx < 0 {
		return line, ""
	}
	kw := line[:idx]
	args := strings.TrimSpace(line[idx+1:])
	// 去掉行内注释（仅当 # 前有空白时才视为注释开始）
	if c := strings.Index(args, " #"); c >= 0 {
		args = strings.TrimSpace(args[:c])
	}
	return kw, args
}

// firstWord 取参数中的第一个词。
func firstWord(args string) string {
	f := strings.Fields(args)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// expandIncludes 展开 Include 指令中的 glob 模式。
// OpenSSH 支持多个空格分隔的模式，且按展开后的顺序依次处理。
func (p *Parser) expandIncludes(args, parentFile string) ([]string, error) {
	var out []string
	for _, pattern := range strings.Fields(args) {
		// 相对路径按主配置目录解析
		if !filepath.IsAbs(pattern) {
			base := p.BaseDir
			if filepath.Dir(parentFile) != "" {
				base = filepath.Dir(parentFile)
			}
			pattern = filepath.Join(base, pattern)
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("Include 模式无效 %s: %w", pattern, err)
		}
		if len(matches) == 0 {
			// 允许不存在的 glob（OpenSSH 允许）
			continue
		}
		// OpenSSH 按 glob 返回顺序（即字典序）处理
		sort.Strings(matches)
		for _, m := range matches {
			info, err := os.Stat(m)
			if err != nil || info.IsDir() {
				continue
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// Effective 返回某关键字在全局作用域下真正生效的值，
// 以及决定该值的指令位置。
//
// 这是 OpenSSH first-match-wins 的直接实现：
// 遍历展开后的指令序列，第一个（且不在 Match 块内）命中该关键字的指令胜出。
func (c *Config) Effective(keyword string) (value string, dir *Directive, found bool) {
	lower := strings.ToLower(keyword)
	for i := range c.Directives {
		d := &c.Directives[i]
		if d.InMatch {
			continue // Match 块内的设置不构成全局默认值
		}
		if strings.ToLower(d.Keyword) == lower {
			return d.Value, d, true
		}
	}
	return "", nil, false
}

// EffectiveAll 返回某关键字在所有 Match 块中的取值（用于风险提示）。
func (c *Config) EffectiveAll(keyword string) []Directive {
	lower := strings.ToLower(keyword)
	var out []Directive
	for _, d := range c.Directives {
		if d.InMatch && strings.ToLower(d.Keyword) == lower {
			out = append(out, d)
		}
	}
	return out
}

// HasMatchBlock 判断配置中是否存在 Match 块。
func (c *Config) HasMatchBlock() bool {
	for _, d := range c.Directives {
		if d.InMatch {
			return true
		}
	}
	return false
}

// PasswordAuthEnabled 判断服务端当前是否允许密码登录。
//
// 综合 PasswordAuthentication 与 KbdInteractiveAuthentication：
// 在多数发行版中，ChallengeResponse/KbdInteractive 会间接允许密码认证，
// 只关掉 PasswordAuthentication 并不足以真正关闭密码登录。
func (c *Config) PasswordAuthEnabled() (bool, string) {
	reasons := []string{}
	for _, kw := range []string{"PasswordAuthentication", "KbdInteractiveAuthentication", "ChallengeResponseAuthentication"} {
		v, d, ok := c.Effective(kw)
		if !ok {
			// OpenSSH 默认值：PasswordAuthentication yes, KbdInteractive no
			if kw == "PasswordAuthentication" {
				reasons = append(reasons, fmt.Sprintf("%s 未设置(默认 yes)", kw))
			}
			continue
		}
		if !isNo(v) {
			reasons = append(reasons, fmt.Sprintf("%s=%s (%s:%d)", kw, v, filepath.Base(d.File), d.Line))
		}
	}
	if len(reasons) == 0 {
		return false, ""
	}
	return true, strings.Join(reasons, "; ")
}

// isNo 判断配置值是否为否。
func isNo(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), "no")
}

// IsYes 判断配置值是否为是。
func IsYes(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), "yes")
}
