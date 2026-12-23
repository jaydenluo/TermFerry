package settings

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"termferry/internal/service"
)

const maxConfigurationBackupSize = 16 << 20

// GetConfigurationBackup returns only the allowlisted server and sync configuration.
func (a *Settings) GetConfigurationBackup() (*service.ConfigurationBackup, error) {
	return a.svc.ConfigurationBackup()
}

// SaveConfigurationBackup writes a backup at the path selected in the native file dialog.
func (a *Settings) SaveConfigurationBackup(path, contents string) error {
	if len(contents) > maxConfigurationBackupSize || !json.Valid([]byte(contents)) {
		return fmt.Errorf("无效的配置备份文件")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".termferry-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.WriteString(contents); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ReadConfigurationBackup reads a JSON file selected in the native file dialog.
func (a *Settings) ReadConfigurationBackup(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("无效的配置备份文件")
	}
	contents, err := io.ReadAll(io.LimitReader(file, maxConfigurationBackupSize+1))
	if err != nil {
		return "", err
	}
	if len(contents) > maxConfigurationBackupSize || !json.Valid(contents) {
		return "", fmt.Errorf("无效的配置备份文件")
	}
	return string(contents), nil
}

// ImportConfigurationBackup adds the portable config and returns the server ID mapping.
func (a *Settings) ImportConfigurationBackup(contents string) (*service.ConfigurationImport, error) {
	return a.ImportConfigurationSections(contents, service.ConfigurationSections{Servers: true, Groups: true, Tasks: true}, false)
}

// ReplaceConfigurationBackup replaces the local configuration with the selected backup.
func (a *Settings) ReplaceConfigurationBackup(contents string) (*service.ConfigurationImport, error) {
	return a.ImportConfigurationSections(contents, service.ConfigurationSections{Servers: true, Groups: true, Tasks: true}, true)
}

func (a *Settings) ImportConfigurationSections(contents string, sections service.ConfigurationSections, replace bool) (*service.ConfigurationImport, error) {
	if len(contents) > maxConfigurationBackupSize {
		return nil, fmt.Errorf("无效的配置备份文件")
	}
	var backup service.ConfigurationBackup
	if err := json.Unmarshal([]byte(contents), &backup); err != nil {
		return nil, fmt.Errorf("无效的配置备份文件")
	}
	return a.svc.ImportConfigurationSections(backup, sections, replace)
}

func (a *Settings) SaveEncryptedConfiguration(path, local, passphrase string) error {
	contents, err := a.svc.EncryptConfiguration(local, passphrase)
	if err != nil {
		return err
	}
	return a.SaveConfigurationBackup(path, contents)
}

func (a *Settings) PreviewEncryptedConfiguration(contents, passphrase string) (string, error) {
	if len(contents) > maxConfigurationBackupSize {
		return "", fmt.Errorf("无效的配置备份文件")
	}
	return service.PreviewEncryptedConfiguration(contents, passphrase)
}

func (a *Settings) ImportEncryptedConfiguration(contents, passphrase string, sections service.ConfigurationSections, replace, restore bool) (*service.ConfigurationImport, error) {
	if len(contents) > maxConfigurationBackupSize {
		return nil, fmt.Errorf("无效的配置备份文件")
	}
	return a.svc.ImportEncryptedConfiguration(contents, passphrase, sections, replace, restore)
}
