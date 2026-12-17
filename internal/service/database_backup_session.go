package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"termferry/internal/sshx"
)

func (s *Service) backupHostKey(host string, port int) string {
	return s.settings.Get("ssh-host-key:"+net.JoinHostPort(host, strconv.Itoa(port)), "")
}

// Legacy daily records contain a profile signature, but no SSH endpoint.
// Only migrate from the exact profile and an independently pinned host key.
// Never learn a fingerprint from a scheduled connection or a live workspace.
func (s *Service) migrateBackupEndpoint(r *databaseBackupPresetRecord) error {
	if r.SSH != nil {
		return nil
	}
	profiles, err := s.readDatabaseProfiles("WHERE id=?", r.ProfileID)
	if err != nil {
		return err
	}
	if len(profiles) != 1 || databaseBackupProfileSignature(profiles[0]) != r.Signature {
		return errors.New("数据库连接配置已变化，请重新保存备份配置")
	}
	profile := profiles[0]
	if r.ServerID != "" && r.ServerID != profile.ServerID {
		return errors.New("SSH 配置已变化，请重新保存备份配置")
	}
	if profile.ServerID == "" || profile.Transport == "local" {
		r.ServerID = profile.ServerID
		return nil
	}
	srv, err := s.servers.Get(profile.ServerID)
	if err != nil {
		return errors.New("找不到原 SSH 服务器，请重新保存备份配置")
	}
	srv, err = s.loginServer(srv, "", "")
	if err != nil {
		return err
	}
	key := srv.HostKeyFingerprint
	trusted := s.backupHostKey(srv.Host, srv.Port)
	if key == "" {
		key = trusted
	}
	if key == "" || (trusted != "" && key != trusted) {
		return errors.New("旧备份计划缺少可信的 SSH 主机指纹，请手动核对指纹后重新保存备份配置")
	}
	r.SSH = &WorkspaceTransferTarget{ServerID: srv.ID, Host: srv.Host, Port: srv.Port, User: srv.User, HostKey: key}
	r.ServerID = srv.ID
	r.NeedsPassword = profile.HasPassword
	return nil
}

// Pin the actual workspace login and key observed when the preset was saved.
// Never prompt for trust or interactive credentials from a cron callback.
func (s *Service) connectBackupSSH(ctx context.Context, saved WorkspaceTransferTarget, ws *workspace) error {
	srv, err := s.servers.Get(saved.ServerID)
	if err != nil {
		return errors.New("找不到原 SSH 服务器，请重新保存备份配置")
	}
	srv, err = s.loginServer(srv, "", "")
	if err != nil {
		return err
	}
	trusted := s.backupHostKey(srv.Host, srv.Port)
	if saved.HostKey == "" || srv.Host != saved.Host || srv.Port != saved.Port || srv.User != saved.User ||
		(srv.HostKeyFingerprint != "" && srv.HostKeyFingerprint != saved.HostKey) || (trusted != "" && trusted != saved.HostKey) {
		return errors.New("SSH 主机身份或登录用户已变化，请核对服务器及指纹后重新保存备份配置")
	}
	srv.HostKeyFingerprint = saved.HostKey
	target, err := s.connectionTarget(srv, nil)
	if err != nil {
		return err
	}
	if target.Route != nil {
		for i := range target.Route.Hops {
			hop := &target.Route.Hops[i]
			if hop.Options.ExpectedHostKey == "" {
				hop.Options.ExpectedHostKey = s.backupHostKey(hop.Target.Host, hop.Target.Port)
				if hop.Options.ExpectedHostKey == "" {
					return errors.New("请先手动连接并核对 SSH 跳板机指纹")
				}
			}
		}
	}
	ws.conn, ws.auth, ws.hostKey, err = s.dialWorkspaceTarget(ctx, srv, target, "", nil, sshx.Options{})
	if errors.Is(err, sshx.ErrHostKeyMismatch) {
		return fmt.Errorf("SSH 主机身份变化，请先核对服务器指纹并重新保存计划: %w", err)
	}
	return err
}

func (s *Service) reusableBackupWorkspace(r databaseBackupPresetRecord) (string, *[32]byte) {
	s.wsMu.Lock()
	ids := []string{directDatabaseWorkspaceID}
	for id, ws := range s.workspaces {
		if ws.disconnected || ws.transferTarget.HostKey == "" {
			continue
		}
		if r.SSH != nil {
			a, b := ws.transferTarget, *r.SSH
			a.Alias, b.Alias = "", ""
			if a != b {
				continue
			}
		}
		ids = append(ids, id)
	}
	s.wsMu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		target, err := s.databaseBackupTarget(id, r.ProfileID)
		if err == nil && databaseBackupProfileSignature(target.profile) == r.Signature {
			return id, &target.restoreKey
		}
	}
	return "", nil
}

func (s *Service) runScheduledDatabaseBackup(run scheduledBackupRun, now time.Time) error {
	r := run.record
	ctx, cancel := context.WithTimeout(run.ctx, 24*time.Hour)
	defer cancel()
	job := r.scheduledJob(now, now.Format(backupMinute))
	job.Path = databaseBackupPresetPath(r.Directory, now)
	input := r.Input
	input.preset = &r
	input.Path, input.Overwrite = job.Path, false
	input.scheduledJob = &job
	fail := func(err error) error {
		job.Status = "failed"
		if ctx.Err() != nil {
			job.Status = "canceled"
			job.ScheduleReason = "计划已更改或应用正在退出"
		}
		job.Error, job.FinishedAt = err.Error(), time.Now().UTC()
		if backupDiskFull(err) {
			job.Error = "本机磁盘空间不足，请释放空间后重试。" + job.Error
		}
		return s.saveDatabaseBackupJob(job)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if run.preflightErr != nil {
		return fail(run.preflightErr)
	}
	workspaceID, key := s.reusableBackupWorkspace(r)
	if workspaceID != "" {
		job.SessionMode = "reused"
		input.scheduledSession = key
	} else {
		job.SessionMode = "temporary"
		var err error
		workspaceID, err = s.openScheduledWorkspace(ctx, r)
		if err != nil {
			return fail(err)
		}
		defer s.CloseWorkspace(workspaceID)
	}
	started := false
	_, err := s.CreateDatabaseBackup(ctx, workspaceID, r.ProfileID, input, func(p DatabaseBackupProgress) {
		if p.Stage == "preflight" {
			started = true
		}
	})
	if err != nil && !started {
		return fail(err)
	}
	// The engine owns the same job from preflight through verification.
	return err
}

func (s *Service) openScheduledWorkspace(ctx context.Context, r databaseBackupPresetRecord) (string, error) {
	// A private ID keeps interactive opens, transactions and cleanup separate.
	workspaceID := "backup-" + uuid.NewString()
	ws := &workspace{serverID: r.ServerID}
	if r.SSH != nil {
		if r.SSH.ServerID != r.ServerID {
			return "", errors.New("SSH 配置已变化，请重新保存备份配置")
		}
		if err := s.connectBackupSSH(ctx, *r.SSH, ws); err != nil {
			return "", fmt.Errorf("自动连接 SSH 失败，请检查已保存的登录凭据和主机指纹: %w", err)
		}
		ws.transferTarget = *r.SSH
	}
	s.wsMu.Lock()
	s.workspaces[workspaceID] = ws
	s.wsMu.Unlock()
	if _, err := s.openDatabaseConnection(ctx, workspaceID, r.ProfileID, "", false, &r); err != nil {
		s.CloseWorkspace(workspaceID)
		return "", fmt.Errorf("自动连接数据库失败，请核对连接并保存所需的认证资料: %w", err)
	}
	return workspaceID, nil
}
