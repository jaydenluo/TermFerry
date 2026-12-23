package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/google/uuid"

	"termferry/internal/filesync"
	"termferry/internal/model"
	"termferry/internal/store"
	"termferry/internal/vault"
)

// BackupServer limits exports to host identity and portable connection settings.
type BackupServer struct {
	ID          string   `json:"id"`
	Alias       string   `json:"alias"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	User        string   `json:"user"`
	Group       string   `json:"group"`
	ExpiryDate  string   `json:"expiryDate"`
	DefaultPath string   `json:"defaultPath"`
	TimeoutMS   int      `json:"timeoutMs"`
	HeartbeatMS *int     `json:"heartbeatMs"`
	JumpIDs     []string `json:"jumpIds"`
}

// ConfigurationBackup stores the portable database portion of a versioned backup.
type ConfigurationBackup struct {
	Version          int               `json:"version"`
	SourceOS         string            `json:"sourceOS,omitempty"`
	Servers          []BackupServer    `json:"servers"`
	Groups           []string          `json:"groups"`
	Tasks            []filesync.Task   `json:"tasks"`
	DatabaseProfiles []DatabaseProfile `json:"databaseProfiles"`
}

// ConfigurationSections selects database categories to import.
type ConfigurationSections struct {
	Servers bool `json:"servers"`
	Groups  bool `json:"groups"`
	Tasks   bool `json:"tasks"`
}

// ConfigurationImport maps imported server IDs and reports the merge.
type ConfigurationImport struct {
	ServerIDs                 map[string]string `json:"serverIds"`
	Servers                   int               `json:"servers"`
	Tasks                     int               `json:"tasks"`
	Skipped                   int               `json:"skipped"`
	Passwords                 int               `json:"passwords"`
	CredentialCleanupFailures int               `json:"credentialCleanupFailures"`
	TasksNeedingLocalPath     int               `json:"tasksNeedingLocalPath"`
}

func (s *Service) ConfigurationBackup() (*ConfigurationBackup, error) {
	return s.configurationBackup(nil)
}
func (s *Service) configurationBackup(passwords *backupPasswords) (*ConfigurationBackup, error) {
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()
	servers, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	groups, err := s.servers.ListGroups()
	if err != nil {
		return nil, err
	}
	tasks, err := s.ListFileSyncTasks()
	if err != nil {
		return nil, err
	}
	backup := &ConfigurationBackup{Version: 1, SourceOS: runtime.GOOS, Servers: make([]BackupServer, 0, len(servers)), Groups: groups, Tasks: tasks, DatabaseProfiles: []DatabaseProfile{}}
	for _, server := range servers {
		cfg := server.Connection
		backup.Servers = append(backup.Servers, BackupServer{
			ID: server.ID, Alias: server.Alias, Host: server.Host, Port: server.Port, User: server.User,
			Group: server.Group, ExpiryDate: server.ExpiryDate, DefaultPath: cfg.DefaultPath,
			TimeoutMS: cfg.TimeoutMS, HeartbeatMS: cfg.HeartbeatMS, JumpIDs: cfg.JumpIDs,
		})
	}
	profiles, err := s.ListSavedDatabaseProfiles()
	if err != nil {
		return nil, err
	}
	backup.DatabaseProfiles = append(backup.DatabaseProfiles, profiles...)
	if passwords != nil {
		if err := s.collectPasswords(backup, passwords); err != nil {
			return nil, err
		}
	}
	for i := range backup.DatabaseProfiles {
		backup.DatabaseProfiles[i].HasPassword = false
	}
	for i := range backup.Tasks {
		backup.Tasks[i].LastRun, backup.Tasks[i].LastResult = "", ""
	}
	return backup, nil
}

// ImportConfigurationBackup merges compatible profiles and remaps server references.
func (s *Service) ImportConfigurationBackup(backup ConfigurationBackup) (*ConfigurationImport, error) {
	return s.ImportConfigurationSections(backup, ConfigurationSections{Servers: true, Groups: true, Tasks: true}, false)
}

// ReplaceConfigurationBackup replaces server profiles, groups and sync tasks.
func (s *Service) ReplaceConfigurationBackup(backup ConfigurationBackup) (*ConfigurationImport, error) {
	return s.ImportConfigurationSections(backup, ConfigurationSections{Servers: true, Groups: true, Tasks: true}, true)
}

func (s *Service) ImportConfigurationSections(backup ConfigurationBackup, sections ConfigurationSections, replace bool) (*ConfigurationImport, error) {
	return s.importConfigurationSections(backup, sections, replace, backupPasswords{})
}
func (s *Service) importConfigurationSections(backup ConfigurationBackup, sections ConfigurationSections, replace bool, passwords backupPasswords) (*ConfigurationImport, error) {
	if backup.Version != 1 {
		return nil, fmt.Errorf("不支持此配置备份版本")
	}
	if replace && (sections.Servers && backup.Servers == nil || sections.Groups && backup.Groups == nil || sections.Tasks && backup.Tasks == nil) {
		return nil, fmt.Errorf("无效的配置备份文件")
	}
	s.fileSync.mu.Lock()
	defer s.fileSync.mu.Unlock()
	s.databaseProfileMu.Lock()
	defer s.databaseProfileMu.Unlock()

	replaceServers := replace && sections.Servers
	replaceTasks := replace && sections.Tasks
	if (replaceServers || replaceTasks) && s.fileSync.cancel != nil {
		return nil, fmt.Errorf("请等待文件同步结束后再替换本机配置")
	}
	existing, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	aliases := make(map[string]model.Server, len(existing))
	proxyCredentials := make(map[string]bool)
	for _, server := range existing {
		aliases[server.Alias] = server
		if replaceServers && server.Connection.ProxyAuth {
			proxyCredentials[server.ID] = true
		}
	}
	tasks := []filesync.Task{}
	if sections.Tasks && !replaceTasks || replaceServers && !sections.Tasks {
		tasks, err = s.ListFileSyncTasks()
		if err != nil {
			return nil, err
		}
	}
	existingGroups := make(map[string]bool)
	if sections.Servers && !sections.Groups {
		groups, err := s.servers.ListGroups()
		if err != nil {
			return nil, err
		}
		for _, name := range groups {
			existingGroups[name] = true
		}
		for _, server := range existing {
			existingGroups[server.Group] = true
		}
	}
	result := &ConfigurationImport{ServerIDs: make(map[string]string, len(backup.Servers))}
	seen := make(map[string]bool, len(backup.Servers))
	var servers []model.Server
	var pending []BackupServer
	importedAliases := make(map[string]bool)
	for _, input := range backup.Servers {
		input.Alias, input.Host, input.User = strings.TrimSpace(input.Alias), strings.TrimSpace(input.Host), strings.TrimSpace(input.User)
		current, matchedAlias := aliases[input.Alias]
		matches := matchedAlias && current.Host == input.Host && current.Port == input.Port && current.User == input.User
		if !sections.Servers {
			if matches && input.ID != "" {
				result.ServerIDs[input.ID] = current.ID
			}
			continue
		}
		if input.ID == "" || seen[input.ID] || input.Alias == "" || input.Host == "" || input.User == "" ||
			input.Port < 1 || input.Port > 65535 || !validInterval(input.TimeoutMS) ||
			input.HeartbeatMS != nil && !validInterval(*input.HeartbeatMS) || validateExpiryDate(&input.ExpiryDate) != nil {
			return nil, fmt.Errorf("备份包含无效的服务器配置")
		}
		seen[input.ID] = true
		if matchedAlias && !replaceServers {
			if matches {
				result.ServerIDs[input.ID] = current.ID
			}
			result.Skipped++
			continue
		}
		if replaceServers && importedAliases[input.Alias] {
			return nil, fmt.Errorf("备份包含重复的服务器别名")
		}
		importedAliases[input.Alias] = true
		group := strings.TrimSpace(input.Group)
		if !sections.Groups {
			if matches {
				group = current.Group
			} else if !existingGroups[group] {
				group = ""
			}
		}
		id := uuid.NewString()
		if replaceServers && matches {
			id = current.ID
		}
		server := model.Server{
			ID: id, Alias: input.Alias, Host: input.Host, Port: input.Port, User: input.User,
			Group: group, ExpiryDate: input.ExpiryDate,
			PasswordAuthState: "unknown", LastCheckStatus: "unknown",
			Connection: model.ConnectionSettings{TimeoutMS: input.TimeoutMS, HeartbeatMS: input.HeartbeatMS, DefaultPath: input.DefaultPath},
		}
		aliases[server.Alias] = server
		result.ServerIDs[input.ID] = server.ID
		servers = append(servers, server)
		pending = append(pending, input)
	}
	if replaceServers && !sections.Tasks {
		retained := make(map[string]bool, len(servers))
		for _, server := range servers {
			retained[server.ID] = true
		}
		for _, task := range tasks {
			for _, endpoint := range []filesync.Endpoint{task.Left, task.Right} {
				if endpoint.ServerID != "" && !retained[endpoint.ServerID] {
					return nil, fmt.Errorf("现有同步任务引用了将被移除的服务器。请勾选同步任务，或改用合并导入。")
				}
			}
		}
	}
	for i, input := range pending {
		route := map[string]bool{servers[i].ID: true}
		for _, oldID := range input.JumpIDs {
			newID := result.ServerIDs[oldID]
			if newID == "" || route[newID] {
				return nil, fmt.Errorf("备份包含无法匹配的跳板机")
			}
			route[newID] = true
			servers[i].Connection.JumpIDs = append(servers[i].Connection.JumpIDs, newID)
		}
	}
	// Version 1 backups may predate the OS field. Their local paths have unknown provenance.
	crossPlatform := backup.SourceOS != runtime.GOOS
	if !sections.Tasks {
		backup.Tasks = nil
	}
	for _, task := range backup.Tasks {
		if !importSyncEndpoint(&task.Left, result.ServerIDs, crossPlatform) || !importSyncEndpoint(&task.Right, result.ServerIDs, crossPlatform) {
			if replaceTasks {
				return nil, fmt.Errorf("备份包含无法匹配服务器的同步任务")
			}
			result.Skipped++
			continue
		}
		if err := filesync.ValidateImportedTask(task); err != nil {
			return nil, err
		}
		task.ID, task.LastRun, task.LastResult = "", "", ""
		if slices.ContainsFunc(tasks, func(existing filesync.Task) bool {
			existing.ID, existing.LastRun, existing.LastResult = "", "", ""
			return existing == task
		}) {
			result.Skipped++
			continue
		}
		task.ID = uuid.NewString()
		tasks = append(tasks, task)
		result.Tasks++
		if task.Left.NeedsLocalPath || task.Right.NeedsLocalPath {
			result.TasksNeedingLocalPath++
		}
	}
	payload, err := json.Marshal(tasks)
	if err != nil {
		return nil, err
	}
	var groups []string
	if sections.Groups {
		for _, group := range backup.Groups {
			if name := strings.TrimSpace(group); name != "" {
				groups = append(groups, name)
			}
		}
	} else if replaceServers {
		// Older profiles can be the only records carrying their group names.
		for name := range existingGroups {
			if name != "" {
				groups = append(groups, name)
			}
		}
	}
	var databaseProfiles []store.DatabaseProfileRecord
	var removedProfiles []DatabaseProfile
	if sections.Servers {
		databaseProfiles, removedProfiles, err = s.prepareDatabaseProfileImport(existing, servers, backup.DatabaseProfiles, result.ServerIDs, replaceServers, passwords.Databases)
		if err != nil {
			return nil, err
		}
	}
	sealed := map[string][]byte{}
	if sections.Servers {
		for oldID, password := range passwords.Servers {
			id := result.ServerIDs[oldID]
			if id == "" {
				continue
			}
			if !replaceServers {
				_, err := s.vault.Retrieve(id)
				if err == nil {
					continue
				}
				var missing *vault.ErrNotFound
				if !errors.As(err, &missing) {
					return nil, err
				}
			}
			sealed[id] = s.credentials.SealServerPassword(id, password)
		}
		result.Passwords = len(sealed)
		if len(passwords.Databases) > 0 {
			for _, record := range databaseProfiles {
				if len(record.EncryptedPassword) > 0 {
					result.Passwords++
				}
			}
		}
	}
	deletedIDs, err := s.db.ImportConfigurationSections(groups, servers, syncTasksKey, string(payload), syncComparisonPrefix, store.ConfigurationImportOptions{
		WriteTasks: sections.Tasks, ReplaceServers: replaceServers, ReplaceGroups: replace && sections.Groups, ReplaceTasks: replaceTasks,
		DatabaseProfiles: databaseProfiles, ServerPasswords: sealed, CredentialPath: filepath.Join(s.dataDir, "credentials.db"),
	})
	if err != nil {
		return nil, err
	}
	for _, profile := range removedProfiles {
		s.closeDatabaseProfileSessions(profile.ServerID, profile.ID)
	}
	if replaceServers || replaceTasks {
		s.fileSync.preview = nil
		for _, id := range deletedIDs {
			if sealed[id] == nil {
				if err := s.vault.Delete(id); err != nil {
					result.CredentialCleanupFailures++
				}
			}
			if proxyCredentials[id] {
				if err := s.vault.Delete(proxyCredentialKey(id)); err != nil {
					result.CredentialCleanupFailures++
				}
			}
		}
	}
	result.Servers = len(servers)
	return result, nil
}

func importSyncEndpoint(endpoint *filesync.Endpoint, serverIDs map[string]string, crossPlatform bool) bool {
	if endpoint.ServerID == "" {
		endpoint.NeedsLocalPath = endpoint.NeedsLocalPath || crossPlatform || !filepath.IsAbs(endpoint.Path)
		return true
	}
	endpoint.NeedsLocalPath = false
	endpoint.ServerID = serverIDs[endpoint.ServerID]
	return endpoint.ServerID != ""
}
