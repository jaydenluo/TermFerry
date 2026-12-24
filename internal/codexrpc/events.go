package codexrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

type item struct {
	ID, Type, Phase, Text, Command, Tool, Server, Status string
	Changes                                              json.RawMessage
	ExitCode                                             *int
}

type turn struct {
	ID, Status string
	Items      []item
	Error      *struct{ Message string }
}

type target struct{ ThreadID, TurnID string }

func (c *client) matches(t target) bool {
	return t.ThreadID == c.result.ThreadID && t.TurnID == c.turnID
}

func (c *client) handleRequest(ctx context.Context, msg message) error {
	var p struct {
		target
		ItemID, CallID, Tool, Namespace, Command, Reason, Cwd, Kind                                                      string
		Arguments, ApprovalID, GrantRoot, AdditionalPermissions, NetworkApprovalContext, ProposedNetworkPolicyAmendments json.RawMessage
	}
	if json.Unmarshal(msg.Params, &p) != nil || !c.matches(p.target) || ctx.Err() != nil {
		return c.deny(ctx, msg.ID)
	}
	var response object
	switch msg.Method {
	case "item/tool/call":
		allowed := false
		for _, spec := range c.opts.DynamicTools {
			if spec["name"] == p.Tool && spec["type"] == "function" {
				allowed = true
				break
			}
		}
		if !allowed || p.Namespace != "" || p.CallID == "" || c.calls[p.CallID] || c.opts.Tool == nil || len(p.Arguments) == 0 || p.Arguments[0] != '{' {
			return c.deny(ctx, msg.ID)
		}
		c.calls[p.CallID] = true
		c.emit("tool", p.Tool)
		text, err := c.opts.Tool(ctx, p.Tool, p.Arguments)
		if err != nil {
			text = err.Error()
		}
		response = object{"success": err == nil, "contentItems": []object{{"type": "inputText", "text": text}}}
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		decision := "decline"
		allow := c.opts.Writable && c.opts.Approve != nil && p.ItemID != "" &&
			!present(p.ApprovalID) && !present(p.AdditionalPermissions) && !present(p.GrantRoot) &&
			!present(p.NetworkApprovalContext) && !present(p.ProposedNetworkPolicyAmendments)
		request := Approval{Kind: "command", Command: p.Command, Cwd: p.Cwd, Reason: p.Reason}
		if msg.Method == "item/fileChange/requestApproval" {
			request.Kind = "fileChange"
			request.Cwd = c.opts.Cwd
			request.Command = c.changes[p.ItemID]
			delete(c.changes, p.ItemID)
		} else {
			allow = allow && (p.Kind == "" || p.Kind == "command") && c.inside(p.Cwd)
		}
		if allow && request.Command != "" && !c.calls["approval:"+p.ItemID] {
			c.calls["approval:"+p.ItemID] = true
			c.emit("status", msg.Method)
			if c.opts.Approve(ctx, request) && ctx.Err() == nil {
				decision = "accept"
			}
		}
		response = object{"decision": decision}
	default:
		return c.deny(ctx, msg.ID)
	}
	return c.send(ctx, object{"id": msg.ID, "result": response})
}

// Additional guard for approval dialogs. Actual filesystem enforcement is
// delegated to the CLI sandbox, including symlink resolution on remote hosts.
func (c *client) inside(name string) bool {
	if name == "" {
		return false
	}
	// An SSH path stays POSIX even when TermFerry runs on Windows.
	if path.IsAbs(c.opts.Cwd) {
		if !path.IsAbs(name) {
			name = path.Join(c.opts.Cwd, name)
		}
		name = path.Clean(name)
		return name == c.opts.Cwd || strings.HasPrefix(name, c.opts.Cwd+"/")
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(c.opts.Cwd, name)
	}
	rel, err := filepath.Rel(c.opts.Cwd, name)
	return err == nil && filepath.IsLocal(rel)
}

func (c *client) recordPatch(id string, raw json.RawMessage) {
	delete(c.changes, id)
	var changes []struct {
		Path string
		Kind struct {
			Move string `json:"move_path"`
		}
	}
	if len(raw) > 128<<10 || json.Unmarshal(raw, &changes) != nil || len(changes) == 0 {
		return
	}
	for _, change := range changes {
		if !c.inside(change.Path) || change.Kind.Move != "" && !c.inside(change.Kind.Move) {
			return
		}
	}
	c.changes[id] = string(raw)
}

func (c *client) notify(msg message) (bool, error) {
	var p struct {
		target
		Item                item
		Turn                turn
		ItemID, Delta, Diff string
		Changes             json.RawMessage
		Plan                []struct{ Step, Status string }
		Error               struct{ Message string }
		WillRetry           bool
		TokenUsage          struct {
			Total struct{ InputTokens, OutputTokens, TotalTokens int64 }
		}
	}
	switch msg.Method {
	case "thread/tokenUsage/updated", "turn/completed", "turn/diff/updated", "turn/plan/updated", "item/agentMessage/delta", "item/started", "item/completed", "item/fileChange/patchUpdated", "error":
	default:
		return false, nil
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return false, fmt.Errorf("invalid Codex %s notification", msg.Method)
	}
	if msg.Method == "turn/completed" {
		p.TurnID = p.Turn.ID
	}
	if !c.matches(p.target) {
		return false, nil
	}
	switch msg.Method {
	case "error":
		if p.WillRetry {
			c.emit("status", "retrying")
		} else {
			return false, fmt.Errorf("Codex: %s", p.Error.Message)
		}
	case "thread/tokenUsage/updated":
		if usage := p.TokenUsage.Total; usage.TotalTokens > 0 {
			c.emit("usage", fmt.Sprintf("Thread tokens · %d ↑ %d ↓", usage.InputTokens, usage.OutputTokens))
		}
	case "item/agentMessage/delta":
		c.emit("delta", p.Delta)
	case "turn/diff/updated":
		c.result.Diff = p.Diff
		c.emit("diff", p.Diff)
	case "turn/plan/updated":
		var lines []string
		for _, step := range p.Plan {
			lines = append(lines, "["+step.Status+"] "+step.Step)
		}
		c.emit("plan", strings.Join(lines, "\n"))
	case "item/fileChange/patchUpdated":
		c.recordPatch(p.ItemID, p.Changes)
	case "item/started":
		switch p.Item.Type {
		case "commandExecution":
			c.emit("command", p.Item.Command)
		case "fileChange":
			c.recordPatch(p.Item.ID, p.Item.Changes)
			c.emit("status", "fileChange")
		case "mcpToolCall":
			c.emit("tool", p.Item.Server+"."+p.Item.Tool)
		case "contextCompaction":
			c.emit("status", "contextCompaction")
		}
	case "item/completed":
		delete(c.changes, p.Item.ID)
		switch p.Item.Type {
		case "agentMessage":
			c.answer(p.Item)
		case "plan":
			c.emit("plan", p.Item.Text)
		case "fileChange", "commandExecution", "mcpToolCall":
			status := p.Item.Type + " " + p.Item.Status
			if p.Item.ExitCode != nil {
				status += fmt.Sprintf(" · exit %d", *p.Item.ExitCode)
			}
			c.emit("status", status)
		}
	case "turn/completed":
		c.turnID = ""
		if p.Turn.Error != nil {
			return true, fmt.Errorf("Codex: %s", p.Turn.Error.Message)
		}
		if p.Turn.Status == "interrupted" {
			return true, context.Canceled
		}
		if p.Turn.Status != "completed" {
			return true, fmt.Errorf("Codex turn: %s", p.Turn.Status)
		}
		for _, it := range p.Turn.Items {
			c.answer(it)
		}
		if strings.TrimSpace(c.result.Answer) == "" {
			return true, errors.New("Codex completed without a final answer")
		}
		return true, nil
	}
	return false, nil
}

func (c *client) answer(it item) {
	if it.Type == "agentMessage" && it.Phase != "commentary" && it.Text != "" {
		c.result.Answer = it.Text
	}
}
