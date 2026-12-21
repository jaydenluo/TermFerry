package aimodel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

type response struct {
	usage           Usage
	text, reasoning string
	id, name, args  string
	toolFinished    bool
}

type delta struct {
	Usage     counts `json:"usage"`
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content"`
	Calls     []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type frame struct {
	Usage  counts          `json:"usage"`
	Prompt *int64          `json:"prompt_eval_count"`
	Eval   *int64          `json:"eval_count"`
	Error  json.RawMessage `json:"error"`
	// OpenAI Chat Completions
	Choices []struct {
		Delta  delta  `json:"delta"`
		Finish string `json:"finish_reason"`
	} `json:"choices"`
	// Ollama
	Message    delta  `json:"message"`
	Done       bool   `json:"done"`
	DoneReason string `json:"done_reason"`
	// Anthropic Messages
	Type  string `json:"type"`
	Index int    `json:"index"`
	Block struct {
		Type, ID, Name string
		Input          json.RawMessage
	} `json:"content_block"`
	Delta struct {
		Text    string `json:"text"`
		Partial string `json:"partial_json"`
		Reason  string `json:"stop_reason"`
	} `json:"delta"`
}

func readStream(r io.Reader, provider string, observe ...func(string)) (response, error) {
	var out response
	// A rejected or interrupted answer must never expose partial text or
	// tool arguments. Keep any provider accounting received before the error.
	failed := func(err error) (response, error) {
		return response{usage: out.usage}, err
	}
	var incomplete bool
	var anthropicStart counts
	var toolIndex int
	var toolBlockClosed bool
	// Bound both frame size and total input.
	scanner := bufio.NewScanner(io.LimitReader(r, 1<<20))
	scanner.Buffer(nil, 128<<10)
	var event []byte
	lastText := ""
	for scanner.Scan() {
		line := scanner.Bytes()
		if provider != "ollama" {
			if len(line) > 0 {
				if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
					event = append(event, bytes.TrimSpace(data)...)
					event = append(event, '\n')
				}
				continue
			}
			line = bytes.TrimSpace(event)
			event = nil
			if string(line) == "[DONE]" && provider != "anthropic" {
				if incomplete {
					return failed(errStream)
				}
				return out, nil
			}
		}
		if len(line) == 0 {
			continue
		}
		var f frame
		if json.Unmarshal(line, &f) != nil {
			return failed(errStream)
		}
		if provider == "anthropic" && f.Type == "message_start" {
			anthropicStart = f.Message.Usage
		}
		out.usage.record(f, provider, anthropicStart)
		if incomplete {
			// OpenAI sends usage in a separate frame after finish_reason.
			return failed(errStream)
		}
		if f.Type == "error" || len(f.Error) > 0 && string(f.Error) != "null" {
			// Do not surface provider bodies: they can echo request credentials.
			var info struct {
				Type string
				Code any
			}
			_ = json.Unmarshal(f.Error, &info)
			switch info.Type {
			case "authentication_error", "permission_error":
				return failed(errAuth)
			case "rate_limit_error":
				return failed(errLimit)
			}
			switch info.Code {
			case "invalid_api_key", float64(401), float64(403):
				return failed(errAuth)
			case "rate_limit_exceeded", float64(429):
				return failed(errLimit)
			}
			return failed(errStream)
		}
		switch provider {
		case "anthropic":
			switch f.Type {
			case "content_block_start":
				if f.Block.Type == "tool_use" {
					if out.name != "" || f.Block.Name == "" || string(f.Block.Input) != "{}" {
						return failed(ErrTools)
					}
					out.name, out.id = f.Block.Name, f.Block.ID
					toolIndex = f.Index
				}
			case "content_block_delta":
				out.text += f.Delta.Text
				if f.Delta.Partial != "" && (out.name == "" || f.Index != toolIndex || toolBlockClosed) {
					return failed(ErrTools)
				}
				out.args += f.Delta.Partial
			case "content_block_stop":
				toolBlockClosed = toolBlockClosed || out.name != "" && f.Index == toolIndex
			case "message_delta":
				if f.Delta.Reason == "max_tokens" || f.Delta.Reason == "refusal" {
					return failed(errStream)
				}
				out.toolFinished = f.Delta.Reason == "tool_use" && toolBlockClosed
			case "message_stop":
				if out.name != "" && out.args == "" {
					out.args = "{}"
				}
				return out, nil
			}
		case "ollama":
			if err := out.merge(f.Message, true); err != nil {
				return failed(err)
			}
			if f.DoneReason != "" && f.DoneReason != "stop" {
				return failed(errStream)
			}
			if f.Done {
				out.toolFinished = out.name != ""
				return out, nil
			}
		default:
			if len(f.Choices) > 1 {
				return failed(errStream)
			}
			if len(f.Choices) == 1 {
				c := f.Choices[0]
				if out.toolFinished {
					return failed(ErrTools)
				}
				if c.Finish == "length" || c.Finish == "content_filter" {
					if out.usage.Measured {
						return failed(errStream)
					}
					incomplete = true
					continue
				}
				if err := out.merge(c.Delta, false); err != nil {
					return failed(err)
				}
				out.toolFinished = c.Finish == "tool_calls"
			}
		}
		if len(observe) > 0 && observe[0] != nil && !incomplete && out.name == "" && out.args == "" && out.text != lastText {
			lastText = out.text
			observe[0](out.text)
		}
	}
	// EOF without a protocol terminator may be a partial tool request.
	return failed(errStream)
}

func (out *response) merge(d delta, ollama bool) error {
	// Multiple calls in one delta cannot be interpreted as fragments of
	// one call, even if the provider omitted their indices.
	if len(d.Calls) > 1 {
		return ErrTools
	}
	out.text += d.Content
	out.reasoning += d.Reasoning
	for _, call := range d.Calls {
		if call.Index != 0 || (out.id != "" && call.ID != "") || (ollama && (out.name != "" || call.Function.Name == "")) ||
			(call.ID == "" && call.Function.Name == "" && len(call.Function.Arguments) == 0) {
			return ErrTools
		}
		out.name += call.Function.Name
		out.id += call.ID
		if len(call.Function.Arguments) == 0 {
			continue
		}
		if ollama {
			out.args += string(call.Function.Arguments)
			continue
		}
		var part string
		if json.Unmarshal(call.Function.Arguments, &part) != nil || strings.TrimSpace(string(call.Function.Arguments)) == "null" {
			return ErrTools
		}
		out.args += part
	}
	return nil
}
