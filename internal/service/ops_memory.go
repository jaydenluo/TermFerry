package service

import (
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"termferry/internal/model"
	"termferry/internal/store"
)

const maxOpsMemoryReferences = 5

var errOpsMemory = errors.New("无效的运维记忆、项目或服务器")
var errOpsMemoryHost = errors.New("引用运维记忆时，请只发送当前主机的资源")
var errOpsRulePreview = errors.New("规则预览已失效，请重新预览")
var errOpsReleaseBackup = errors.New("此生产主机要求发布前验证备份，请使用带备份验证的托管发布")

type OpsMemoryReference struct {
	Scope store.OpsMemoryScope `json:"scope"`
	IDs   []string             `json:"ids"`
}

type OpsMemoryCitation struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Content     string `json:"content"`
	Source      string `json:"source"`
	ObservedOn  string `json:"observedOn"`
	NeedsReview bool   `json:"needsReview"`
}

func (s *Service) opsMemoryServer(scope store.OpsMemoryScope) (*model.Server, error) {
	if scope.Project == "" || scope.Project != strings.TrimSpace(scope.Project) || len(scope.Project) > 240 ||
		!utf8.ValidString(scope.Project) || strings.ContainsFunc(scope.Project, unicode.IsControl) || scope.ServerID == "" {
		return nil, errOpsMemory
	}
	return s.servers.Get(scope.ServerID)
}

func (s *Service) SearchOpsMemories(scope store.OpsMemoryScope, query string) ([]store.OpsMemory, error) {
	return s.searchOpsMemories(scope, query, nil)
}

func (s *Service) searchOpsMemories(scope store.OpsMemoryScope, query string, ids []string) ([]store.OpsMemory, error) {
	if len(query) > 512 || len(ids) > maxOpsMemoryReferences {
		return nil, errOpsMemory
	}
	if _, err := s.opsMemoryServer(scope); err != nil {
		return nil, err
	}
	entries, err := s.db.SearchOpsMemories(scope, strings.TrimSpace(query), ids)
	today := time.Now().Format(time.DateOnly)
	for i := range entries {
		entries[i].NeedsReview = entries[i].ReviewOn != "" && entries[i].ReviewOn <= today
	}
	return entries, err
}

func (s *Service) SaveOpsMemory(scope store.OpsMemoryScope, entry store.OpsMemory) (store.OpsMemory, error) {
	if _, err := s.opsMemoryServer(scope); err != nil {
		return store.OpsMemory{}, err
	}
	switch entry.Kind {
	case "environment", "relationship", "incident", "procedure", "note":
	default:
		return store.OpsMemory{}, errOpsMemory
	}
	for _, field := range []struct {
		text *string
		size int
	}{{&entry.Title, 240}, {&entry.Source, 512}, {&entry.Content, 4096}} {
		raw := strings.TrimSpace(*field.text)
		if raw == "" || len(raw) > field.size || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
			return store.OpsMemory{}, errOpsMemory
		}
		*field.text = cleanAgentText(raw)
	}
	if _, err := time.Parse(time.DateOnly, entry.ObservedOn); err != nil {
		return store.OpsMemory{}, errOpsMemory
	}
	if entry.ReviewOn != "" {
		if _, err := time.Parse(time.DateOnly, entry.ReviewOn); err != nil || entry.ReviewOn < entry.ObservedOn {
			return store.OpsMemory{}, errOpsMemory
		}
	}
	switch {
	case entry.ID == "" && entry.Revision == 0:
		entry.ID = uuid.NewString()
	case uuid.Validate(entry.ID) != nil || entry.Revision < 1 || entry.Revision == math.MaxInt:
		return store.OpsMemory{}, errOpsMemory
	}
	entry.Revision++
	entry.NeedsReview = entry.ReviewOn != "" && entry.ReviewOn <= time.Now().Format(time.DateOnly)
	return entry, s.db.SaveOpsMemory(scope, entry)
}

func (s *Service) DeleteOpsMemory(scope store.OpsMemoryScope, id string, revision int) error {
	if uuid.Validate(id) != nil || revision < 1 {
		return errOpsMemory
	}
	if _, err := s.opsMemoryServer(scope); err != nil {
		return err
	}
	return s.db.DeleteOpsMemory(scope, id, revision)
}

func (s *Service) opsMemoryCitations(reference *OpsMemoryReference, workspaces *[]string) ([]OpsMemoryCitation, error) {
	if reference == nil || len(reference.IDs) == 0 {
		return nil, nil
	}
	if err := s.bindOpsMemoryWorkspaces(reference.Scope.ServerID, workspaces); err != nil {
		return nil, err
	}
	for _, id := range reference.IDs {
		if uuid.Validate(id) != nil {
			return nil, errOpsMemory
		}
	}
	entries, err := s.searchOpsMemories(reference.Scope, "", reference.IDs)
	if err != nil {
		return nil, err
	}
	citations := make([]OpsMemoryCitation, 0, len(entries))
	for _, entry := range entries {
		citations = append(citations, OpsMemoryCitation{
			ID: entry.ID, Title: entry.Title, Content: entry.Content, Source: entry.Source,
			ObservedOn: entry.ObservedOn, NeedsReview: entry.NeedsReview,
		})
	}
	return citations, nil
}

func (s *Service) bindOpsMemoryWorkspaces(serverID string, workspaces *[]string) error {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	bound := make(map[string]bool, len(*workspaces))
	for _, id := range *workspaces {
		if ws := s.workspaces[id]; ws == nil || ws.disconnected || ws.serverID != serverID {
			return errOpsMemoryHost
		}
		bound[id] = true
	}
	// A memory can be selected without a live resource reference. Preserve the
	// host's existing local-model restrictions in that case as well.
	for id, ws := range s.workspaces {
		if ws.serverID == serverID && !ws.disconnected && s.localOnlyLocked(ws) && !bound[id] {
			*workspaces = append(*workspaces, id)
		}
	}
	return nil
}

type OpsReleaseBackupPreview struct {
	Token     string               `json:"token"`
	Scope     store.OpsMemoryScope `json:"scope"`
	Alias     string               `json:"alias"`
	Host      string               `json:"host"`
	Port      int                  `json:"port"`
	ExpiresAt time.Time            `json:"expiresAt"`
	Enable    bool                 `json:"enable"`
	current   *store.OpsReleaseBackupRule
}

func (s *Service) GetOpsReleaseBackupRule(serverID string) (*store.OpsReleaseBackupRule, error) {
	return s.db.OpsReleaseBackupRule(serverID)
}

func (s *Service) PreviewOpsReleaseBackupRule(scope store.OpsMemoryScope, enable bool) (OpsReleaseBackupPreview, error) {
	s.opsRuleMu.Lock()
	defer s.opsRuleMu.Unlock()
	server, err := s.opsMemoryServer(scope)
	if err != nil {
		return OpsReleaseBackupPreview{}, err
	}
	active, err := s.GetOpsReleaseBackupRule(server.ID)
	if err != nil {
		return OpsReleaseBackupPreview{}, err
	}
	if enable == (active != nil) {
		return OpsReleaseBackupPreview{}, errors.New("规则状态已变更，请重新打开运维记忆")
	}
	preview := OpsReleaseBackupPreview{
		Token: uuid.NewString(), Scope: scope, Alias: server.Alias, Host: server.Host,
		Port: server.Port, ExpiresAt: time.Now().Add(2 * time.Minute), Enable: enable, current: active,
	}
	s.opsRulePreview = preview
	return preview, nil
}

func (s *Service) ConfirmOpsReleaseBackupRule(scope store.OpsMemoryScope, token string) (*store.OpsReleaseBackupRule, error) {
	s.opsRuleMu.Lock()
	defer s.opsRuleMu.Unlock()
	preview := s.opsRulePreview
	if token == "" || preview.Token != token || preview.Scope != scope || !time.Now().Before(preview.ExpiresAt) {
		return nil, errOpsRulePreview
	}
	// Keep the server target stable between validation and committing the rule.
	s.userMu.Lock()
	defer s.userMu.Unlock()
	server, err := s.opsMemoryServer(scope)
	if err != nil {
		return nil, err
	}
	if server.Host != preview.Host || server.Port != preview.Port || server.Alias != preview.Alias {
		return nil, errOpsRulePreview
	}
	// Serialize policy changes with the final check before Agent shell dispatch.
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if !time.Now().Before(preview.ExpiresAt) {
		return nil, errOpsRulePreview
	}
	var rule *store.OpsReleaseBackupRule
	if preview.Enable {
		rule = &store.OpsReleaseBackupRule{Project: scope.Project, ServerID: server.ID, ConfirmedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		err = s.db.ConfirmOpsReleaseBackupRule(*rule)
	} else {
		err = s.db.RevokeOpsReleaseBackupRule(*preview.current)
	}
	s.opsRulePreview = OpsReleaseBackupPreview{}
	return rule, err
}

func (s *Service) checkOpsAgentShell(serverID, operation string) error {
	switch operation {
	case "status", "list", "cancel":
		return nil
	}
	rule, err := s.GetOpsReleaseBackupRule(serverID)
	if err != nil {
		return err
	}
	if rule != nil {
		return errOpsReleaseBackup
	}
	return nil
}

func (s *Service) checkOpsReleaseBackup(target ToolTarget) error {
	rule, err := s.GetOpsReleaseBackupRule(target.ServerID)
	if err != nil {
		return err
	}
	if rule != nil && (!target.changeBackupVerified || target.changeBackup == "") {
		return errOpsReleaseBackup
	}
	return nil
}
