package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"termferry/internal/filesync"
	"termferry/internal/model"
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
	Version int             `json:"version"`
	Servers []BackupServer  `json:"servers"`
	Groups  []string        `json:"groups"`
	Tasks   []filesync.Task `json:"tasks"`
}

// ConfigurationImport maps imported server IDs and reports the merge.
type ConfigurationImport struct {
	ServerIDs map[string]string `json:"serverIds"`
	Servers   int               `json:"servers"`
	Tasks     int               `json:"tasks"`
	Skipped   int               `json:"skipped"`
}

func (s *Service) ConfigurationBackup() (*ConfigurationBackup, error) {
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
	backup := &ConfigurationBackup{Version: 1, Servers: make([]BackupServer, 0, len(servers)), Groups: groups, Tasks: tasks}
	for _, server := range servers {
		cfg := server.Connection
		backup.Servers = append(backup.Servers, BackupServer{
			ID: server.ID, Alias: server.Alias, Host: server.Host, Port: server.Port, User: server.User,
			Group: server.Group, ExpiryDate: server.ExpiryDate, DefaultPath: cfg.DefaultPath,
			TimeoutMS: cfg.TimeoutMS, HeartbeatMS: cfg.HeartbeatMS, JumpIDs: cfg.JumpIDs,
		})
	}
	for i := range backup.Tasks {
		backup.Tasks[i].LastRun, backup.Tasks[i].LastResult = "", ""
	}
	return backup, nil
}

// ImportConfigurationBackup merges compatible profiles and remaps server references.
func (s *Service) ImportConfigurationBackup(backup ConfigurationBackup) (*ConfigurationImport, error) {
	if backup.Version != 1 {
		return nil, fmt.Errorf("不支持此配置备份版本")
	}
	s.fileSync.mu.Lock()
	defer s.fileSync.mu.Unlock()

	existing, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	aliases := make(map[string]model.Server, len(existing))
	for _, server := range existing {
		aliases[server.Alias] = server
	}
	result := &ConfigurationImport{ServerIDs: make(map[string]string, len(backup.Servers))}
	seen := make(map[string]bool, len(backup.Servers))
	var servers []model.Server
	var pending []BackupServer
	for _, input := range backup.Servers {
		input.Alias, input.Host, input.User = strings.TrimSpace(input.Alias), strings.TrimSpace(input.Host), strings.TrimSpace(input.User)
		if input.ID == "" || seen[input.ID] || input.Alias == "" || input.Host == "" || input.User == "" ||
			input.Port < 1 || input.Port > 65535 || !validInterval(input.TimeoutMS) ||
			input.HeartbeatMS != nil && !validInterval(*input.HeartbeatMS) || validateExpiryDate(&input.ExpiryDate) != nil {
			return nil, fmt.Errorf("备份包含无效的服务器配置")
		}
		seen[input.ID] = true
		if current, ok := aliases[input.Alias]; ok {
			if current.Host == input.Host && current.Port == input.Port && current.User == input.User {
				result.ServerIDs[input.ID] = current.ID
			}
			result.Skipped++
			continue
		}
		server := model.Server{
			ID: uuid.NewString(), Alias: input.Alias, Host: input.Host, Port: input.Port, User: input.User,
			Group: strings.TrimSpace(input.Group), ExpiryDate: input.ExpiryDate,
			PasswordAuthState: "unknown", LastCheckStatus: "unknown",
			Connection: model.ConnectionSettings{TimeoutMS: input.TimeoutMS, HeartbeatMS: input.HeartbeatMS, DefaultPath: input.DefaultPath},
		}
		aliases[server.Alias] = server
		result.ServerIDs[input.ID] = server.ID
		servers = append(servers, server)
		pending = append(pending, input)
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
	tasks, err := s.ListFileSyncTasks()
	if err != nil {
		return nil, err
	}
	for _, task := range backup.Tasks {
		if !importSyncEndpoint(&task.Left, result.ServerIDs) || !importSyncEndpoint(&task.Right, result.ServerIDs) {
			result.Skipped++
			continue
		}
		if err := filesync.Validate(task); err != nil {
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
	}
	payload, err := json.Marshal(tasks)
	if err != nil {
		return nil, err
	}
	var groups []string
	for _, group := range backup.Groups {
		if name := strings.TrimSpace(group); name != "" {
			groups = append(groups, name)
		}
	}
	if err = s.db.ImportConfiguration(groups, servers, syncTasksKey, string(payload)); err != nil {
		return nil, err
	}
	result.Servers = len(servers)
	return result, nil
}

func importSyncEndpoint(endpoint *filesync.Endpoint, serverIDs map[string]string) bool {
	if endpoint.ServerID == "" {
		return true
	}
	endpoint.ServerID = serverIDs[endpoint.ServerID]
	return endpoint.ServerID != ""
}
