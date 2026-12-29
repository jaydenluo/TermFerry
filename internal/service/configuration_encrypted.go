package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"termferry/internal/sshx"
	"termferry/internal/vault"
)

// Version 2 authenticates the entire snapshot, including the host-to-secret mapping.
type encryptedConfiguration struct {
	Version int    `json:"version"`
	Salt    []byte `json:"salt"`
	Data    []byte `json:"data"`
}

type backupPasswords struct {
	Servers   map[string]string
	Databases map[string]string
	Proxies   map[string]string
}

type portableConfiguration struct {
	ConfigurationBackup
	Shortcuts      json.RawMessage `json:"shortcuts"`
	ShortcutGroups json.RawMessage `json:"shortcutGroups"`
	Favorites      json.RawMessage `json:"favorites"`
	PasswordCount  int             `json:"passwordCount"`
}

type protectedConfiguration struct {
	Config    portableConfiguration
	Passwords backupPasswords
}

func configurationCipher(passphrase string, salt []byte) (cipher.AEAD, error) {
	key := argon2.IDKey([]byte(passphrase), salt, 3, 64*1024, 2, 32)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Service) EncryptConfiguration(local, passphrase string) (string, error) {
	if utf8.RuneCountInString(strings.TrimSpace(passphrase)) < 8 {
		return "", errors.New("备份口令至少需要 8 个字符")
	}
	var config portableConfiguration
	if json.Unmarshal([]byte(local), &config) != nil || config.Shortcuts == nil || config.ShortcutGroups == nil || config.Favorites == nil {
		return "", errors.New("无效的配置备份文件")
	}
	passwords := backupPasswords{Servers: map[string]string{}, Databases: map[string]string{}, Proxies: map[string]string{}}
	backup, err := s.configurationBackup(&passwords)
	if err != nil {
		return "", err
	}
	config.ConfigurationBackup = *backup
	config.PasswordCount = len(passwords.Servers) + len(passwords.Databases) + len(passwords.Proxies)
	plain, err := json.Marshal(protectedConfiguration{config, passwords})
	if err != nil {
		return "", err
	}
	defer clear(plain)
	envelope := encryptedConfiguration{Version: 2, Salt: make([]byte, 16)}
	rand.Read(envelope.Salt)
	aead, err := configurationCipher(passphrase, envelope.Salt)
	if err != nil {
		return "", err
	}
	envelope.Data = aead.Seal(nil, nil, plain, nil)
	data, err := json.Marshal(envelope)
	return string(data), err
}

func openConfiguration(contents, passphrase string) (*protectedConfiguration, error) {
	var envelope encryptedConfiguration
	if json.Unmarshal([]byte(contents), &envelope) != nil || envelope.Version != 2 || len(envelope.Salt) != 16 || len(envelope.Data) < 28 {
		return nil, errors.New("无效的配置备份文件")
	}
	aead, err := configurationCipher(passphrase, envelope.Salt)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, envelope.Data, nil)
	if err != nil {
		return nil, errors.New("备份口令错误或文件已损坏")
	}
	defer clear(plain)
	var snapshot protectedConfiguration
	if json.Unmarshal(plain, &snapshot) != nil || snapshot.Config.Version != 1 {
		return nil, errors.New("无效的配置备份文件")
	}
	return &snapshot, nil
}

func PreviewEncryptedConfiguration(contents, passphrase string) (string, error) {
	snapshot, err := openConfiguration(contents, passphrase)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(snapshot.Config)
	return string(data), err
}

func (s *Service) ImportEncryptedConfiguration(contents, passphrase string, sections ConfigurationSections, replace, restore bool) (*ConfigurationImport, error) {
	snapshot, err := openConfiguration(contents, passphrase)
	if err != nil {
		return nil, err
	}
	if !restore || !sections.Servers {
		snapshot.Passwords = backupPasswords{}
	}
	return s.importConfigurationSections(snapshot.Config.ConfigurationBackup, sections, replace, snapshot.Passwords)
}

func matchesProxySecret(proxyURL, secret string) bool {
	endpoint, err := sshx.ParseProxy(secret)
	if err != nil || endpoint == nil || endpoint.User == nil {
		return false
	}
	endpoint.User = nil
	return endpoint.String() == proxyURL
}

func (s *Service) collectPasswords(backup *ConfigurationBackup, passwords *backupPasswords) error {
	for _, server := range backup.Servers {
		if server.ProxyAuth {
			proxy, err := s.vault.Retrieve(proxyCredentialKey(server.ID))
			if err != nil || !matchesProxySecret(server.ProxyURL, proxy) {
				return errors.New("无法读取代理凭据，请重新填写代理用户名和密码")
			}
			passwords.Proxies[server.ID] = proxy
		}
		secret, err := s.vault.Retrieve(server.ID)
		var missing *vault.ErrNotFound
		if errors.As(err, &missing) {
			continue
		}
		if err != nil {
			return err
		}
		if secret != "" {
			passwords.Servers[server.ID] = secret
		}
	}
	for _, profile := range backup.DatabaseProfiles {
		password, err := s.databasePassword(context.Background(), profile, "")
		if err != nil {
			return err
		}
		if password != "" {
			passwords.Databases[profile.ID] = password
		}
	}
	return nil
}
