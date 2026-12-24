package aimodel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// FetchModelIDs reads the OpenAI-compatible model catalog without sending
// any prompts or requiring an existing model name.
func FetchModelIDs(ctx context.Context, cfg Config, key string) ([]string, error) {
	if err := cfg.validateEndpoint(); err != nil {
		return nil, err
	}
	client := cfg.httpClient()
	client.Timeout = 12 * time.Second
	path := "/models"
	if cfg.Provider == "ollama" {
		path = "/api/tags"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, errors.New("模型地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if cfg.Provider == "anthropic" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("模型连接失败，请检查地址、网络和证书")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errAuth
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return nil, errors.New("当前接口没有提供模型列表")
	case http.StatusTooManyRequests:
		return nil, errLimit
	default:
		return nil, fmt.Errorf("读取模型列表失败 (HTTP %d)", res.StatusCode)
	}

	const limit = 4 << 20
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil || result.Data == nil && result.Models == nil {
		return nil, errors.New("模型列表响应格式无效")
	}
	ids := make([]string, 0, len(result.Data))
	for _, entry := range result.Data {
		ids = append(ids, entry.ID)
	}
	for _, entry := range result.Models {
		ids = append(ids, entry.Name)
	}
	return ids, nil
}
