package service

import (
	"errors"
	"fmt"
	"time"

	"termferry/internal/model"
	"termferry/internal/provision"
	"termferry/internal/sshx"
)

type EnablePasswordLoginInput struct {
	ServerID string `json:"serverId"`
}

func (s *Service) EnablePasswordLogin(in EnablePasswordLoginInput) (*ProvisionResult, error) {
	return s.SetServerPasswordLogin(in.ServerID, true, nil)
}

// SetServerPasswordLogin changes the daemon policy only after confirming key access
// for the management account, then checks that fresh key connections still work.
func (s *Service) SetServerPasswordLogin(serverID string, enabled bool, prompt AuthPrompt) (*ProvisionResult, error) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	srv, err := s.servers.Get(serverID)
	if err != nil {
		return nil, err
	}
	action, state, label := model.ActionDisablePass, "disabled", "关闭密码登录"
	if enabled {
		action, state, label = model.ActionEnablePass, "enabled", "开启密码登录"
	}

	target, err := s.connectionTarget(srv, prompt)
	if err != nil {
		return nil, err
	}
	opts := sshx.Options{AuthMethod: sshx.AuthPublicKey, KeyOnly: true, ExpectedHostKey: srv.HostKeyFingerprint}
	configs, err := s.managementKeyConfigs(srv)
	if err != nil {
		return nil, err
	}

	for _, config := range configs {
		login := *srv
		login.Connection = config
		if _, err := s.configureAuth(&login, &target, "", prompt); err != nil {
			continue
		}
		raw, _, err := sshx.Dial(target, opts)
		if err != nil {
			if !errors.Is(err, sshx.ErrAuthFailed) && !errors.Is(err, sshx.ErrKeyOnlyAuthRequired) {
				return nil, fmt.Errorf("验证管理账号 %s 的密钥登录: %w", srv.User, err)
			}
			continue
		}
		defer raw.Close()
		conn := sshx.PrivilegedCommands(raw)
		parsed, err := s.editor.ReadConfig(conn)
		if err != nil {
			return nil, fmt.Errorf("读取 sshd 配置失败，请确认管理账号可使用 root 或免交互 sudo: %w", err)
		}

		var backup provision.BackupHandle
		if enabled {
			backup, err = s.editor.SetPasswordAuthEnabled(conn, parsed)
		} else {
			backup, err = s.editor.SetPasswordAuthDisabled(conn, parsed)
		}
		if err == nil {
			err = s.reloadAuthConfig(conn, backup)
		}
		if err == nil {
			_, passwordEnabled, checkErr := s.editor.EffectiveAuth(conn)
			err = checkErr
			if err == nil && passwordEnabled != enabled {
				err = fmt.Errorf("sshd 的密码登录设置未生效")
			}
		}
		if err == nil {
			err = sshx.VerifyLogin(sshx.DefaultVerifyOptions(target, opts))
		}
		if err != nil {
			s.audit(srv.ID, srv.Alias, action, model.ResultFailure, label+"失败", err.Error())
			return nil, s.restoreAuthConfig(conn, backup, err)
		}

		now := time.Now()
		srv.PasswordLoginDisabled = !enabled
		srv.PasswordAuthState = state
		srv.LastVerifiedAt = &now
		srv.LastCheckAt = &now
		srv.LastCheckStatus = "ok"
		srv.LastCheckMessage = "已" + label
		var connection *model.ConnectionSettings
		if !enabled {
			connection = &config
		}
		if err := s.servers.UpdateStatusAndConnection(srv, connection); err != nil {
			return nil, s.restoreAuthConfig(conn, backup, fmt.Errorf("保存登录状态失败: %w", err))
		}
		s.audit(srv.ID, srv.Alias, action, model.ResultSuccess, "已"+label, "")
		return &ProvisionResult{Success: true, Message: "已" + label, PasswordAuthState: state}, nil
	}
	return nil, fmt.Errorf("管理账号 %s 暂无可用的本机私钥，请先为该账号绑定密钥并验证登录", srv.User)
}

func (s *Service) managementKeyConfigs(srv *model.Server) ([]model.ConnectionSettings, error) {
	var configs []model.ConnectionSettings
	if srv.Connection.AuthMode == "key" {
		configs = append(configs, srv.Connection)
	}
	users, err := s.ListServerUsers(srv.ID)
	if err != nil {
		return nil, err
	}
	primary, err := s.bindings.PrimaryKeyID(srv.ID)
	if err != nil {
		return nil, err
	}
	ids := []string{primary}
	for _, user := range users {
		if user.Username == srv.User {
			for _, key := range user.Keys {
				ids = append(ids, key.KeyID)
			}
			break
		}
	}
	seen := map[string]bool{"": true}
	if srv.Connection.AuthMode == "key" {
		seen[srv.Connection.KeyID] = true
	}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		config := srv.Connection
		config.AuthMode, config.KeyID = "key", id
		config.PrivateKeyPath, config.CredentialServerID = "", ""
		configs = append(configs, config)
	}
	return configs, nil
}

func (s *Service) reloadAuthConfig(conn *sshx.Client, backup provision.BackupHandle) error {
	if backup == nil || backup.IsEmpty() {
		return nil
	}
	if err := s.editor.Validate(conn); err != nil {
		return err
	}
	return s.editor.Reload(conn)
}

func (s *Service) restoreAuthConfig(conn *sshx.Client, backup provision.BackupHandle, cause error) error {
	if backup == nil || backup.IsEmpty() {
		return cause
	}
	if err := s.editor.Rollback(conn, backup); err != nil {
		return fmt.Errorf("%w。恢复 SSH 配置失败: %v", cause, err)
	}
	return fmt.Errorf("%w。已恢复原 SSH 配置", cause)
}
