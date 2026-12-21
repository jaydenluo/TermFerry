// Package localmcp implements the desktop-owned MCP STDIO transport.
package localmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

type Handler interface {
	ListTools() (any, error)
	CallTool(context.Context, string, json.RawMessage) (any, error)
}

type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve accepts newline-delimited JSON-RPC and runs calls concurrently so a
// cancellation notification can interrupt a tool awaiting desktop approval.
func Serve(ctx context.Context, reader io.Reader, writer io.Writer, handler Handler, onInitialize func(ClientInfo)) error {
	ctx, cancel := context.WithCancel(ctx)
	var calls sync.WaitGroup
	defer func() { cancel(); calls.Wait() }()
	var mu sync.Mutex
	pending := map[string]context.CancelFunc{}
	var writeMu sync.Mutex
	write := func(value any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if conn, ok := writer.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		}
		if err := json.NewEncoder(writer).Encode(value); err != nil {
			cancel()
			if closer, ok := writer.(io.Closer); ok {
				_ = closer.Close()
			}
		}
	}
	reply := func(id json.RawMessage, result any, failure *rpcError) {
		if len(id) == 0 {
			return
		}
		response := map[string]any{"jsonrpc": "2.0", "id": id}
		if failure != nil {
			response["error"] = failure
		} else {
			response["result"] = result
		}
		write(response)
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	negotiated, initialized := false, false
	for scanner.Scan() && ctx.Err() == nil {
		var req request
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.Version != "2.0" || req.Method == "" {
			reply(json.RawMessage("null"), nil, &rpcError{-32600, "Invalid request"})
			continue
		}
		if req.Method == "notifications/initialized" && len(req.ID) == 0 {
			initialized = negotiated
			continue
		}
		if req.Method == "notifications/cancelled" && len(req.ID) == 0 {
			var p struct {
				ID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &p) == nil {
				mu.Lock()
				if stop := pending[requestKey(p.ID)]; stop != nil {
					stop()
				}
				mu.Unlock()
			}
			continue
		}
		if len(req.ID) == 0 {
			continue
		}
		key := requestKey(req.ID)
		if key == "" {
			reply(json.RawMessage("null"), nil, &rpcError{-32600, "Invalid request ID"})
			continue
		}
		if req.Method == "initialize" && !negotiated {
			var p struct {
				Version string     `json:"protocolVersion"`
				Client  ClientInfo `json:"clientInfo"`
			}
			if json.Unmarshal(req.Params, &p) != nil || p.Version == "" {
				reply(req.ID, nil, &rpcError{-32602, "Invalid initialization"})
				continue
			}
			switch p.Version {
			case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
			default:
				p.Version = "2025-11-25"
			}
			negotiated = true
			if onInitialize != nil {
				onInitialize(p.Client)
			}
			reply(req.ID, map[string]any{"protocolVersion": p.Version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "TermFerry", "version": "1.0"}}, nil)
			continue
		}
		if !initialized && !(negotiated && req.Method == "ping") {
			reply(req.ID, nil, &rpcError{-32000, "Initialize first"})
			continue
		}
		switch req.Method {
		case "ping":
			reply(req.ID, map[string]any{}, nil)
		case "tools/list":
			tools, err := handler.ListTools()
			if err != nil {
				reply(req.ID, nil, &rpcError{-32000, err.Error()})
			} else {
				reply(req.ID, map[string]any{"tools": tools}, nil)
			}
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
				reply(req.ID, nil, &rpcError{-32602, "Invalid tool call"})
				continue
			}
			if len(p.Arguments) == 0 {
				p.Arguments = json.RawMessage("{}")
			}
			mu.Lock()
			if pending[key] != nil || len(pending) >= 32 {
				mu.Unlock()
				reply(req.ID, nil, &rpcError{-32000, "Request already active or too many calls"})
				continue
			}
			callCtx, stop := context.WithCancel(ctx)
			pending[key] = stop
			mu.Unlock()
			calls.Add(1)
			go func(id json.RawMessage) {
				defer calls.Done()
				defer stop()
				value, err := handler.CallTool(callCtx, p.Name, p.Arguments)
				mu.Lock()
				delete(pending, key)
				cancelled := callCtx.Err() != nil
				mu.Unlock()
				if cancelled {
					return
				}
				if err != nil {
					reply(id, toolResult(nil, err), nil)
				} else {
					reply(id, value, nil)
				}
			}(req.ID)
		default:
			reply(req.ID, nil, &rpcError{-32601, "Method not found"})
		}
	}
	return scanner.Err()
}

func requestKey(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return ""
	}
	switch id := value.(type) {
	case string:
		return "string/" + id
	case json.Number:
		if number, err := id.Int64(); err == nil {
			return fmt.Sprintf("number/%d", number)
		}
	}
	return ""
}

// Result wraps the shared tool result using MCP's text content format.
func Result(value any, failed bool) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return toolResult(nil, errors.New("Cannot encode tool result"))
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(encoded)}}, "isError": failed}
}

func toolResult(value any, err error) any {
	if err != nil {
		return map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true}
	}
	return Result(value, false)
}
