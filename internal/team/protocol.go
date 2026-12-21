// Package team implements project-scoped sharing over a self-hosted HTTPS service.
package team

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const apiPath = "/termferry/team/v1"
const maxRequest = 24 << 10
const proofWindow = 90 * time.Second

const (
	View = 1 << iota
	Operate
	Approve
	Audit
	AllPermissions = View | Operate | Approve | Audit
)

type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Separation  bool   `json:"separation"`
	Version     int64  `json:"version"`
	Permissions int    `json:"permissions"`
}

type Member struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Permissions int    `json:"permissions"`
	Version     int64  `json:"version"`
}

type Knowledge struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Stopped  bool   `json:"stopped"`
}

type Proposal struct {
	ID        string `json:"id"`
	Target    string `json:"target"`
	Revision  int64  `json:"revision"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	Requester string `json:"requester"`
	Approver  string `json:"approver"`
	Status    string `json:"status"`
	Expires   int64  `json:"expires"`

	requesterVersion int64
	approverVersion  int64
	policyVersion    int64
}

type AuditEvent struct {
	ID       int64  `json:"id"`
	Actor    string `json:"actor"`
	Action   string `json:"action"`
	Target   string `json:"target"`
	Proposal string `json:"proposal"`
	Revision int64  `json:"revision"`
	Result   string `json:"result"`
	Time     int64  `json:"time"`
}

type Request struct {
	Action     string `json:"action"`
	Project    string `json:"project,omitempty"`
	Target     string `json:"target,omitempty"`
	Proposal   string `json:"proposal,omitempty"`
	Revision   int64  `json:"revision,omitempty"`
	Name       string `json:"name,omitempty"`
	Title      string `json:"title,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Member     Member `json:"member"`
	Separation bool   `json:"separation,omitempty"`
	Actor      string `json:"actor,omitempty"` // Audit filter only. Authentication uses the signed proof.
	Before     int64  `json:"before,omitempty"`
}

type Response struct {
	Code      string       `json:"code,omitempty"`
	ID        string       `json:"id,omitempty"`
	Owner     bool         `json:"owner"`
	Projects  []Project    `json:"projects,omitempty"`
	Members   []Member     `json:"members,omitempty"`
	Knowledge []Knowledge  `json:"knowledge,omitempty"`
	Proposals []Proposal   `json:"proposals,omitempty"`
	Audit     []AuditEvent `json:"audit,omitempty"`
}

func Identity(key ed25519.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
}

func ValidIdentity(id string) bool {
	_, ok := publicKey(id)
	return ok
}

func publicKey(id string) (ed25519.PublicKey, bool) {
	key, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return ed25519.PublicKey(key), err == nil && len(key) == ed25519.PublicKeySize && base64.RawURLEncoding.EncodeToString(key) == id
}

func proof(host, issued, nonce string, body []byte) []byte {
	return append([]byte("TermFerryTeam/v1\n"+strings.ToLower(host)+"\n"+issued+"\n"+nonce+"\n"), body...)
}

func Endpoint(value string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("请输入 HTTPS 服务地址，不含路径、登录信息或查询参数")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

var httpClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func Call(ctx context.Context, endpoint string, key ed25519.PrivateKey, input Request) (Response, error) {
	return call(ctx, httpClient, endpoint, key, input)
}

func call(ctx context.Context, client *http.Client, endpoint string, key ed25519.PrivateKey, input Request) (Response, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+apiPath, bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	signRequest(req, key, time.Now(), rand.Text(), body)
	resp, err := client.Do(req)
	if err != nil {
		return Response{}, fmt.Errorf("团队服务连接失败: %w", err)
	}
	defer resp.Body.Close()
	var result Response
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return Response{}, fmt.Errorf("团队服务响应无效 (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return Response{}, requestError(result.Code)
	}
	return result, nil
}

func signRequest(req *http.Request, key ed25519.PrivateKey, now time.Time, nonce string, body []byte) {
	issued := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Team-Identity", Identity(key))
	req.Header.Set("X-Team-Issued", issued)
	req.Header.Set("X-Team-Nonce", nonce)
	req.Header.Set("X-Team-Signature", base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, proof(req.Host, issued, nonce, body))))
}

func requestError(code string) error {
	switch code {
	case "identity":
		return errors.New("团队身份验证失败")
	case "forbidden":
		return errors.New("当前团队身份没有此项目操作权限")
	case "conflict":
		return errors.New("团队版本冲突，请刷新并重新预览")
	case "self_approval":
		return errors.New("申请人不能审批自己的变更")
	case "invalid_approval":
		return errors.New("审批已撤销、过期或失效，请重新申请")
	case "invalid":
		return errors.New("团队请求参数无效")
	default:
		return errors.New("团队服务暂时无法处理请求")
	}
}
