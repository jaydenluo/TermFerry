package aimodel

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

const agentToolName = "run_tool"

var ErrInvalidCall = errors.New("模型返回了无效或未完成的工具调用")
var ErrEmptyResponse = errors.New("模型已结束响应，但没有返回正文或工具调用")
var toolCallID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type AgentCall struct {
	ID, Arguments, Reasoning string
}

type AgentExchange struct {
	Call   AgentCall
	Result string
	Failed bool
}

// WithPlanOutput requests a structured, non-executing plan from Ollama.
func (c Config) WithPlanOutput() Config {
	c.planOutput = true
	return c
}

// WithDiagnosisSummary requests structured output for evidence already collected locally.
func (c Config) WithDiagnosisSummary(count int) Config {
	c.summaryEvidence = min(max(count, 1), 16)
	c.maxOutput = outputLimit
	return c
}

type AgentTurn struct {
	Text string
	Call *AgentCall
}

type AgentCatalog map[string]struct {
	Handles    []string
	Parameters map[string]any
}

// RunAgentTurn reads a complete protocol turn before returning any call.
// The service authorizes and executes the call outside the transport.
func RunAgentTurn(ctx context.Context, cfg Config, key, instructions, prompt string, tools bool, previous *AgentExchange, images []AgentImage, meter Meter, observe ...func(string)) (AgentTurn, error) {
	return RunAgentTurnWithCatalog(ctx, cfg, key, instructions, prompt, tools, nil, previous, images, meter, observe...)
}

func RunAgentTurnWithCatalog(ctx context.Context, cfg Config, key, instructions, prompt string, tools bool, catalog AgentCatalog, previous *AgentExchange, images []AgentImage, meter Meter, observe ...func(string)) (AgentTurn, error) {
	if err := cfg.Validate(); err != nil {
		return AgentTurn{}, err
	}
	if meter == nil {
		return AgentTurn{}, errors.New("缺少模型预算策略")
	}
	if tools && !cfg.Tools {
		return AgentTurn{}, ErrTools
	}
	if tools {
		cfg.maxOutput = agentOutputLimit
	}
	messages := []object{agentUserMessage(cfg.Provider, prompt, images)}
	if previous != nil {
		messages = append(messages, agentExchangeMessages(cfg.Provider, *previous)...)
	}
	var definition *toolDefinition
	if tools {
		definition = &toolDefinition{agentToolName, "Run exactly one tool from resources. Use the listed inputs for that tool.", object{
			"type": "object",
			"properties": object{
				"name":      object{"type": "string", "description": "Exact tool name listed for this resource"},
				"resource":  object{"type": "string", "description": "Exact handle (key in resources), not a database or server name"},
				"peer":      object{"type": "string", "description": "Only for paired tools, the other handle"},
				"arguments": object{"type": "object", "description": "Nested JSON object matching inputs[name]. Use {} for no parameters."},
				"remaining": object{"type": "array", "items": object{"type": "string"}},
				"verify":    object{"type": "string", "description": "Evidence ID of the action this read verifies"},
			},
			"required": []string{"name", "resource", "arguments"}, "additionalProperties": false,
		}}
		if len(catalog) > 0 {
			var names, handles []string
			for name, entry := range catalog {
				names = append(names, name)
				handles = append(handles, entry.Handles...)
			}
			slices.Sort(names)
			slices.Sort(handles)
			props := definition.schema["properties"].(object)
			props["name"].(object)["enum"] = names
			props["resource"].(object)["enum"] = slices.Compact(handles)
			var variants []object
			for _, name := range names {
				entry := catalog[name]
				slices.Sort(entry.Handles)
				params := entry.Parameters
				if params == nil {
					params = object{"type": "object"}
				}
				variants = append(variants, object{"properties": object{
					"name": object{"enum": []string{name}}, "resource": object{"enum": entry.Handles}, "arguments": params,
				}})
			}
			// Ollama's tool protocol accepts a flat parameter object.
			if cfg.Provider != "ollama" {
				definition.schema["anyOf"] = variants
			}
		}
	}
	out, err := requestMessages(ctx, cfg, key, messages, instructions, definition, meter, observe...)
	if err != nil {
		if errors.Is(err, ErrTools) {
			return AgentTurn{}, ErrInvalidCall
		}
		return AgentTurn{}, err
	}
	if out.name == "" && out.id == "" && out.args == "" && !out.toolFinished {
		if strings.TrimSpace(out.text) == "" {
			return AgentTurn{}, ErrEmptyResponse
		}
		return AgentTurn{Text: out.text}, nil
	}
	if !tools || !out.toolFinished || out.name != agentToolName ||
		(cfg.Provider != "ollama" && !toolCallID.MatchString(out.id)) || len(out.args) > 16<<10 {
		return AgentTurn{}, ErrInvalidCall
	}
	return AgentTurn{Call: &AgentCall{ID: out.id, Arguments: out.args, Reasoning: out.reasoning}}, nil
}

func agentExchangeMessages(provider string, previous AgentExchange) []object {
	call := previous.Call
	assistant := object{"role": "assistant"}
	result := object{"role": "tool", "content": previous.Result}
	arguments := json.RawMessage(call.Arguments)
	switch provider {
	case "anthropic":
		assistant["content"] = []object{{"type": "tool_use", "id": call.ID, "name": agentToolName, "input": arguments}}
		result = object{"role": "user", "content": []object{{
			"type": "tool_result", "tool_use_id": call.ID, "content": previous.Result, "is_error": previous.Failed,
		}}}
	case "ollama":
		assistant["tool_calls"] = []object{{"function": object{"name": agentToolName, "arguments": arguments}}}
		result["tool_name"] = agentToolName
	default:
		assistant["tool_calls"] = []object{{
			"type": "function", "id": call.ID, "function": object{"name": agentToolName, "arguments": call.Arguments},
		}}
		if call.Reasoning != "" {
			assistant["reasoning_content"] = call.Reasoning
		}
		result["tool_call_id"] = call.ID
	}
	return []object{assistant, result}
}
