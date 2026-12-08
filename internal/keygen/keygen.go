// Package keygen 负责 SSH 密钥的生成、导入与指纹计算。
//
// 设计约束：私钥只在原地生成/引用，绝不复制到别处、绝不写入数据库。
// 数据库只保存私钥的路径与公钥内容。
package keygen

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"termferry/internal/model"
	"termferry/internal/sshx"
)

// Manager 管理密钥的生成与导入。
type Manager struct {
	// sshKeygenPath ssh-keygen 可执行文件路径
	sshKeygenPath string
}

// NewManager 创建密钥管理器，优先使用系统 ssh-keygen。
func NewManager() *Manager {
	p, err := exec.LookPath("ssh-keygen")
	if err != nil {
		p = "ssh-keygen"
	}
	return &Manager{sshKeygenPath: p}
}

// Generate 生成一把新密钥。
//
// passphrase 为空表示不设口令（便于自动化使用）；
// 非空则写入加密私钥。
func (m *Manager) Generate(dir, name, comment, passphrase string, algo model.Algorithm) (*model.Key, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建密钥目录失败: %w", err)
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("密钥文件已存在: %s", path)
	}

	algoArgs := []string{"-t", "ed25519"}
	switch algo {
	case model.AlgoRSA:
		algoArgs = []string{"-t", "rsa", "-b", "4096"}
	case model.AlgoECDSA:
		algoArgs = []string{"-t", "ecdsa", "-b", "521"}
	}

	args := append([]string{}, algoArgs...)
	args = append(args, "-f", path, "-N", passphrase, "-C", comment)

	cmd := exec.Command(m.sshKeygenPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ssh-keygen 执行失败: %w: %s", err, strings.TrimSpace(string(out)))
	}

	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		return nil, fmt.Errorf("读取公钥失败: %w", err)
	}
	fp, err := sshx.FingerprintOfKeyString(string(pub))
	if err != nil {
		return nil, err
	}

	// 私钥权限收紧
	_ = os.Chmod(path, 0o600)
	_ = os.Chmod(path+".pub", 0o644)

	return &model.Key{
		Name:           name,
		Algorithm:      algo,
		PrivateKeyPath: path,
		PublicKey:      strings.TrimSpace(string(pub)),
		Fingerprint:    fp,
		HasPassphrase:  passphrase != "",
		Managed:        true,
	}, nil
}

// Import 导入一把已有的私钥（只引用路径，不复制）。
//
// 读取公钥与指纹用于登记。私钥内容不会被复制到其他位置。
func (m *Manager) Import(privateKeyPath, alias string, passphrase string) (*model.Key, error) {
	abs := sshx.NormalizePath(privateKeyPath)
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("私钥文件不存在: %s", abs)
	}

	// 优先读取同名 .pub，其次解析私钥推导公钥
	pubKey := ""
	pubPath := abs + ".pub"
	if data, err := os.ReadFile(pubPath); err == nil {
		pubKey = strings.TrimSpace(string(data))
	}

	hasPassphrase := false
	privData, rerr0 := os.ReadFile(abs)
	if rerr0 != nil {
		return nil, fmt.Errorf("读取私钥失败: %w", rerr0)
	}
	signer, err := ssh.ParsePrivateKey(privData)
	if err != nil {
		// 可能带口令：尝试用口令解析
		if passphrase != "" {
			data, rerr := os.ReadFile(abs)
			if rerr != nil {
				return nil, fmt.Errorf("读取私钥失败: %w", rerr)
			}
			if _, perr := ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase)); perr != nil {
				return nil, fmt.Errorf("私钥口令错误或格式不支持: %w", perr)
			}
			hasPassphrase = true
		} else {
			return nil, fmt.Errorf("无法解析私钥（可能需要口令）: %w", err)
		}
	} else {
		hasPassphrase = false
		if pubKey == "" {
			// 从私钥推导公钥
			pub := signer.PublicKey().Marshal()
			pubKey = fmt.Sprintf("%s %s", signer.PublicKey().Type(), base64Encode(pub))
		}
	}

	fp := ""
	if pubKey != "" {
		if f, ferr := sshx.FingerprintOfKeyString(pubKey); ferr == nil {
			fp = f
		}
	}

	algo := model.AlgoED25519
	if t := sshx.KeyTypeOf(pubKey); t != "" {
		switch {
		case strings.Contains(t, "rsa"):
			algo = model.AlgoRSA
		case strings.Contains(t, "ecdsa"):
			algo = model.AlgoECDSA
		}
	}

	return &model.Key{
		Name:           alias,
		Algorithm:      algo,
		PrivateKeyPath: abs,
		PublicKey:      pubKey,
		Fingerprint:    fp,
		HasPassphrase:  hasPassphrase,
		Managed:        false,
	}, nil
}

// VerifyPrivateKey 校验私钥可用性（用于体检前的自检）。
func (m *Manager) VerifyPrivateKey(path string) error {
	abs := sshx.NormalizePath(path)
	if _, err := os.Stat(abs); err != nil {
		return fmt.Errorf("私钥文件不存在: %s", abs)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("读取私钥失败: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return fmt.Errorf("私钥解析失败: %w", err)
	}
	if signer == nil {
		return fmt.Errorf("私钥无效")
	}
	return nil
}

// base64Encode 标准的 base64 编码（无换行）。
func base64Encode(b []byte) string {
	const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var sb strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		n = uint32(b[i]) << 16
		if rem > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(b[i+2])
		}
		sb.WriteByte(chars[(n>>18)&0x3F])
		sb.WriteByte(chars[(n>>12)&0x3F])
		if rem > 1 {
			sb.WriteByte(chars[(n>>6)&0x3F])
		} else {
			sb.WriteByte('=')
		}
		if rem > 2 {
			sb.WriteByte(chars[n&0x3F])
		} else {
			sb.WriteByte('=')
		}
	}
	return sb.String()
}
