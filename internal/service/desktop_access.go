package service

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// DesktopAuthorization is a one-run instruction from the trusted desktop.
// It is never part of AgentInput, the model context or persisted task selections.
type DesktopAuthorization struct {
	Mode      string `json:"mode"`
	ExpiresAt int64  `json:"expiresAt"` // absolute Unix milliseconds
	Shell     bool   `json:"shell"`
	Write     bool   `json:"write"`
	Elevate   bool   `json:"elevate"`
	Release   bool   `json:"release"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

func desktopRule(selection AgentResourceSelection, auth *DesktopAuthorization, now time.Time) (ToolRule, error) {
	rule := ToolRule{ExpiresAt: now.Add(5 * time.Minute), desktop: true}
	if auth == nil {
		return rule, nil
	}
	expires := time.UnixMilli(auth.ExpiresAt)
	if !expires.After(now) || expires.After(rule.ExpiresAt) {
		return ToolRule{}, ErrToolDenied
	}
	rule.ExpiresAt = expires
	switch auth.Mode {
	case "read":
		if auth.Shell || auth.Write || auth.Elevate || auth.Release {
			return ToolRule{}, ErrToolDenied
		}
	case "collaborative":
		rule.Mode = ToolCollaborative
	case "autonomous":
		rule.Mode = ToolAutonomous
	default:
		return ToolRule{}, ErrToolArguments
	}
	host := selection.Kind == ToolWorkspaceResource
	dir := selection.Kind == ToolDirectoryResource || selection.Kind == ToolLocalDirectoryResource
	if auth.Shell && !host || auth.Elevate && !host && !(dir && selection.Account == "root") ||
		auth.Release && (!dir || !auth.Write) || selection.Account == "root" && (host || dir) && (auth.Shell || auth.Write) && !auth.Elevate {
		return ToolRule{}, ErrToolDenied
	}
	if auth.Write {
		rule.Permissions |= ToolWrite
	}
	if auth.Shell {
		rule.Permissions |= ToolShell
	}
	if auth.Elevate {
		rule.Permissions |= ToolElevate
	}
	if auth.Release {
		rule.Permissions |= toolRelease
	}
	// Only an exact managed file replacement can run unattended. Arbitrary
	// shell commands, releases, database changes and elevation always prompt.
	if auth.Path != "" || auth.Content != "" {
		input := managedFileInput{Path: auth.Path, Content: &auth.Content}
		if rule.Mode != ToolAutonomous || !auth.Write || selection.Kind != ToolDirectoryResource ||
			auth.Elevate || validateManagedFile(input) != nil {
			return ToolRule{}, ErrToolArguments
		}
		args, err := json.Marshal(input)
		if err != nil {
			return ToolRule{}, err
		}
		rule.NonProduction = true
		rule.AutonomousActions = []ToolActionAuthorization{{Name: "files.write", Arguments: args}}
	}
	return rule, nil
}

// Never trust a client-provided environment label. Unknown hosts, changed
// endpoints and hosts with a production backup policy stay protected.
func (s *Service) desktopNonProduction(g *toolGrant) bool {
	if s.servers == nil || s.db == nil || g.spec.Kind != ToolDirectoryResource || g.endpoint.HostKey == "" {
		return false
	}
	server, err := s.servers.Get(g.spec.ServerID)
	if err != nil || server.Host != g.endpoint.Host || server.Port != g.endpoint.Port ||
		server.User != g.spec.Account || (server.HostKeyFingerprint != "" && server.HostKeyFingerprint != g.endpoint.HostKey) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(server.Group)) {
	case "development", "test", "local":
		rule, err := s.GetOpsReleaseBackupRule(server.ID)
		return err == nil && rule == nil
	}
	return false
}

func (s *Service) GrantDesktopResource(session *ToolSession, selection AgentResourceSelection, auth *DesktopAuthorization) (string, error) {
	if session == nil || session.service != s || session.caller.entry != "agent" {
		return "", ErrToolDenied
	}
	rule, err := desktopRule(selection, auth, time.Now())
	if err != nil {
		return "", err
	}
	if selection.Kind == ToolDatabaseResource {
		if selection.Schema == "" {
			selection.Schema = selection.Database
		}
		rule.databaseSelection = &selection
		return s.GrantDatabaseToolResource(session, selection.WorkspaceID, selection.Connection, selection.Database, selection.Schema, rule)
	}
	return s.GrantToolResource(session, ToolResourceSpec{
		WorkspaceID: selection.WorkspaceID, ServerID: selection.ServerID, Account: selection.Account,
		Kind: selection.Kind, ResourceID: selection.ResourceID,
	}, rule)
}

// A managed release also needs a separately selected, matching host.
// Register it as a dependency so revocation, narrowing and expiry cancel
// even a release already waiting at the approval dialog.
func (s *Service) releasePermission(state *toolSessionState, grant *toolGrant, tool registeredTool, selected []string) (*toolGrant, bool) {
	if !grant.desktop || tool.need&toolRelease == 0 {
		return nil, true
	}
	for handle, host := range state.grants {
		if host.spec.Kind == ToolWorkspaceResource && host.workspace == grant.workspace &&
			host.permissions&ToolShell != 0 && s.liveToolGrant(host, time.Now()) &&
			(selected == nil || slices.Contains(selected, handle)) {
			return host, true
		}
	}
	return nil, false
}
