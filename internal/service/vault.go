package service

import (
	"errors"

	"termferry/internal/sshx"
	"termferry/internal/vault"
)

func (s *Service) ReadCodexAPIKey(account string) (string, error) {
	key, err := s.credentials.Namespace(vault.Codex).Retrieve(account)
	var missing *vault.ErrNotFound
	if errors.As(err, &missing) {
		return "", nil
	}
	return key, err
}

func (s *Service) SaveCodexAPIKey(account, key string) error {
	return s.credentials.Namespace(vault.Codex).Store(account, key)
}

func (s *Service) DeleteCodexAPIKey(account string) error {
	return s.credentials.Namespace(vault.Codex).Delete(account)
}

func (s *Service) RevealProxyPassword(serverID string) (string, error) {
	server, err := s.servers.Get(serverID)
	if err != nil {
		return "", err
	}
	if !server.Connection.ProxyAuth {
		return "", &vault.ErrNotFound{ServerID: serverID}
	}
	raw, err := s.vault.Retrieve(proxyCredentialKey(serverID))
	if err != nil {
		return "", err
	}
	endpoint, err := sshx.ParseProxy(raw)
	if err != nil || endpoint == nil || endpoint.User == nil {
		return "", errors.New("无法读取代理凭据，请重新填写代理用户名和密码")
	}
	auth := endpoint.User
	endpoint.User = nil
	if endpoint.String() != server.Connection.ProxyURL {
		return "", errors.New("无法读取代理凭据，请重新填写代理用户名和密码")
	}
	value, _ := auth.Password()
	return value, nil
}
