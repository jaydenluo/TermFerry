package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"termferry/internal/aimodel"
	"termferry/internal/codexrpc"
)

// Managed Codex has no filesystem, shell or plugins of its own. A dynamic
// tool request is handed back to the same dispatcher as built-in inference.
// In particular the CLI never owns a ToolSession or receives approval data.
type codexExchange struct {
	call     aimodel.AgentCall
	response chan string
}
type codexCompletion struct {
	reply codexrpc.Result
	err   error
}
type managedCodex struct {
	requests chan codexExchange
	done     chan codexCompletion
	pending  *codexExchange
}

func managedTool() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{"type": "function", "name": "run_tool", "description": "Call one authorized TermFerry tool listed in resources. Use its exact name and handle. Verify any change before the next action.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"name": str, "resource": str, "peer": str, "arguments": map[string]any{"type": "object"}, "verify": str, "remaining": map[string]any{"type": "array", "items": str},
		}, "required": []string{"name", "resource", "arguments"}, "additionalProperties": false}}
}
func (c *managedCodex) call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if name != "run_tool" || len(args) > 256<<10 || cleanAgentText(string(args)) != string(args) {
		return "", ErrToolDenied
	}
	op := codexExchange{aimodel.AgentCall{ID: uuid.NewString(), Arguments: string(args)}, make(chan string, 1)}
	select {
	case c.requests <- op:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case answer := <-op.response:
		return answer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Service) startManagedCodex(ctx context.Context, id string, in AgentInput, servers, workspaces []string, withTools bool, prompt string, update func(AgentUpdate)) (*managedCodex, error) {
	s.wsMu.Lock()
	approve := s.tools.approve
	s.wsMu.Unlock()
	if !s.approveCodex(ctx, CodexControl{Approve: approve}, id, ToolResource{ServerID: "local", Account: "desktop", Kind: "codex", ResourceID: string(in.Mode)}, "localhost", "codex.managed", in.Goal, "使用本机 Codex 配置及计费。指令、引用、已选历史及获准的工具结果会发送给其模型服务。不会使用内置模型预算。") {
		return nil, ErrToolDenied
	}
	allowed := func() bool {
		locked, err := s.sourcesLocalOnly(servers, workspaces...)
		return err == nil && !locked && ctx.Err() == nil
	}
	if !allowed() {
		return nil, ErrToolDenied
	}
	dir, err := os.MkdirTemp("", "termferry-codex-*")
	if err != nil {
		return nil, err
	}
	c := &managedCodex{requests: make(chan codexExchange), done: make(chan codexCompletion, 1)}
	opts := codexrpc.Options{Isolated: true, Cwd: dir, Prompt: prompt, Model: in.CodexModel, Effort: in.ReasoningEffort, Tool: c.call}
	if withTools {
		opts.DynamicTools = []map[string]any{managedTool()}
	}
	var buf strings.Builder
	var last time.Time
	opts.OnEvent = func(ev codexrpc.Event) {
		if update == nil || ev.Kind != "delta" || in.Mode != AgentAsk || buf.Len() > 1<<20 {
			return
		}
		buf.WriteString(ev.Text)
		if time.Since(last) > 80*time.Millisecond {
			last = time.Now()
			update(AgentUpdate{Phase: "receiving", Preview: agentStreamPreview(buf.String(), ""), Turn: 1})
		}
	}
	go func() {
		defer os.RemoveAll(dir)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if !allowed() {
						cancel()
						return
					}
				}
			}
		}()
		reply, err := runCodexCLI(ctx, nil, opts)
		c.done <- codexCompletion{reply, err}
	}()
	return c, nil
}

// Pair every result with its own request even if the CLI pipelines calls.
// The service loop serializes writes and maintains the pending verification.
func (c *managedCodex) next(ctx context.Context, previous *aimodel.AgentExchange, pending *agentPendingVerification, correction string) (aimodel.AgentTurn, AIReply, error) {
	var turn aimodel.AgentTurn
	reply := AIReply{Model: "Codex CLI"}
	if c.pending != nil {
		var message string
		switch {
		case correction != "":
			message = correction
		case previous != nil && previous.Call.ID == c.pending.call.ID:
			message = previous.Result
			if pending != nil {
				state, _ := json.Marshal(pending)
				message += "\nverificationPending: " + string(state)
			}
		default:
			return turn, reply, errors.New("Codex 工具回执不匹配")
		}
		if cleanAgentText(message) != message {
			return turn, reply, ErrToolDenied
		}
		c.pending.response <- message
		c.pending = nil
	}
	select {
	case op := <-c.requests:
		c.pending = &op
		turn.Call = &op.call
	case out := <-c.done:
		if out.err != nil {
			return turn, reply, out.err
		}
		reply.Text = cleanAgentText(out.reply.Answer)
		if strings.TrimSpace(reply.Text) == "" {
			return turn, reply, aimodel.ErrEmptyResponse
		}
		if out.reply.Model != "" {
			reply.Model = out.reply.Model
		}
		turn.Text = reply.Text
	case <-ctx.Done():
		return turn, reply, ctx.Err()
	}
	return turn, reply, nil
}
