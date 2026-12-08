package service

import "termferry/internal/vault"

// vaultAvailable 检测系统钥匙串是否可用。
func vaultAvailable() bool { return vault.Available() }
