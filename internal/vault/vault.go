// Package vault 负责敏感信息（服务器密码）的安全存储。
//
// 策略：
//   - 默认情况下密码只在内存中用一次即弃，绝不落盘；
//   - 用户显式选择"记住密码"时，存入系统钥匙串
//     （macOS Keychain / Windows 凭据管理器 / Linux Secret Service）；
//   - 私钥永不进入本模块，只存路径。
package vault

import (
	"fmt"
	"strings"

	"github.com/zalando/go-keyring"
)

// ServiceName 沿用旧版钥匙串服务名，以继续读取已保存的密码。
const ServiceName = "skmanager"

// Vault 是密码存储接口。
type Vault interface {
	// Store 保存密码
	Store(serverID, password string) error
	// Retrieve 读取密码
	Retrieve(serverID string) (string, error)
	// Delete 删除密码
	Delete(serverID string) error
	// Has 判断是否存在
	Has(serverID string) bool
}

// ErrNotFound 表示钥匙串中没有对应条目。
type ErrNotFound struct {
	ServerID string
}

func (e *ErrNotFound) Error() string {
	return "钥匙串中未找到该服务器的密码"
}

// KeyringVault 使用系统钥匙串的实现。
type KeyringVault struct{}

// NewKeyringVault 创建钥匙串存储。
func NewKeyringVault() *KeyringVault { return &KeyringVault{} }

// Store 把密码写入系统钥匙串。
func (v *KeyringVault) Store(serverID, password string) error {
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("密码为空，拒绝存储")
	}
	if err := keyring.Set(ServiceName, serverID, password); err != nil {
		return fmt.Errorf("写入系统钥匙串失败: %w", err)
	}
	return nil
}

// Retrieve 从系统钥匙串读取密码。
func (v *KeyringVault) Retrieve(serverID string) (string, error) {
	pw, err := keyring.Get(ServiceName, serverID)
	if err != nil {
		if isNotFound(err) {
			return "", &ErrNotFound{ServerID: serverID}
		}
		return "", fmt.Errorf("读取系统钥匙串失败: %w", err)
	}
	return pw, nil
}

// Delete 从系统钥匙串删除密码。
func (v *KeyringVault) Delete(serverID string) error {
	if err := keyring.Delete(ServiceName, serverID); err != nil {
		if isNotFound(err) {
			return nil
		}
		return fmt.Errorf("删除钥匙串条目失败: %w", err)
	}
	return nil
}

// Has 判断钥匙串中是否存在条目。
func (v *KeyringVault) Has(serverID string) bool {
	_, err := v.Retrieve(serverID)
	return err == nil
}

// isNotFound 判断错误是否为"条目不存在"。
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such") ||
		strings.Contains(msg, "cannot find") ||
		strings.Contains(msg, "未找到")
}

// Available 检测当前系统是否支持钥匙串。
func Available() bool {
	probe := "skmanager_probe"
	if err := keyring.Set(ServiceName, probe, "1"); err != nil {
		return false
	}
	_ = keyring.Delete(ServiceName, probe)
	return true
}
