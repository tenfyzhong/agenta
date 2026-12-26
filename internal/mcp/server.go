// Package mcp serves the Agenta message bus tool over MCP.
package mcp

import (
	"context"
	"encoding/json"
	"errors"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler receives a method call with optional host metadata and method-specific
// parameters. The metadata is for correlation and does not grant permissions.
type Handler func(ctx context.Context, identity, requestID, method string, params json.RawMessage) (any, error)

type arguments struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// Serve exposes the Agenta tool over standard input and output.
func Serve(ctx context.Context, handler Handler) error {
	if handler == nil {
		return errors.New("MCP handler is required")
	}
	server := protocol.NewServer(&protocol.Implementation{Name: "agenta", Version: "0.1.0"}, nil)
	protocol.AddTool(server, &protocol.Tool{
		Name:        "agenta",
		Description: `Coordinate agents via Agenta. Use delegate {agent, task}, send {to, text}, receive {}, read {ref}, or help {topic}. Write tasks need an approved plan. See help {topic:"plan"}.`,
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "method": {"type": "string", "minLength": 1},
    "params": {"type": "object", "default": {}}
  },
  "required": ["method"],
  "additionalProperties": false
}`),
	}, func(ctx context.Context, req *protocol.CallToolRequest, args arguments) (*protocol.CallToolResult, any, error) {
		meta := req.Params.Meta
		requestID, _ := meta["callId"].(string)
		result, err := handler(ctx, threadID(meta), requestID, args.Method, args.Params)
		return nil, result, err
	})
	return server.Run(ctx, &protocol.StdioTransport{})
}

func threadID(meta protocol.Meta) string {
	if id, _ := meta["threadId"].(string); id != "" {
		return id
	}
	turn, _ := meta["x-codex-turn-metadata"].(map[string]any)
	id, _ := turn["thread_id"].(string)
	return id
}
