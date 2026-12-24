package aimodel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const outputLimit = 1024
const agentOutputLimit = 4096

var errTimeout = errors.New("模型请求超时")

func FallbackReason(err error) string {
	switch {
	case errors.Is(err, errTimeout):
		return "timeout"
	case errors.Is(err, errLimit):
		return "rate_limit"
	case errors.Is(err, ErrEmptyResponse):
		return "empty_response"
	}
	return ""
}

// Use the destination, never a provider label, to establish locality.
func (c Config) Local() bool {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func (c Config) httpClient() http.Client {
	// Never forward model credentials across redirects.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.Local() {
		client.Transport = localTransport
	}
	return client
}

var localTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	dialer := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: requireLoopback}
	transport.DialContext = dialer.DialContext
	return transport
}()

// The dialer calls Control with the resolved address before connecting.
func requireLoopback(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("本机模型地址必须连接至环回接口")
	}
	return nil
}

type Meter func(inputBound, outputBound int64) (func(Usage) error, error)

// Keep capability probes inexpensive while giving Agent turns enough room
// for structured conclusions and tool arguments.
func (c Config) outputTokenLimit() int {
	if c.maxOutput > 0 {
		return c.maxOutput
	}
	return outputLimit
}

type Usage struct {
	Input, Output      int64
	Measured, Rejected bool
}

func rejected() response { return response{usage: Usage{Rejected: true}} }

type counts struct {
	Prompt     *int64 `json:"prompt_tokens"`
	Completion *int64 `json:"completion_tokens"`
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  int64  `json:"cache_read_input_tokens"`
	CacheWrite int64  `json:"cache_creation_input_tokens"`
}

const maxReportedTokens = 100_000_000

func validTokenCount(count int64) bool { return count >= 0 && count <= maxReportedTokens }

func (u *Usage) record(f frame, provider string, anthropicStart counts) {
	in, out := f.Usage.Prompt, f.Usage.Completion
	switch provider {
	case "ollama":
		if !f.Done {
			return
		}
		in, out = f.Prompt, f.Eval
	case "anthropic":
		if f.Type != "message_delta" {
			return
		}
		c := anthropicStart
		if c.Input == nil || !validTokenCount(*c.Input) || !validTokenCount(c.CacheRead) || !validTokenCount(c.CacheWrite) {
			return
		}
		input := *c.Input + c.CacheRead + c.CacheWrite
		in, out = &input, f.Usage.Output
	}
	// Some compatible endpoints send all-zero placeholder usage.
	if in != nil && out != nil && validTokenCount(*in) && validTokenCount(*out) && (*in > 0 || *out > 0) {
		*u = Usage{Input: *in, Output: *out, Measured: true}
	}
}

// Complete never dispatches tools. A retry can only replay the immutable text.
func Complete(ctx context.Context, c Config, key, prompt string, meter Meter) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	if meter == nil {
		return "", errors.New("缺少模型预算策略")
	}
	out, err := request(ctx, c, key, []object{{"role": "user", "content": prompt}}, false, meter)
	if err != nil {
		return "", err
	}
	if out.name != "" || out.id != "" || out.args != "" || strings.TrimSpace(out.text) == "" {
		return "", errStream
	}
	return out.text, nil
}
