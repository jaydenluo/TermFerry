package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"termferry/internal/aimodel"
	"termferry/internal/sshx"
	"termferry/internal/store"
)

type AgentResourceSelection struct {
	WorkspaceID string `json:"workspaceId"`
	ServerID    string `json:"serverId"`
	Account     string `json:"account"`
	Kind        string `json:"kind"`
	ResourceID  string `json:"resourceId"`
	Connection  string `json:"connectionId"`
	Database    string `json:"database"`
	Schema      string `json:"schema"`
}

type AgentTaskLog struct {
	At      time.Time `json:"at"`
	Status  string    `json:"status"`
	Message string    `json:"message,omitempty"`
}

type AgentTaskStep struct {
	Name      string         `json:"name"`
	Arguments string         `json:"arguments"`
	Resource  int            `json:"resource"`
	Peer      int            `json:"peer"`
	Status    string         `json:"status"`
	Evidence  *AgentEvidence `json:"evidence,omitempty"`

	Action     agentAction `json:"action"`
	Digest     string      `json:"digest"`
	Version    string      `json:"version,omitempty"`
	Backup     string      `json:"backup,omitempty"`
	Dispatched bool        `json:"dispatched,omitempty"`
	Remote     bool        `json:"remote,omitempty"`
}

type agentTaskState struct {
	EncryptedImages []byte                   `json:"encryptedImages,omitempty"`
	ID              string                   `json:"id"`
	Status          string                   `json:"status"`
	Plan            []string                 `json:"plan"`
	PlanEdited      bool                     `json:"planEdited,omitempty"`
	Selections      []AgentResourceSelection `json:"selections"`
	Steps           []AgentTaskStep          `json:"steps"`
	Log             []AgentTaskLog           `json:"log"`
	Result          AgentRunResult           `json:"result"`
	Input           AgentInput               `json:"input"`
	Targets         []string                 `json:"targets"`
	CancelRequested bool                     `json:"cancelRequested,omitempty"`
}

type AgentTaskView struct {
	ID              string                   `json:"id"`
	Goal            string                   `json:"goal"`
	Status          string                   `json:"status"`
	Active          bool                     `json:"active"`
	CancelRequested bool                     `json:"cancelRequested"`
	Plan            []string                 `json:"plan"`
	Selections      []AgentResourceSelection `json:"selections"`
	Steps           []AgentTaskStepView      `json:"steps"`
	Log             []AgentTaskLog           `json:"log"`
	Result          AgentRunResult           `json:"result"`
}

type AgentTaskStepView struct {
	Name      string         `json:"name"`
	Arguments string         `json:"arguments"`
	Resource  int            `json:"resource"`
	Peer      int            `json:"peer"`
	Status    string         `json:"status"`
	Remote    bool           `json:"remote"`
	Evidence  *AgentEvidence `json:"evidence,omitempty"`
}

type AgentTask struct {
	mu             sync.Mutex
	db             *store.DB
	version        int
	state          agentTaskState
	approvalCancel context.CancelFunc
}

type agentTaskContextKey struct{}
type agentStepContext struct {
	task  *AgentTask
	index int
}

var errAgentTaskPaused = errors.New("Agent task paused")
var errAgentMutationAbsent = errors.New("已确认写入未提交")

func validAgentTaskText(text string, limit int) bool {
	return utf8.ValidString(text) && len(text) <= limit && strings.TrimSpace(text) != ""
}

func (s *Service) CreateAgentTask(id string, in AgentInput, selections []AgentResourceSelection) (*AgentTask, error) {
	if len(in.Constraints) > 8192 || !utf8.ValidString(in.Constraints) || in.OpsMemory != nil || !validAgentTaskText(in.Goal, agentGoalLimit) || len(in.Selected) > agentSelectedLimit || !utf8.ValidString(in.Selected) {
		return nil, errAgentInput
	}
	goal, selected := cleanAgentText(in.Goal), cleanAgentText(in.Selected)
	if in.Workflow != "" {
		return nil, errAgentInput
	}
	constraints := cleanAgentText(in.Constraints)
	in.Sensitive = in.Sensitive || constraints != in.Constraints || goal != in.Goal || selected != in.Selected
	in.Goal, in.Selected, in.Constraints = goal, selected, constraints
	task := &AgentTask{db: s.db, state: agentTaskState{
		ID: id, Input: in, Selections: selections, Plan: []string{in.Goal},
		Steps: []AgentTaskStep{}, Result: AgentRunResult{TaskID: id, Mode: in.Mode},
	}}
	if len(in.Images) > 0 {
		if _, err := aimodel.ParseAgentImages(in.Images); err != nil {
			return nil, err
		}
		data, err := json.Marshal(in.Images)
		if err != nil {
			return nil, err
		}
		task.state.EncryptedImages = s.credentials.SealAgentImages(id, string(data))
	}
	return task, task.setStatus("running", "")
}

func loadAgentTask(db *store.DB, record store.AgentTaskRecord) (*AgentTask, error) {
	task := &AgentTask{db: db, version: record.Version}
	if err := json.Unmarshal(record.Data, &task.state); err != nil {
		return nil, err
	}
	return task, nil
}

func (s *Service) LoadAgentTask(id string) (*AgentTask, error) {
	record, err := s.db.AgentTask(id)
	if err != nil {
		return nil, err
	}
	task, err := loadAgentTask(s.db, record)
	if err != nil {
		return nil, err
	}
	if len(task.state.EncryptedImages) > 0 {
		data, err := s.credentials.OpenAgentImages(id, task.state.EncryptedImages)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &task.state.Input.Images); err != nil {
			return nil, err
		}
	}
	return task, nil
}

func (s *Service) ListAgentTasks() ([]AgentTaskView, error) {
	records, err := s.db.AgentTasks()
	if err != nil {
		return nil, err
	}
	views := make([]AgentTaskView, 0, len(records))
	for _, record := range records {
		task, err := loadAgentTask(s.db, record)
		if err != nil {
			return nil, err
		}
		views = append(views, task.View(false))
	}
	return views, nil
}

func (t *AgentTask) View(active bool) AgentTaskView {
	t.mu.Lock()
	defer t.mu.Unlock()
	state := t.state
	state.Result = taskResultWithEvidence(state)
	steps := make([]AgentTaskStepView, 0, len(state.Steps))
	for _, step := range state.Steps {
		status := step.Status
		if !active && (status == "running" || status == "waiting_approval") {
			status = "interrupted"
		}
		steps = append(steps, AgentTaskStepView{step.Name, step.Arguments, step.Resource, step.Peer, status, step.Remote, step.Evidence})
	}
	status := state.Status
	if !active && (status == "running" || status == "waiting_approval") {
		status = "interrupted"
	}
	return AgentTaskView{state.ID, state.Input.Goal, status, active, state.CancelRequested,
		slices.Clone(state.Plan), slices.Clone(state.Selections), steps, slices.Clone(state.Log), state.Result}
}

func taskResultWithEvidence(state agentTaskState) AgentRunResult {
	result := state.Result
	result.Evidence = []AgentEvidence{}
	for _, step := range state.Steps {
		if step.Evidence != nil {
			result.Evidence = append(result.Evidence, *step.Evidence)
		}
	}
	return result
}

func (t *AgentTask) save(next agentTaskState) error {
	// Only resumable tasks need the encrypted attachment. Never serialize raw screenshots.
	if next.Status == "completed" || next.Status == "canceled" {
		next.EncryptedImages = nil
		next.Input.Images = nil
	}
	snapshot := next
	snapshot.Input.Images = nil
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if err := t.db.SaveAgentTask(store.AgentTaskRecord{ID: t.state.ID, Version: t.version, Data: data}); err != nil {
		return err
	}
	t.version++
	t.state = next
	return nil
}

func (state *agentTaskState) log(status, message string) {
	state.Log = append(slices.Clone(state.Log), AgentTaskLog{time.Now().UTC(), status, message})
	if len(state.Log) > 256 {
		state.Log = state.Log[len(state.Log)-256:]
	}
}

func (t *AgentTask) setStatus(status, message string) error {
	next := t.state
	next.Status = status
	next.log(status, message)
	return t.save(next)
}

func (t *AgentTask) Pause() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.Status != "running" && t.state.Status != "waiting_approval" {
		return errors.New("当前任务无法暂停")
	}
	if err := t.setStatus("paused", ""); err != nil {
		return err
	}
	if t.approvalCancel != nil {
		t.approvalCancel()
	}
	return nil
}

func (t *AgentTask) EditPlan(text string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.CancelRequested || t.state.Status == "completed" || t.state.Status == "canceled" || !validAgentTaskText(text, 4096) {
		return errors.New("当前任务无法修改计划，或计划内容无效")
	}
	next := t.state
	lines := strings.Split(text, "\n")
	if len(lines) > agentMaxTurns || slices.ContainsFunc(lines, func(line string) bool { return len(line) > 512 }) {
		return errAgentInput
	}
	next.Plan, next.PlanEdited = cleanAgentStrings(lines), true
	if len(next.Plan) == 0 {
		return errAgentInput
	}
	next.log("plan_changed", strings.Join(next.Plan, "\n"))
	return t.save(next)
}

func (t *AgentTask) RequestCancel(active bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.Status == "canceled" || t.state.Status == "completed" {
		return errors.New("任务已结束")
	}
	next := t.state
	next.CancelRequested = true
	next.Status = "cancel_pending"
	if !active && !slices.ContainsFunc(next.Steps, func(step AgentTaskStep) bool { return step.Dispatched || step.Remote }) {
		next.Status = "canceled"
	}
	next.log(next.Status, "")
	return t.save(next)
}

func (t *AgentTask) Resume() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.Status == "completed" || t.state.Status == "canceled" {
		return errors.New("任务已结束")
	}
	if t.state.CancelRequested {
		return t.setStatus("cancel_pending", "")
	}
	return t.setStatus("running", "从检查点继续")
}

func (t *AgentTask) Input() AgentInput {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state.Input
}

func (t *AgentTask) boundary(ctx context.Context) error {
	if t.state.Status == "paused" {
		return errAgentTaskPaused
	}
	if t.state.CancelRequested {
		return context.Canceled
	}
	return ctx.Err()
}

func (t *AgentTask) beginStep(ctx context.Context, action agentAction, handles []string, digest string, process bool) (context.Context, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.boundary(ctx); err != nil {
		return ctx, err
	}
	next := t.state
	if len(next.Steps) >= 256 {
		return ctx, errors.New("任务步骤记录已达上限")
	}
	step := AgentTaskStep{Name: action.Name, Arguments: agentArgumentSummary(action.Arguments), Resource: slices.Index(handles, action.Resource),
		Peer: slices.Index(handles, action.Peer), Status: "running", Action: action, Digest: digest}
	// Persist only the identifiers needed to reconcile a disconnected process.
	step.Action.Arguments = nil
	step.Action.Remaining = nil
	step.Action.Resource, step.Action.Peer = "", ""
	if process {
		var request sshx.AgentProcessRequest
		if json.Unmarshal(action.Arguments, &request) == nil && (request.Operation == "job" || request.Operation == "shell" || request.Operation == "submit" || request.Operation == "input" || request.Operation == "cancel" || request.Operation == "status") {
			step.Action.Arguments, _ = json.Marshal(sshx.AgentProcessRequest{ID: request.ID, CommandID: request.CommandID, Operation: request.Operation})
		}
	}
	next.Steps = append(slices.Clone(next.Steps), step)
	if plan := cleanAgentStrings(action.Remaining); !next.PlanEdited && len(plan) > 0 {
		next.Plan = plan
	}
	next.log("running", action.Name)
	if err := t.save(next); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, agentTaskContextKey{}, agentStepContext{t, len(next.Steps) - 1}), nil
}

func agentArgumentSummary(raw json.RawMessage) string {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return ""
	}
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var fields []string
	for _, key := range keys {
		switch key {
		case "path", "remotePath", "sourceTable", "targetTable", "table", "operation", "id", "commandId", "backupId", "limit":
			fields = append(fields, key+"="+agentExcerpt(SanitizeText(string(args[key])), 160))
		default:
			fields = append(fields, fmt.Sprintf("%s (%d B)", key, len(args[key])))
		}
	}
	return agentExcerpt(strings.Join(fields, " · "), 1024)
}

func (step agentStepContext) change(status, message string, edit func(*AgentTaskStep)) error {
	t := step.task
	next := t.state
	next.Steps = slices.Clone(next.Steps)
	current := &next.Steps[step.index]
	current.Status = status
	if edit != nil {
		edit(current)
	}
	next.log(status, message)
	return t.save(next)
}

func taskToolApproval(ctx context.Context, approve func(context.Context, ToolApproval) bool, approval ToolApproval) bool {
	step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	if !ok {
		return approve != nil && approve(ctx, approval)
	}
	t := step.task
	t.mu.Lock()
	if approve == nil || t.boundary(ctx) != nil {
		t.mu.Unlock()
		return false
	}
	next := t.state
	next.Status = "waiting_approval"
	next.Steps = slices.Clone(next.Steps)
	next.Steps[step.index].Status = "waiting_approval"
	next.log(next.Status, approval.Tool)
	if err := t.save(next); err != nil {
		t.mu.Unlock()
		return false
	}
	approval.TaskID = t.state.ID
	approvalCtx, cancel := context.WithCancel(ctx)
	t.approvalCancel = cancel
	t.mu.Unlock()
	accepted := approve(approvalCtx, approval)
	cancel()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.approvalCancel = nil
	if t.boundary(ctx) != nil {
		return false
	}
	next = t.state
	next.Status = "running"
	next.Steps = slices.Clone(next.Steps)
	next.Steps[step.index].Status = "running"
	next.log("running", approval.Tool)
	return t.save(next) == nil && accepted
}

func checkpointAgentMutation(ctx context.Context, raw json.RawMessage, version, backup string) error {
	step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	if !ok {
		return ctx.Err()
	}
	t := step.task
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.boundary(ctx); err != nil {
		return err
	}
	return step.change("running", "已记录写入检查点", func(entry *AgentTaskStep) {
		entry.Dispatched, entry.Version, entry.Backup = true, version, backup
		// Managed files need only immutable location and direction for read-only verification.
		if backup != "" {
			var args map[string]json.RawMessage
			_ = json.Unmarshal(raw, &args)
			delete(args, "content")
			delete(args, "data")
			delete(args, "patch")
			entry.Action.Arguments, _ = json.Marshal(args)
		} else if entry.Name != "shell.process" {
			entry.Action.Arguments = raw
		}
	})
}

func (t *AgentTask) Finish(result AgentRunResult, runErr error) (AgentRunResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := t.state
	if result.TaskID == "" {
		result = next.Result
	}
	result.TaskID = next.ID
	result.Evidence = nil
	if runErr != nil {
		result.Status, result.Reason = "failed", SanitizeText(runErr.Error())
	}
	status := "failed"
	switch {
	case next.CancelRequested:
		status = "canceled"
		if slices.ContainsFunc(next.Steps, func(step AgentTaskStep) bool { return step.Dispatched || step.Remote }) {
			status = "cancel_pending"
		}
		result.Status = status
	case next.Status == "paused":
		status, result.Status, result.Reason = "paused", "paused", ""
	case slices.ContainsFunc(next.Steps, func(step AgentTaskStep) bool { return step.Dispatched || step.Remote }):
		status, result.Status = "recovery_required", "recovery_required"
	case result.Status == "completed":
		status = "completed"
	}
	next.Status, next.Result = status, result
	next.log(status, result.Reason)
	return taskResultWithEvidence(next), errors.Join(runErr, t.save(next))
}

func (t *AgentTask) saveResult(result AgentRunResult, ctx context.Context, toolResult ToolResult, evidence AgentEvidence) error {
	step := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	t.mu.Lock()
	defer t.mu.Unlock()
	next := t.state
	next.Result = result
	next.Result.Evidence = nil
	entry := t.state.Steps[step.index]
	success := evidence.Status == ToolSucceeded
	remote := entry.Remote
	if process, ok := toolResult.Content.(sshx.AgentProcessResult); ok {
		switch process.Status {
		case "starting", "running", "cancel_requested", "input_sent":
			remote = entry.Dispatched
		case "exited", "canceled":
			remote = false
		default:
			success = false
		}
	}
	if evidence.View != nil && len(evidence.View.Snapshot) > 32<<10 {
		view := *evidence.View
		view.Snapshot, view.SnapshotOmitted = "", true
		evidence.View = &view
	}
	entry.Evidence = &evidence
	entry.Remote = remote
	entry.Dispatched = entry.Dispatched && !success
	entry.Status = string(evidence.Status)
	if next.Status == "paused" && !success && !entry.Dispatched {
		entry.Status = "paused"
	}
	if !success && (entry.Dispatched || evidence.Status == ToolSucceeded) {
		entry.Status = "unknown"
	}
	if remote {
		entry.Status = "remote_running"
	}
	next.Steps = slices.Clone(next.Steps)
	next.Steps[step.index] = entry
	// A terminal observation also closes the original launch checkpoint.
	if process, ok := toolResult.Content.(sshx.AgentProcessResult); ok &&
		(process.Status == "exited" || process.Status == "canceled") && toolResult.Status == ToolSucceeded {
		var action sshx.AgentProcessRequest
		if json.Unmarshal(entry.Action.Arguments, &action) == nil && action.ID != "" && action.CommandID == "" {
			for i := range next.Steps {
				earlier := &next.Steps[i]
				var previous sshx.AgentProcessRequest
				if earlier.Resource == entry.Resource && json.Unmarshal(earlier.Action.Arguments, &previous) == nil && previous.ID == action.ID {
					earlier.Remote = false
					if earlier.Status == "remote_running" {
						earlier.Status = "succeeded"
					}
				}
			}
		}
	}
	next.log(entry.Status, entry.Name)
	return t.save(next)
}

func (t *AgentTask) checkpoint() (AgentRunResult, map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := t.state.Result
	result.Status, result.Reason, result.Answer = "", "", ""
	if t.state.PlanEdited {
		result.editedPlan = slices.Clone(t.state.Plan)
	}
	if t.state.PlanEdited || len(result.Remaining) == 0 {
		result.Remaining = slices.Clone(t.state.Plan)
	}
	result.Evidence = []AgentEvidence{}
	seen := map[string]bool{}
	for _, step := range t.state.Steps {
		if step.Evidence != nil && (step.Status == "succeeded" || step.Status == "remote_running") {
			result.Evidence = append(result.Evidence, *step.Evidence)
			seen[step.Digest] = true
		}
	}
	return result, seen
}

func (t *AgentTask) canContinue(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.boundary(ctx)
}

func recordAgentRollback(ctx context.Context) {
	step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	if ok {
		step.task.mu.Lock()
		defer step.task.mu.Unlock()
		_ = step.change("failed", "已确认恢复到写入前状态", func(entry *AgentTaskStep) { entry.Dispatched = false })
	}
}

func finishAgentStepStart(ctx context.Context, err error) error {
	step := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	step.task.mu.Lock()
	defer step.task.mu.Unlock()
	return step.change("failed", SanitizeText(err.Error()), nil)
}

func agentStepBoundary(ctx context.Context) error {
	if step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext); ok {
		return step.task.canContinue(ctx)
	}
	return ctx.Err()
}

// RebindSelections allows a reconnect to change workspace IDs while retaining
// the original account and selected resource. BindResources then pins identity.
func (t *AgentTask) RebindSelections(selections []AgentResourceSelection) (AgentInput, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	const message = "请重新连接任务所引用的资源"
	in := t.state.Input
	if len(selections) != len(t.state.Selections) {
		return in, errors.New(message)
	}
	workspaceIDs := make(map[string]string)
	for i, original := range t.state.Selections {
		current := selections[i]
		workspaceIDs[original.WorkspaceID] = current.WorkspaceID
		original.WorkspaceID = current.WorkspaceID
		if original.Kind == ToolWorkspaceResource {
			original.ResourceID = current.WorkspaceID
		}
		if original != current {
			return in, errors.New(message)
		}
	}
	in.SourceWorkspaces = slices.Clone(in.SourceWorkspaces)
	for i, id := range in.SourceWorkspaces {
		if current, ok := workspaceIDs[id]; ok {
			in.SourceWorkspaces[i] = current
		}
	}
	return in, nil
}

func (t *AgentTask) BindResources(session *ToolSession, handles []string) error {
	s := session.service
	identities := make([]string, 0, len(handles))
	s.wsMu.Lock()
	state := s.tools.sessions[session.key()]
	if state == nil {
		s.wsMu.Unlock()
		return ErrToolDenied
	}
	for _, handle := range handles {
		grant := state.grants[handle]
		if !s.liveToolGrant(grant, time.Now()) {
			s.wsMu.Unlock()
			return ErrToolDenied
		}
		remote := grant.workspace.transferTarget
		var database any
		if grant.database != nil {
			profile := grant.database.profile
			database = []any{profile.ID, profile.Host, profile.Port, profile.Transport, profile.SocketPath, profile.ContainerID, profile.ContainerName,
				profile.ComposeProject, profile.ComposeService, profile.Username, grant.database.database, grant.database.schema}
		}
		digest := databaseSyncFingerprint([]any{remote.Host, remote.Port, remote.HostKey, grant.spec.ServerID, grant.spec.Account, database})
		identities = append(identities, fmt.Sprintf("%x", digest))
	}
	s.wsMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.Targets != nil {
		if !slices.Equal(t.state.Targets, identities) {
			return ErrToolDenied
		}
		return nil
	}
	next := t.state
	next.Targets = identities
	return t.save(next)
}

func (t *AgentTask) ReconcileCancellation(ctx context.Context, session *ToolSession, handles []string) error {
	if !t.View(true).CancelRequested {
		return ErrToolDenied
	}
	return t.reconcile(ctx, session, handles)
}

func checkpointAgentReceipt(ctx context.Context, receipt string) error {
	step, ok := ctx.Value(agentTaskContextKey{}).(agentStepContext)
	if !ok {
		return nil
	}
	t := step.task
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.boundary(ctx); err != nil {
		return err
	}
	return step.change("running", "已记录工具作业标识", func(entry *AgentTaskStep) { entry.Backup = receipt })
}

func agentProcessFingerprintArgs(raw json.RawMessage) json.RawMessage {
	var request sshx.AgentProcessRequest
	if json.Unmarshal(raw, &request) != nil || !validAgentProcessRequest(request) || request.Operation != "job" {
		return raw
	}
	request.ID = ""
	result, _ := json.Marshal(request)
	return result
}
