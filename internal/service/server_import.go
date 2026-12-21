package service

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"termferry/internal/model"
)

type ServerImportMatch struct {
	ID          string `json:"id"`
	Alias       string `json:"alias"`
	User        string `json:"user"`
	Group       string `json:"group"`
	HasPassword bool   `json:"hasPassword"`
}

type ServerImportRow struct {
	Line          int                 `json:"line"`
	Host          string              `json:"host"`
	Port          int                 `json:"port"`
	User          string              `json:"user"`
	Alias         string              `json:"alias"`
	Group         string              `json:"group"`
	HasPassword   bool                `json:"hasPassword"`
	AliasProvided bool                `json:"aliasProvided"`
	GroupProvided bool                `json:"groupProvided"`
	Matches       []ServerImportMatch `json:"matches"`
	PreviousLine  int                 `json:"previousLine"`
	Error         string              `json:"error"`
}

type ServerImportDecision struct {
	Line     int    `json:"line"`
	Action   string `json:"action"`
	TargetID string `json:"targetId"`
}

type ServerTextImportInput struct {
	Text             string                 `json:"text"`
	DefaultGroup     string                 `json:"defaultGroup"`
	RememberPassword bool                   `json:"rememberPassword"`
	Decisions        []ServerImportDecision `json:"decisions"`
}

type ServerTextImportResult struct {
	Added       int      `json:"added"`
	Overwritten int      `json:"overwritten"`
	Skipped     int      `json:"skipped"`
	Failed      int      `json:"failed"`
	Errors      []string `json:"errors"`
}

type serverImportEntry struct {
	ServerImportRow
	password string
}

var importField = regexp.MustCompile(`^[A-Za-z][A-Za-z_-]*[ \t]*=`)
var nextImportField = regexp.MustCompile(`[ \t]+[A-Za-z][A-Za-z_-]*[ \t]*=`)

func importKeyValues(line string) (map[string]string, error) {
	fields := make(map[string]string)
	for line != "" {
		token := importField.FindString(line)
		if token == "" {
			return nil, errors.New("请输入有效的键值对")
		}
		key := strings.ToLower(strings.TrimSpace(strings.SplitN(token, "=", 2)[0]))
		switch key {
		case "ip", "address", "hostname":
			key = "host"
		case "username", "login":
			key = "user"
		case "title", "name":
			key = "alias"
		case "pass", "pwd":
			key = "password"
		}
		switch key {
		case "host", "port", "user", "password", "alias", "group":
		default:
			return nil, errors.New("存在无法识别的字段")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("存在重复字段")
		}
		line = line[len(token):]
		if next := nextImportField.FindStringIndex(line); next != nil && next[0] == 0 {
			fields[key] = ""
			line = strings.TrimSpace(line)
			continue
		}
		line = strings.TrimSpace(line)
		var value string
		if len(line) > 0 && (line[0] == '"' || line[0] == '\'') {
			quote := line[0]
			var quoted strings.Builder
			end := 1
			for end < len(line) && line[end] != quote {
				if line[end] == '\\' && end+1 < len(line) && (line[end+1] == quote || line[end+1] == '\\') {
					end++
				}
				quoted.WriteByte(line[end])
				end++
			}
			if end == len(line) {
				return nil, errors.New("引号未闭合")
			}
			value = quoted.String()
			line = strings.TrimSpace(line[end+1:])
			if line == "\\" {
				line = ""
			}
		} else {
			if next := nextImportField.FindStringIndex(line); next != nil {
				value = strings.TrimSpace(line[:next[0]])
				line = strings.TrimSpace(line[next[0]:])
			} else {
				value = strings.TrimSpace(line)
				if key == "alias" {
					value = strings.TrimSuffix(value, "\\")
				}
				line = ""
			}
		}
		fields[key] = value
	}
	return fields, nil
}

func serverImportFields(line string) (map[string]string, error) {
	if importField.MatchString(line) {
		return importKeyValues(line)
	}
	reader := csv.NewReader(strings.NewReader(line))
	reader.TrimLeadingSpace = true
	columns, err := reader.Read()
	if err != nil || len(columns) < 3 || len(columns) > 6 {
		return nil, errors.New("格式不正确，请使用键值对或 CSV")
	}
	keys := []string{"host", "port", "user", "password", "alias", "group"}
	fields := make(map[string]string)
	for index, column := range columns {
		fields[keys[index]] = strings.TrimSpace(column)
	}
	return fields, nil
}

func parseServerImport(text, defaultGroup string) []serverImportEntry {
	entries := []serverImportEntry{}
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entry := serverImportEntry{ServerImportRow: ServerImportRow{Line: index + 1, Port: 22, Matches: []ServerImportMatch{}}}
		fields, err := serverImportFields(line)
		if err != nil {
			entry.Error = err.Error()
			entries = append(entries, entry)
			continue
		}
		entry.Host = strings.TrimSpace(fields["host"])
		entry.User = strings.TrimSpace(fields["user"])
		entry.Alias = strings.TrimSpace(fields["alias"])
		entry.Group = strings.TrimSpace(fields["group"])
		entry.password = fields["password"]
		entry.HasPassword = entry.password != ""
		entry.AliasProvided = entry.Alias != ""
		entry.GroupProvided = entry.Group != "" || strings.TrimSpace(defaultGroup) != ""
		if entry.Group == "" {
			entry.Group = strings.TrimSpace(defaultGroup)
		}
		if port := strings.TrimSpace(fields["port"]); port != "" {
			entry.Port, err = strconv.Atoi(port)
		}
		switch {
		case err != nil || entry.Port < 1 || entry.Port > 65535:
			entry.Error = "端口应在 1 到 65535 之间"
		case entry.Host == "" || entry.User == "":
			entry.Error = "地址和用户名不能为空"
		case strings.ContainsAny(entry.Host, " /\t\r\n"):
			entry.Error = "服务器地址格式不正确"
		}
		if entry.Alias == "" {
			entry.Alias = fmt.Sprintf("%s-%d", entry.Host, entry.Port)
		}
		entries = append(entries, entry)
	}
	return entries
}

func importEndpoint(host string, port int) string {
	host = strings.TrimSpace(host)
	if address, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil {
		host = address.Unmap().String()
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func (s *Service) PreviewServerImport(text, defaultGroup string) ([]ServerImportRow, error) {
	servers, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	byEndpoint := make(map[string][]model.Server)
	for _, server := range servers {
		endpoint := importEndpoint(server.Host, server.Port)
		byEndpoint[endpoint] = append(byEndpoint[endpoint], server)
	}
	matches := make(map[string][]ServerImportMatch)
	seen := make(map[string]int)
	rows := []ServerImportRow{}
	for _, entry := range parseServerImport(text, defaultGroup) {
		if entry.Error == "" {
			endpoint := importEndpoint(entry.Host, entry.Port)
			if existing := byEndpoint[endpoint]; len(existing) > 0 {
				if _, cached := matches[endpoint]; !cached {
					for _, server := range existing {
						matches[endpoint] = append(matches[endpoint], ServerImportMatch{
							ID: server.ID, Alias: server.Alias, User: server.User,
							Group: server.Group, HasPassword: s.HasPassword(server.ID),
						})
					}
				}
				entry.Matches = matches[endpoint]
			}
			entry.PreviousLine = seen[endpoint]
			if entry.PreviousLine == 0 {
				seen[endpoint] = entry.Line
			}
		}
		rows = append(rows, entry.ServerImportRow)
	}
	return rows, nil
}

func (s *Service) ImportServerText(input ServerTextImportInput) (*ServerTextImportResult, error) {
	// Serialize with server creation, update and deletion so the endpoint is
	// checked against the current record before applying each decision.
	s.userMu.Lock()
	defer s.userMu.Unlock()

	result := &ServerTextImportResult{Errors: []string{}}
	fail := func(line int, err error) {
		result.Failed++
		result.Errors = append(result.Errors, fmt.Sprintf("第 %d 行: %v", line, err))
	}
	decisions := make(map[int]ServerImportDecision)
	for _, decision := range input.Decisions {
		decisions[decision.Line] = decision
	}
	servers, err := s.servers.List()
	if err != nil {
		return nil, err
	}
	existing := make(map[string][]model.Server)
	for _, server := range servers {
		endpoint := importEndpoint(server.Host, server.Port)
		existing[endpoint] = append(existing[endpoint], server)
	}
	added := make(map[string]string)
	for _, entry := range parseServerImport(input.Text, input.DefaultGroup) {
		if entry.Error != "" {
			fail(entry.Line, errors.New(entry.Error))
			continue
		}
		endpoint := importEndpoint(entry.Host, entry.Port)
		decision := decisions[entry.Line]
		if decision.Action == "skip" {
			result.Skipped++
			continue
		}
		serverInput := ServerInput{
			Host: entry.Host, Port: entry.Port, User: entry.User, Alias: entry.Alias,
			Group: entry.Group, Password: entry.password,
			RememberPassword: entry.HasPassword,
		}
		switch decision.Action {
		case "add":
			if len(existing[endpoint]) > 0 || added[endpoint] != "" {
				fail(entry.Line, errors.New("服务器已存在，请重新预览"))
				continue
			}
			if entry.HasPassword {
				serverInput.Connection = &model.ConnectionSettings{AuthMode: "password"}
			}
			server, err := s.addServer(serverInput)
			if err != nil {
				fail(entry.Line, err)
				continue
			}
			added[endpoint] = server.ID
			result.Added++
		case "overwrite":
			target := decision.TargetID
			if target == "" {
				target = added[endpoint]
			}
			if target == "" {
				fail(entry.Line, errors.New("请选择要覆盖的服务器"))
				continue
			}
			server, err := s.servers.Get(target)
			if err != nil || importEndpoint(server.Host, server.Port) != endpoint {
				fail(entry.Line, errors.New("服务器已变更，请重新预览"))
				continue
			}
			serverInput.ID = server.ID
			serverInput.Note = server.Note
			if !entry.AliasProvided {
				serverInput.Alias = server.Alias
			}
			if !entry.GroupProvided {
				serverInput.Group = server.Group
			}
			// An omitted password leaves existing credentials and authentication mode intact.
			if entry.HasPassword {
				settings := server.Connection
				settings.AuthMode = "password"
				serverInput.Connection = &settings
			}
			if err := s.updateServer(serverInput); err != nil {
				fail(entry.Line, err)
				continue
			}
			result.Overwritten++
		default:
			fail(entry.Line, errors.New("请选择导入方式"))
		}
	}
	s.audit("", "", model.ActionImportServers, model.ResultSuccess,
		fmt.Sprintf("批量导入 %d 台新增 / %d 台覆盖 / %d 台跳过 / %d 台失败", result.Added, result.Overwritten, result.Skipped, result.Failed), "")
	return result, nil
}
