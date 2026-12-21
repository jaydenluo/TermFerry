package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"termferry/internal/team"
	"termferry/internal/vault"
)

var errTeamDisconnected = errors.New("请先连接团队服务")

const teamEndpointSetting = "team.shared_endpoint"

var teamCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^\s/@]+:[^\s/@]+@`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{10,})\b`),
	regexp.MustCompile(`(?i)(?:--(?:password|token|secret|api-key)\s+|(?:cookie|set-cookie)\s*:\s*)[^\r\n]+`),
}

// SanitizeTeamText is used for both the local preview and the server's write boundary.
func SanitizeTeamText(text string) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	for _, pattern := range teamCredentialPatterns {
		text = pattern.ReplaceAllString(text, "[redacted]")
	}
	return cleanAgentText(text)
}

type TeamConnection struct {
	Endpoint string `json:"endpoint"`
	Identity string `json:"identity"`
}

func (s *Service) teamKeyAccount() string {
	hash := sha256.Sum256([]byte(s.dataDir))
	return hex.EncodeToString(hash[:])
}

func (s *Service) TeamConnection(create bool) (TeamConnection, error) {
	s.teamIdentityMu.Lock()
	defer s.teamIdentityMu.Unlock()
	connection := TeamConnection{Endpoint: s.settings.Get(teamEndpointSetting, "")}
	if !create && connection.Endpoint == "" {
		return connection, nil
	}
	key, err := s.credentials.TeamIdentity(s.teamKeyAccount(), create)
	var missing *vault.ErrNotFound
	if errors.As(err, &missing) {
		return connection, nil
	}
	if err != nil {
		return connection, err
	}
	connection.Identity = team.Identity(key)
	return connection, nil
}

func (s *Service) ConnectTeam(ctx context.Context, address string) (TeamConnection, error) {
	s.teamIdentityMu.Lock()
	defer s.teamIdentityMu.Unlock()
	endpoint, err := team.Endpoint(address)
	if err != nil {
		return TeamConnection{}, err
	}
	key, err := s.credentials.TeamIdentity(s.teamKeyAccount(), true)
	if err != nil {
		return TeamConnection{}, err
	}
	if _, err := team.Call(ctx, endpoint, key, team.Request{Action: "projects"}); err != nil {
		return TeamConnection{}, err
	}
	return TeamConnection{Endpoint: endpoint, Identity: team.Identity(key)}, s.settings.Set(teamEndpointSetting, endpoint)
}

func (s *Service) DisconnectTeam() error {
	s.teamIdentityMu.Lock()
	defer s.teamIdentityMu.Unlock()
	return s.settings.Delete(teamEndpointSetting)
}

func (s *Service) TeamRequest(ctx context.Context, input team.Request) (team.Response, error) {
	s.teamIdentityMu.Lock()
	endpoint := s.settings.Get(teamEndpointSetting, "")
	if endpoint == "" {
		s.teamIdentityMu.Unlock()
		return team.Response{}, errTeamDisconnected
	}
	key, err := s.credentials.TeamIdentity(s.teamKeyAccount(), false)
	s.teamIdentityMu.Unlock()
	if err != nil {
		return team.Response{}, err
	}
	if input.Action == "publish" {
		input.Title = SanitizeTeamText(input.Title)
		input.Summary = SanitizeTeamText(input.Summary)
	}
	return team.Call(ctx, endpoint, key, input)
}
