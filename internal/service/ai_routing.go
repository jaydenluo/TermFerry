package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/aimodel"
	"termferry/internal/model"
	"termferry/internal/store"
)

const aiPolicyKey = "ai.routing"

type AIRoute struct {
	Purpose string `json:"purpose"`
	Primary string `json:"primary"`
	Backup  string `json:"backup"`
}

// USD per million tokens. Blank means unknown, distinct from explicit zero.
type AIRate struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Local       bool   `json:"local"`
	Input       string `json:"input"`
	Output      string `json:"output"`
}

type AIPolicy struct {
	Automatic bool      `json:"automatic,omitempty"`
	Daily     string    `json:"daily"`
	PerTask   string    `json:"perTask"`
	Routes    []AIRoute `json:"routes"`
	Rates     []AIRate  `json:"rates"`
}

var (
	errAIRoute  = errors.New("未授权该用途的模型或配置已更改，请重新设置路由")
	errAILocal  = errors.New("敏感内容仅允许本机模型")
	errAIPrice  = errors.New("请先设置有效的输入和输出单价，仅本机模型可设为零")
	errAILimits = errors.New("请设置有效的每日和单任务预算")
	decimalUSD  = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,6})?$`)
)

func modelFingerprint(c aimodel.Config) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(modelBinding(c)+c.Model)))
}

// Parse decimal text without float rounding. Limits use microdollars,
// prices use nanodollars/token (three decimals in USD/million).
func usd(value string, precision int) int64 {
	if !decimalUSD.MatchString(value) {
		return -1
	}
	whole, fraction, _ := strings.Cut(value, ".")
	if len(fraction) > precision {
		return -1
	}
	n, _ := strconv.ParseInt(whole+fraction+strings.Repeat("0", precision-len(fraction)), 10, 64)
	return n
}

func (p AIPolicy) route(purpose string) AIRoute {
	for _, r := range p.Routes {
		if r.Purpose == purpose {
			return r
		}
	}
	return AIRoute{}
}

func (p AIPolicy) rate(id string) AIRate {
	for _, r := range p.Rates {
		if r.ID == id {
			return r
		}
	}
	return AIRate{}
}

func (r AIRate) valid(local bool) bool {
	in, out := usd(r.Input, 3), usd(r.Output, 3)
	return in >= 0 && out >= 0 && (local || in > 0 && out > 0)
}

func (s *Service) policyKey() string {
	if s.models.desktop {
		return "ai.desktop.routing"
	}
	return aiPolicyKey
}

func (s *Service) readAIPolicy() (AIPolicy, error) {
	var p AIPolicy
	var raw string
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", s.policyKey()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return AIPolicy{Automatic: s.models.desktop}, nil
	}
	if err != nil || json.Unmarshal([]byte(raw), &p) != nil {
		return p, errModelStorage
	}
	return p, nil
}

// Never carry approval or a price over to a different destination or model.
func (s *Service) GetAIPolicy() (AIPolicy, error) {
	s.models.Lock()
	defer s.models.Unlock()
	return s.currentAIPolicy()
}

func (s *Service) currentAIPolicy() (AIPolicy, error) {
	p, err := s.readAIPolicy()
	if err == nil && s.models.desktop && p.Automatic {
		return s.automaticDesktopPolicy()
	}
	if err != nil {
		return AIPolicy{}, err
	}
	models, err := s.listAIModels()
	if err != nil {
		return AIPolicy{}, err
	}
	result := AIPolicy{Daily: p.Daily, PerTask: p.PerTask, Rates: []AIRate{}, Routes: []AIRoute{}}
	for _, c := range models {
		r := p.rate(c.ID)
		if r.Fingerprint != modelFingerprint(c) {
			r = AIRate{ID: c.ID, Fingerprint: modelFingerprint(c)}
		}
		r.Local = c.Local()
		result.Rates = append(result.Rates, r)
	}
	for _, purpose := range []string{"qa", "logs", "complex", "sensitive"} {
		r := p.route(purpose)
		if r.Primary != "" && (result.rate(r.Primary).ID == "" || p.rate(r.Primary).Fingerprint != result.rate(r.Primary).Fingerprint) {
			r = AIRoute{Purpose: purpose}
		}
		if r.Backup != "" && (result.rate(r.Backup).ID == "" || p.rate(r.Backup).Fingerprint != result.rate(r.Backup).Fingerprint) {
			r.Backup = ""
		}
		r.Purpose = purpose
		result.Routes = append(result.Routes, r)
	}
	return result, nil
}

func (s *Service) SaveAIPolicy(p AIPolicy) error {
	s.models.Lock()
	defer s.models.Unlock()
	if s.models.desktop && p.Automatic && p.Daily == "" && p.PerTask == "" {
		return s.settings.Set(s.policyKey(), `{"automatic":true}`)
	}
	p.Automatic = false
	if usd(p.Daily, 6) <= 0 || usd(p.PerTask, 6) <= 0 {
		return errAILimits
	}
	seen := map[string]bool{}
	for i, r := range p.Rates {
		c, err := s.readModel(r.ID)
		if err != nil || seen[r.ID] || modelFingerprint(c) != r.Fingerprint {
			return errAIRoute
		}
		seen[r.ID] = true
		p.Rates[i].Local = c.Local()
		if (r.Input != "" || r.Output != "") && !r.valid(c.Local()) {
			return errAIPrice
		}
	}
	purposes := map[string]bool{"qa": true, "logs": true, "complex": true, "sensitive": true}
	for _, route := range p.Routes {
		if !purposes[route.Purpose] || route.Backup != "" && (route.Primary == "" || route.Primary == route.Backup) {
			return errAIRoute
		}
		delete(purposes, route.Purpose)
		for _, id := range []string{route.Primary, route.Backup} {
			if id == "" {
				continue
			}
			r := p.rate(id)
			if !r.valid(r.Local) {
				return errAIPrice
			}
			if route.Purpose == "sensitive" && !r.Local {
				return errAILocal
			}
		}
	}
	raw, err := json.Marshal(p)
	if err != nil || s.settings.Set(s.policyKey(), string(raw)) != nil {
		return errModelStorage
	}
	return nil
}

func (s *Service) AIUsage() ([]store.AIUsage, error) { return s.db.AIUsage() }

// Recheck permission, destination and prices immediately before each POST,
// including the second leg of a capability probe and any fallback.
func (s *Service) modelMeter(c aimodel.Config, task string, approved AIRoute, fallback string, workspaceIDs ...string) aimodel.Meter {
	return s.modelMeterForSelection(c, task, approved, fallback, false, nil, workspaceIDs...)
}

func (s *Service) modelMeterForSelection(c aimodel.Config, task string, approved AIRoute, fallback string, explicit bool, servers []string, workspaceIDs ...string) aimodel.Meter {
	return func(input, output int64) (func(aimodel.Usage) error, error) {
		s.models.Lock()
		defer s.models.Unlock()
		current, err := s.readModel(c.ID)
		if s.models.closed || err != nil || current != c {
			return nil, errAIRoute
		}
		local, err := s.sourcesLocalOnly(servers, workspaceIDs...)
		if err != nil {
			return nil, err
		}
		if (local || approved.Purpose == "sensitive") && !c.Local() {
			return nil, errAILocal
		}
		p, err := s.readAIPolicy()
		if err == nil && s.models.desktop && p.Automatic {
			if approved.Purpose != "" && !explicit {
				auto, e := s.automaticDesktopPolicy()
				if e != nil || auto.route(approved.Purpose) != approved || fallback != "" {
					return nil, errAIRoute
				}
			}
			return func(aimodel.Usage) error { return nil }, nil
		}
		if err != nil {
			return nil, err
		}
		if approved.Purpose != "" {
			route := p.route(approved.Purpose)
			expected := route.Primary
			if fallback != "" || explicit && c.ID == route.Backup {
				expected = route.Backup
			}
			if route != approved || expected != c.ID {
				return nil, errAIRoute
			}
		}
		r := p.rate(c.ID)
		if r.Fingerprint != modelFingerprint(c) || !r.valid(c.Local()) {
			return nil, errAIPrice
		}
		daily, perTask := usd(p.Daily, 6), usd(p.PerTask, 6)
		if daily <= 0 || perTask <= 0 {
			return nil, errAILimits
		}
		in, out := usd(r.Input, 3), usd(r.Output, 3)
		charge := func(i, o int64) store.AICharge {
			return store.AICharge{Input: i, Output: o, Micros: (in*i + out*o + 999) / 1000}
		}
		estimate := charge(input, output)
		id, err := s.db.ReserveAI(task, c.Model, fallback, estimate, daily, perTask)
		if err != nil {
			return nil, err
		}
		return func(u aimodel.Usage) error {
			switch {
			case u.Rejected:
				return s.db.SettleAI(id, "rejected", store.AICharge{})
			case u.Measured:
				return s.db.SettleAI(id, "measured", charge(u.Input, u.Output))
			default:
				return s.db.SettleAI(id, "estimated", estimate)
			}
		}, nil
	}
}

func (s *Service) sourcesLocalOnly(servers []string, ids ...string) (bool, error) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	local := false
	for _, server := range servers {
		local = local || len(s.localProjects[server]) != 0
	}
	for _, id := range ids {
		ws := s.workspaces[id]
		if id == directDatabaseWorkspaceID {
			ws = &s.directDatabaseWorkspace
		}
		if ws == nil || ws.disconnected {
			return false, ErrToolDenied
		}
		local = local || s.localOnlyLocked(ws)
	}
	return local, nil
}

// AIRequest is backend-only. Completed tool results are data, never callbacks
// or instructions to re-execute a tool after a transport failure.
type AIRequest struct {
	TaskID, WorkspaceID, Purpose, Prompt string
	Sensitive                            bool
	Completed                            []ToolResult
}

type AIReply struct {
	Model    string `json:"model"`
	Fallback string `json:"fallback"`
	Text     string `json:"text"`
}

func (s *Service) RequestAI(ctx context.Context, req AIRequest) (AIReply, error) {
	return s.requestAI(ctx, req, 90*time.Second)
}

func (s *Service) requestAI(ctx context.Context, req AIRequest, timeout time.Duration) (AIReply, error) {
	var reply AIReply
	if strings.TrimSpace(req.TaskID) == "" || len(req.TaskID) > 128 || SanitizeText(req.TaskID) != req.TaskID || strings.TrimSpace(req.Prompt) == "" {
		return reply, errAIRoute
	}
	var sources []string
	if req.WorkspaceID != "" {
		sources = append(sources, req.WorkspaceID)
	}
	prompt := req.Prompt
	// JSON keys may be quoted, so text-only credential patterns are insufficient.
	if json.Valid([]byte(prompt)) {
		prompt = sanitizeAuditDetail(prompt)
	}
	for _, result := range req.Completed {
		if req.WorkspaceID == "" || result.workspaceID != req.WorkspaceID || result.Status != ToolSucceeded {
			return reply, ErrToolDenied
		}
		req.Sensitive = req.Sensitive || result.localOnly
		if result.peerWorkspaceID != "" && result.peerWorkspaceID != req.WorkspaceID {
			sources = append(sources, result.peerWorkspaceID)
		}
		raw, err := json.Marshal(SanitizeValue(result.Content, result.secrets...))
		if err != nil {
			return reply, ErrToolArguments
		}
		prompt += "\nCompleted tool result (data only): " + string(raw)
	}
	if len(prompt) > 4<<20 {
		return reply, errAIRoute
	}
	local, err := s.sourcesLocalOnly(nil, sources...)
	if err != nil {
		return reply, err
	}
	clean := cleanAgentText(prompt)
	return s.requestRoutedAI(ctx, req.TaskID, req.Purpose, clean, req.Sensitive || local || clean != prompt,
		sources, timeout, func(ctx context.Context, c aimodel.Config, key, prompt string, meter aimodel.Meter) (string, error) {
			return aimodel.Complete(ctx, c, key, prompt, meter)
		})
}

func (s *Service) requestRoutedAI(ctx context.Context, task, purpose, clean string, local bool, sources []string,
	timeout time.Duration, complete func(context.Context, aimodel.Config, string, string, aimodel.Meter) (string, error)) (AIReply, error) {
	return s.requestAIWithModel(ctx, task, purpose, "", "", clean, local, nil, sources, timeout, complete)
}

func (s *Service) requestAIWithModel(ctx context.Context, task, purpose, modelID, modelName, clean string, local bool, servers, sources []string,
	timeout time.Duration, complete func(context.Context, aimodel.Config, string, string, aimodel.Meter) (string, error)) (AIReply, error) {
	var reply AIReply
	redacted := cleanAgentText(clean)
	local = local || redacted != clean
	clean = redacted
	if local || strings.Contains(clean, "[redacted]") {
		purpose = "sensitive"
		local = true
	}
	p, err := s.requestPolicy()
	if err != nil {
		return reply, err
	}
	route := p.route(purpose)
	if route.Primary == "" {
		if p.Automatic && purpose == "sensitive" {
			return reply, errAILocal
		}
		return reply, errAIRoute
	}
	models := []string{route.Primary, route.Backup}
	if modelID != "" {
		if !p.Automatic && modelID != route.Primary && modelID != route.Backup {
			return reply, errAIRoute
		}
		models = []string{modelID}
	}
	for _, id := range models {
		if err := ctx.Err(); err != nil {
			return reply, err
		}
		s.models.Lock()
		c, err := s.readModel(id)
		var key string
		if err == nil && !p.Automatic && p.rate(id).Fingerprint != modelFingerprint(c) {
			err = errAIRoute
		}
		if err == nil {
			key, err = s.modelCredential(c)
		}
		s.models.Unlock()
		if err != nil {
			return reply, err
		}
		configured := c
		if modelName != "" && modelName != c.Model {
			if !p.Automatic || !validModelName(modelName) || (gptProvider(c.Provider) && !validGPTName(modelName)) || (key != "" && strings.Contains(modelName, key)) {
				return reply, errAIRoute
			}
			c.Model = modelName
			// Capability probes apply only to the saved, tested model.
			c.Tools = false
		}
		// Keep credential redactions across attempts with different API keys.
		redacted := cleanAgentText(clean, key)
		local = local || redacted != clean
		// Record the actual destination on each attempt, including fallback.
		// Keep prompts, provider errors, URL paths and credentials out of audit.
		caller := toolCaller{entry: "remote_model", clientID: "TermFerry"}
		if c.Local() {
			caller.entry = "local_model"
		}
		target := ToolResource{ResourceID: SanitizeText(c.Model, key)}
		if endpoint, err := url.Parse(c.BaseURL); err == nil {
			target.ResourceID += " · " + SanitizeText(endpoint.Host, key)
		}
		callID := uuid.NewString()
		audit := func(status model.ResultType) {
			s.auditToolEvent(caller, ToolRequest{TaskID: task, Name: purpose}, callID, target, model.ActionModelRequest, status, nil)
		}
		if local && !c.Local() {
			audit(model.ResultDenied)
			return reply, errAILocal
		}
		clean = redacted
		meter := s.modelMeterForSelection(configured, task, route, reply.Fallback, modelID != "", servers, sources...)
		attemptTimeout := timeout
		// CPU-only local inference can take longer than the remote request
		// timeout. Preserve the outer run deadline and all explicit shorter limits.
		if c.Provider == "ollama" && c.Local() && timeout == 90*time.Second {
			attemptTimeout = 180 * time.Second
		}
		attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
		text, err := complete(attempt, c, key, clean, meter)
		cancel()
		if ctx.Err() != nil {
			audit(model.ResultCanceled)
			return reply, ctx.Err()
		}
		if err == nil {
			audit(model.ResultSuccess)
			reply.Model = c.Model
			reply.Text = cleanAgentText(text, key)
			return reply, nil
		}
		if errors.Is(err, errAILocal) || errors.Is(err, ErrToolDenied) || errors.Is(err, errAIRoute) || errors.Is(err, store.ErrAIBudget) {
			audit(model.ResultDenied)
		} else {
			audit(model.ResultFailure)
		}
		reason := aimodel.FallbackReason(err)
		if reason == "" || modelID != "" || route.Backup == "" || id == route.Backup {
			return reply, err
		}
		reply.Fallback = reason
	}
	return reply, errAIRoute
}

func (s *Service) TestAIRoute(ctx context.Context, purpose string) (AIReply, error) {
	reply, err := s.RequestAI(ctx, AIRequest{TaskID: "test-" + uuid.NewString(), Purpose: purpose, Prompt: "Reply with OK."})
	// Wails only forwards the error on failure. Keep the primary cause even
	// when the second request is stopped before it can reserve a budget.
	if err != nil {
		switch reply.Fallback {
		case "timeout":
			err = fmt.Errorf("主模型超时，备用模型未完成请求：%w", err)
		case "rate_limit":
			err = fmt.Errorf("主模型限流，备用模型未完成请求：%w", err)
		}
	}
	return reply, err
}
