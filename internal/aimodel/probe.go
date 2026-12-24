// Package aimodel implements model inference and isolated capability probes.
package aimodel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Config struct {
	EffortLevels    int `json:"effortLevels,omitempty"` // computed for the desktop picker only
	effort          string
	ID              string `json:"id"`
	Provider        string `json:"provider"`
	BaseURL         string `json:"baseUrl"`
	Model           string `json:"model"`
	HasKey          bool   `json:"hasKey"`
	Tools           bool   `json:"tools"`
	maxOutput       int
	summaryEvidence int
	planOutput      bool
}

func (c Config) Validate() error {
	switch c.Provider {
	case "openai", "anthropic", "deepseek", "qwen", "glm", "minimax", "ollama", "custom":
	default:
		return errors.New("未知模型供应商")
	}
	if err := c.validateEndpoint(); err != nil {
		return err
	}
	if strings.TrimSpace(c.Model) == "" || len(c.Model) > 256 || strings.ContainsAny(c.Model, "\r\n\x00") {
		return errors.New("请输入有效的模型名称")
	}
	if !c.HasKey && c.Provider != "ollama" && c.Provider != "custom" {
		return errors.New("请先设置模型 API Key")
	}
	return nil
}

func (c Config) validateEndpoint() error {
	u, err := url.Parse(c.BaseURL)
	if err != nil || len(c.BaseURL) > 1024 || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.BaseURL, "?#") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return errors.New("请输入不含凭据、查询或片段的 HTTPS 基础地址，仅本机允许 HTTP")
	}
	return nil
}

type object = map[string]any

const toolName = "get_test_code"

var (
	ErrTools  = errors.New("未验证工具往返，仅允许问答")
	errStream = errors.New("模型响应格式错误或流式传输中断")
	errAuth   = errors.New("模型认证失败，请检查 API Key 和访问权限")
	errLimit  = errors.New("模型请求受限，请检查额度或稍后重试")
)

// Probe accepts only one empty-argument tool call. Its result is generated
// after the call, so plain text, echoed prompts and fabricated IDs cannot pass.
func Probe(ctx context.Context, cfg Config, key string, tools bool) error {
	return ProbeWithMeter(ctx, cfg, key, tools, nil)
}

func ProbeWithMeter(ctx context.Context, cfg Config, key string, tools bool, meter Meter) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	prompt := "Reply with OK."
	if tools {
		prompt = "Call get_test_code once with no arguments. Then reply with the exact code returned by that tool."
	}
	messages := []object{{"role": "user", "content": prompt}}
	result, err := request(ctx, cfg, key, messages, tools, meter)
	if err != nil {
		return err
	}
	if !tools {
		if strings.TrimSpace(result.text) == "" || result.name != "" {
			return errStream
		}
		return nil
	}
	var args object
	if result.name != toolName || (cfg.Provider != "ollama" && result.id == "") ||
		json.Unmarshal([]byte(result.args), &args) != nil || args == nil || len(args) != 0 {
		return ErrTools
	}
	code := uuid.NewString()[:8]
	assistant := object{"role": "assistant"}
	reply := object{"role": "tool", "content": code}
	switch cfg.Provider {
	case "anthropic":
		assistant["content"] = []object{{"type": "tool_use", "id": result.id, "name": toolName, "input": args}}
		reply = object{"role": "user", "content": []object{{"type": "tool_result", "tool_use_id": result.id, "content": code}}}
	case "ollama":
		assistant["tool_calls"] = []object{{"function": object{"name": toolName, "arguments": args}}}
		reply["tool_name"] = toolName
	default:
		assistant["tool_calls"] = []object{{"type": "function", "id": result.id, "function": object{"name": toolName, "arguments": result.args}}}
		if result.reasoning != "" {
			assistant["reasoning_content"] = result.reasoning
		}
		reply["tool_call_id"] = result.id
	}
	final, err := request(ctx, cfg, key, append(messages, assistant, reply), true, meter)
	if err != nil {
		return err
	}
	if final.name != "" || !strings.Contains(final.text, code) {
		return ErrTools
	}
	return nil
}

func request(ctx context.Context, cfg Config, key string, messages []object, tools bool, meter Meter) (out response, err error) {
	schema := object{"type": "object", "properties": object{}, "additionalProperties": false}
	var tool *toolDefinition
	if tools {
		tool = &toolDefinition{toolName, "Get a random test code.", schema}
	}
	return requestMessages(ctx, cfg, key, messages, "", tool, meter)
}

type toolDefinition struct {
	name, description string
	schema            object
}

func requestMessages(ctx context.Context, cfg Config, key string, messages []object, instructions string, tool *toolDefinition, meter Meter, observe ...func(string)) (out response, err error) {
	payload := object{"model": cfg.Model, "stream": true, "messages": messages}
	if cfg.effort != "" {
		payload["reasoning_effort"] = cfg.effort
	}
	path := "/chat/completions"
	switch cfg.Provider {
	case "anthropic":
		path = "/messages"
		payload["max_tokens"] = 512
	case "ollama":
		path = "/api/chat"
	}
	if instructions != "" {
		if cfg.Provider == "anthropic" {
			payload["system"] = instructions
		} else {
			payload["messages"] = append([]object{{"role": "system", "content": instructions}}, messages...)
		}
	}
	if tool != nil {
		function := object{"name": tool.name, "description": tool.description}
		var definition object
		if cfg.Provider == "anthropic" {
			function["input_schema"] = tool.schema
			definition = function
		} else {
			function["parameters"] = tool.schema
			definition = object{"type": "function", "function": function}
		}
		payload["tools"] = []object{definition}
	}
	if meter != nil {
		limit := cfg.outputTokenLimit()
		switch cfg.Provider {
		case "ollama":
			payload["options"] = object{"num_predict": limit}
			if cfg.planOutput {
				field := object{"type": "string", "minLength": 1}
				payload["options"] = object{"num_predict": limit, "temperature": 0}
				payload["format"] = object{
					"type": "object", "additionalProperties": false,
					"properties": object{
						"answer": field,
						"steps": object{"type": "array", "minItems": 1, "maxItems": 12, "items": object{
							"type": "object", "additionalProperties": false, "required": []string{"action", "risk"},
							"properties": object{"action": field, "risk": field},
						}},
						"remaining": object{"type": "array", "maxItems": 4, "items": field},
					},
					"required": []string{"answer", "steps", "remaining"},
				}
			} else if cfg.summaryEvidence > 0 {
				payload["options"] = object{"num_predict": limit, "temperature": 0, "repeat_penalty": 1.1}
				ids := make([]string, cfg.summaryEvidence)
				for i := range ids {
					ids[i] = fmt.Sprintf("E%d", i+1)
				}
				payload["format"] = object{
					"type": "object", "additionalProperties": false,
					"properties": object{
						"answer":    object{"type": "string", "minLength": 1},
						"evidence":  object{"type": "array", "minItems": 1, "maxItems": len(ids), "items": object{"type": "string", "enum": ids}},
						"remaining": object{"type": "array", "maxItems": 4, "items": object{"type": "string"}},
					},
					"required": []string{"answer", "evidence", "remaining"},
				}
			}
		case "anthropic":
			payload["max_tokens"] = limit
		case "openai":
			payload["max_completion_tokens"] = limit
			payload["stream_options"] = object{"include_usage": true}
		default:
			payload["max_tokens"] = limit
			payload["stream_options"] = object{"include_usage": true}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return response{}, errStream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return response{}, errors.New("模型地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Provider == "anthropic" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if err := ctx.Err(); err != nil {
		return response{}, requestError(ctx, err)
	}
	if meter != nil {
		// Reserve one token per encoded byte plus framing, and the enforced generation cap.
		finish, e := meter(int64(len(body))+128, int64(cfg.outputTokenLimit()))
		if e != nil {
			return response{}, e
		}
		defer func() {
			if e := finish(out.usage); e != nil {
				out = response{}
				err = e
			}
		}()
	}
	client := cfg.httpClient()
	res, err := client.Do(req)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return response{}, errTimeout
		}
		return response{}, requestError(ctx, errors.New("模型连接失败，请检查地址、网络和证书"))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case 401, 403:
		return rejected(), errAuth
	case 429:
		return rejected(), errLimit
	case 408, 504:
		return response{}, errTimeout
	case 404:
		return rejected(), errors.New("找不到模型或接口，请检查地址与模型名称")
	case 400, 413, 415, 422:
		if len(messages) > 0 {
			_, multipart := messages[0]["content"].([]object)
			if multipart || messages[0]["images"] != nil {
				return rejected(), errImageRequest
			}
		}
		fallthrough
	default:
		return response{}, fmt.Errorf("模型请求失败 (HTTP %d)", res.StatusCode)
	}
	out, err = readStream(res.Body, cfg.Provider, observe...)
	return out, requestError(ctx, err)
}

func requestError(ctx context.Context, err error) error {
	switch ctx.Err() {
	case context.Canceled:
		return errors.New("模型测试已取消")
	case context.DeadlineExceeded:
		return errTimeout
	}
	return err
}
