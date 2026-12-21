package service

import "termferry/internal/store"

// Tools and MCP grants identify a host, not an individual project on it.
// Protect shared resources whenever any project on that host is locked.
// Callers hold wsMu, which also serializes grants and revocations.
func (s *Service) localOnlyLocked(ws *workspace) bool {
	return ws.localOnly || len(s.localProjects[ws.serverID]) != 0
}

func (s *Service) ProjectLocalOnly(scope store.OpsMemoryScope) (bool, error) {
	if _, err := s.opsMemoryServer(scope); err != nil {
		return false, err
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	return s.localProjects[scope.ServerID][scope.Project], nil
}

// SetProjectLocalOnly is a desktop-only operation. Unlocking a project never
// recreates previous grants or overrides a separate session restriction.
func (s *Service) SetProjectLocalOnly(scope store.OpsMemoryScope, enabled bool) error {
	if _, err := s.opsMemoryServer(scope); err != nil {
		return err
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if err := s.db.SetProjectLocalOnly(scope, enabled); err != nil {
		return err
	}
	projects := s.localProjects[scope.ServerID]
	if !enabled {
		delete(projects, scope.Project)
		return nil
	}
	if projects == nil {
		projects = make(map[string]bool)
		s.localProjects[scope.ServerID] = projects
	}
	projects[scope.Project] = true
	for _, ws := range s.workspaces {
		if ws.serverID == scope.ServerID {
			s.revokeExternalWorkspaceToolsLocked(ws)
		}
	}
	return nil
}
