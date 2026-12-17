package service

import (
	"context"
	"errors"
	"strings"
)

type WorkspaceTransferTarget struct {
	ServerID string
	Alias    string
	Host     string
	Port     int
	User     string
	HostKey  string
}

func (s *Service) WorkspaceTransferTarget(id string) (WorkspaceTransferTarget, error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if ws := s.workspaces[id]; ws != nil && !ws.disconnected {
		return ws.transferTarget, nil
	}
	return WorkspaceTransferTarget{}, errors.New("请连接原服务器后重试传输")
}

// FindTransferWorkspace only reuses a connection to the same saved endpoint, SSH user and host key.
func (s *Service) FindTransferWorkspace(id string, target WorkspaceTransferTarget) string {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if ws := s.workspaces[id]; ws != nil && !ws.disconnected {
		return id
	}
	if target.HostKey == "" {
		return ""
	}
	var match string
	var latest *workspace
	for id, ws := range s.workspaces {
		if strings.HasPrefix(id, "db-tunnel-") {
			continue
		}
		endpoint := ws.transferTarget
		if ws.disconnected || endpoint.ServerID != target.ServerID || endpoint.Host != target.Host ||
			endpoint.Port != target.Port || endpoint.User != target.User || endpoint.HostKey != target.HostKey {
			continue
		}
		if latest == nil || ws.connected.After(latest.connected) {
			match, latest = id, ws
		}
	}
	return match
}

func (s *Service) TransferWorkspaceFile(ctx context.Context, workspaceID, direction, localPath, remotePath string, folder bool, report func(int64, int64)) error {
	ws, err := s.getWorkspace(workspaceID)
	if err != nil {
		return err
	}
	return ws.sftp.Transfer(ctx, direction, localPath, remotePath, folder, report)
}
