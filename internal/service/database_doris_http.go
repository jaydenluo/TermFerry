package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func parseDorisOrigin(raw string) (*url.URL, error) {
	origin, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || origin.Scheme != "http" && origin.Scheme != "https" || origin.User != nil ||
		!validDatabaseHost(origin.Hostname()) || origin.Path != "" && origin.Path != "/" ||
		origin.RawPath != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return nil, fmt.Errorf("Doris HTTP 地址须为 http(s)://主机:端口")
	}
	port := origin.Port()
	if port == "" {
		port = "80"
		if origin.Scheme == "https" {
			port = "443"
		}
	}
	number, err := strconv.Atoi(port)
	if err != nil || number <= 0 || number > 65535 {
		return nil, fmt.Errorf("Doris HTTP 端口无效")
	}
	origin.Host = net.JoinHostPort(strings.ToLower(origin.Hostname()), strconv.Itoa(number))
	origin.Path = ""
	return origin, nil
}

func normalizeDorisHTTPProfile(profile *DatabaseProfile) error {
	profile.DorisHTTPURL = strings.TrimSpace(profile.DorisHTTPURL)
	if profile.DorisHTTPURL == "" {
		if strings.TrimSpace(profile.DorisBackendURLs) != "" {
			return fmt.Errorf("请先填写 Doris FE HTTP 地址")
		}
		profile.DorisBackendURLs = ""
		return nil
	}
	front, err := parseDorisOrigin(profile.DorisHTTPURL)
	if err != nil {
		return err
	}
	profile.DorisHTTPURL = front.String()
	rawBackends := strings.FieldsFunc(profile.DorisBackendURLs, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' })
	var backends []string
	seen := map[string]bool{}
	for _, raw := range rawBackends {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		backend, err := parseDorisOrigin(raw)
		if err != nil || backend.Scheme != front.Scheme {
			return fmt.Errorf("Doris BE 地址无效或协议与 FE 不一致")
		}
		if value := backend.String(); !seen[value] {
			backends = append(backends, value)
			seen[value] = true
		}
	}
	profile.DorisBackendURLs = strings.Join(backends, "\n")
	return nil
}

type dorisHTTPClient struct {
	client   *http.Client
	front    *url.URL
	backends map[string]bool
	target   databaseBackupTarget
}

func newDorisHTTPClient(target databaseBackupTarget) (*dorisHTTPClient, error) {
	front, err := parseDorisOrigin(target.profile.DorisHTTPURL)
	if err != nil {
		return nil, fmt.Errorf("请配置 Doris FE HTTP 地址")
	}
	backends := map[string]bool{}
	for _, raw := range strings.Fields(target.profile.DorisBackendURLs) {
		backend, err := parseDorisOrigin(raw)
		if err != nil || backend.Scheme != front.Scheme {
			return nil, fmt.Errorf("Doris BE 地址无效或协议与 FE 不一致")
		}
		backends[backend.String()] = true
	}
	roots, err := databaseRootCAs(target.profile.TLSRootCA)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialCtx, cancel := databaseRequestContext(ctx, target.lifetime)
			defer cancel()
			remote, err := target.workspace.dialDatabase(dialCtx, "tcp", address)
			if err != nil {
				return nil, fmt.Errorf("无法经 SSH 访问 %s: %w", address, err)
			}
			return newDatabaseTunnel(target.lifetime, remote, network, address), nil
		},
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		Proxy:                 nil,
		DisableKeepAlives:     true,
		ExpectContinueTimeout: 15 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
	}
	return &dorisHTTPClient{
		client: &http.Client{
			Transport:     transport,
			Timeout:       2 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		front: front, backends: backends, target: target,
	}, nil
}

func (client *dorisHTTPClient) endpoint(parts ...string) *url.URL {
	target := *client.front
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = url.PathEscape(part)
	}
	target.Path = "/" + strings.Join(parts, "/")
	target.RawPath = "/" + strings.Join(escaped, "/")
	return &target
}

func (client *dorisHTTPClient) request(ctx context.Context, method string, target *url.URL, data []byte, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.SetBasicAuth(client.target.profile.Username, client.target.password)
	return client.client.Do(req)
}

func (client *dorisHTTPClient) redirect(response *http.Response, expected *url.URL) (*url.URL, error) {
	to, err := response.Location()
	if err != nil || response.StatusCode != http.StatusTemporaryRedirect && response.StatusCode != http.StatusPermanentRedirect ||
		to.Fragment != "" || to.RawQuery != expected.RawQuery || to.EscapedPath() != expected.EscapedPath() {
		return nil, fmt.Errorf("Doris FE 返回了不受支持的导入重定向（HTTP %d）", response.StatusCode)
	}
	origin, err := parseDorisOrigin(to.Scheme + "://" + to.Host)
	if err != nil || origin.Scheme != client.front.Scheme || !client.backends[origin.String()] {
		return nil, fmt.Errorf("Doris FE 重定向至未经确认的导入节点")
	}
	// Doris 3.0 echoes credentials in Location. Accept only the credentials
	// already sent to the FE, and use the configured Basic Auth separately.
	if to.User != nil {
		password, _ := to.User.Password()
		if to.User.Username() != client.target.profile.Username || password != client.target.password {
			return nil, fmt.Errorf("Doris FE 重定向凭据与连接不一致")
		}
		to.User = nil
	}
	to.ForceQuery = expected.ForceQuery
	to.Host = origin.Host
	return to, nil
}

func decodeDorisHTTP(response *http.Response, result any) error {
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Doris HTTP 返回 %d", response.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil {
		return err
	}
	if len(content) > 1<<20 || json.Unmarshal(content, result) != nil {
		return fmt.Errorf("无法解析 Doris HTTP 回执")
	}
	return nil
}

func (client *dorisHTTPClient) loadState(ctx context.Context, database, label string) (string, error) {
	target := client.endpoint("api", database, "get_load_state")
	target.RawQuery = url.Values{"label": {label}}.Encode()
	response, err := client.request(ctx, http.MethodGet, target, nil, nil)
	if err != nil {
		return "UNKNOWN", fmt.Errorf("Doris FE 状态查询失败: %w", err)
	}
	var reply struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	}
	if err := decodeDorisHTTP(response, &reply); err != nil {
		return "UNKNOWN", err
	}
	if reply.Code != 0 {
		return "UNKNOWN", fmt.Errorf("Doris FE 未返回有效的导入状态")
	}
	state := strings.ToUpper(reply.Data)
	switch state {
	case "UNKNOWN", "PREPARE", "PRECOMMITTED", "COMMITTED", "VISIBLE", "ABORTED":
		return state, nil
	default:
		return "UNKNOWN", fmt.Errorf("Doris FE 返回未知事务状态")
	}
}
