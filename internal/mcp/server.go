// Package mcp serves the Agenta message bus tool over MCP.
package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler receives a method call from an authenticated session. Thread and
// request identifiers are host metadata and do not grant permissions.
type Handler func(ctx context.Context, sessionID, threadID, requestID, method string, params json.RawMessage) (any, error)

type arguments struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// HTTPHandler serves the Agenta tool and owns the SDK's MCP sessions.
type HTTPHandler struct {
	server   *protocol.Server
	endpoint http.Handler
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	pending  sync.WaitGroup
}

// NewHandler creates an authenticated Streamable HTTP endpoint for 127.0.0.1.
// Resolve runs for every request. It must return nil for unrecognized tokens.
func NewHandler(resolve func(context.Context, string) Handler) *HTTPHandler {
	h := &HTTPHandler{}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.server = protocol.NewServer(&protocol.Implementation{Name: "agenta", Version: "0.1.0"}, nil)
	protocol.AddTool(h.server, &protocol.Tool{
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
	}, h.callTool)
	stream := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server {
		return h.server
	}, &protocol.StreamableHTTPOptions{
		JSONResponse:                 true,
		SessionTimeout:               time.Hour,
		MaxRequestBodyBytes:          1 << 20,
		PropagateRequestCancellation: true,
	})
	requireBearer := auth.RequireBearerToken(func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		handler := resolve(ctx, token)
		if handler == nil {
			return nil, auth.ErrInvalidToken
		}
		// The SDK checks UserID before allowing a credential to use an
		// established session. TokenInfo stays inside the server.
		digest := sha256.Sum256([]byte(token))
		return &auth.TokenInfo{
			UserID: hex.EncodeToString(digest[:]),
			Extra:  map[string]any{"handler": handler},
		}, nil
	}, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})
	h.endpoint = requireBearer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Del("WWW-Authenticate")
		stream.ServeHTTP(w, r)
	}))
	return h
}

func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != "/mcp" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil || host != "127.0.0.1" || local == nil || local.String() != r.Host {
		http.Error(w, "invalid MCP host", http.StatusForbidden)
		return
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 0 && (len(origins) != 1 || origins[0] != "http://"+r.Host) {
		http.Error(w, "invalid MCP origin", http.StatusForbidden)
		return
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	if len(r.Header.Values("Authorization")) != 1 {
		http.Error(w, "an MCP bearer credential is required", http.StatusUnauthorized)
		return
	}
	h.mu.Lock()
	if h.ctx.Err() != nil {
		h.mu.Unlock()
		http.Error(w, "MCP service is shutting down", http.StatusServiceUnavailable)
		return
	}
	h.pending.Add(1)
	h.mu.Unlock()
	defer h.pending.Done()

	ctx, done := h.requestContext(r.Context())
	defer done()
	h.endpoint.ServeHTTP(w, r.WithContext(ctx))
}

// Close cancels tool calls and closes sessions after the HTTP server has
// stopped accepting connections and closed its active connections.
func (h *HTTPHandler) Close() {
	h.mu.Lock()
	h.cancel()
	h.mu.Unlock()
	h.pending.Wait()
	for session := range h.server.Sessions() {
		_ = session.Close()
	}
}

func (h *HTTPHandler) requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(h.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (h *HTTPHandler) callTool(ctx context.Context, req *protocol.CallToolRequest, args arguments) (*protocol.CallToolResult, any, error) {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil, nil, errors.New("missing MCP authentication")
	}
	handler, _ := req.Extra.TokenInfo.Extra["handler"].(Handler)
	if handler == nil {
		return nil, nil, errors.New("missing MCP authentication")
	}
	ctx, done := h.requestContext(ctx)
	defer done()
	meta := req.Params.Meta
	requestID, _ := meta["callId"].(string)
	result, err := handler(ctx, req.Session.ID(), threadID(meta), requestID, args.Method, args.Params)
	return nil, result, err
}

func threadID(meta protocol.Meta) string {
	if id, _ := meta["threadId"].(string); id != "" {
		return id
	}
	turn, _ := meta["x-codex-turn-metadata"].(map[string]any)
	id, _ := turn["thread_id"].(string)
	return id
}
