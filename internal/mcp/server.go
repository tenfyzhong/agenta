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
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tenfyzhong/agenta/internal/origin"
)

// Handler receives a method call from an authenticated session. Thread and
// request identifiers are host metadata and do not grant permissions.
type Handler func(ctx context.Context, call Call) (any, error)

// Call separates the tool arguments from identifiers supplied by the host.
type Call struct {
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Workspace string          `json:"workspace,omitempty"`

	SessionID, ThreadID, RequestID string `json:"-"`
	NativeSession                  string `json:"-"` // Additional display metadata, independent of thread routing.
	SessionTitle                   string `json:"-"`
	MainAgent                      string `json:"-"`
	Antigravity                    bool   `json:"-"`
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

const (
	serverInstructions = `Use the agenta tool for delegation to agents/CLIs (codex, claude/Claude Code, agy/Antigravity, opencode, pi, omp) or configured roles/workers, even without mentioning Agenta. Delegate through agenta instead of launching CLIs in the shell. Pass absolute workspace. Discover roles.list and workers.list. For long work and writes call help {topic:"plan"}, use plan.prepare, write Markdown locally, then plan.create. Approve writes only after user agreement. Delegate by plan_ref and task_key. On wake receive, collect by batch, read full evidence as needed and ack processed results.`
	toolDescription    = `Delegate work to other coding agents/CLIs (codex, claude/Claude Code, agy/Antigravity, opencode, pi, omp) or configured roles/workers. Use whenever the user asks another agent, CLI, role, or worker to handle a task, even without naming Agenta. Pass absolute workspace. Discover templates with roles.list and workers.list. delegate uses role/worker/agent, short English title/tasks[].title, and root team_title,session_title?. Write tasks auto-rebase with an approved plan (help {topic:"plan"}).`
)

// NewHandler creates an authenticated Streamable HTTP endpoint for 127.0.0.1.
// Resolve runs for every request. It must return nil for unrecognized tokens.
func NewHandler(resolve func(context.Context, string) Handler) *HTTPHandler {
	h := &HTTPHandler{}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.server = protocol.NewServer(
		&protocol.Implementation{Name: "agenta", Version: "0.1.0"},
		&protocol.ServerOptions{Instructions: serverInstructions},
	)
	protocol.AddTool(h.server, &protocol.Tool{
		Name:        "agenta",
		Description: toolDescription,
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "method": {"type": "string", "minLength": 1},
    "workspace": {"type": "string"},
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

func mainAgent(antigravity, codexTurn bool, session *protocol.ServerSession) string {
	switch {
	case antigravity:
		return "Antigravity"
	case codexTurn:
		return "Codex"
	}
	params := session.InitializeParams()
	if params == nil || params.ClientInfo == nil {
		return ""
	}
	// Display known host labels without exposing arbitrary client names.
	switch strings.ToLower(strings.TrimSpace(params.ClientInfo.Name)) {
	case "codex", "codex-cli", "codex-app", "codex-mcp-client":
		return "Codex"
	case "antigravity", "antigravity-cli", "agy":
		return "Antigravity"
	case "claude", "claude-code", "claude code":
		return "Claude Code"
	case "opencode", "open code":
		return "OpenCode"
	case "pi", "pi-coding-agent":
		return "Pi"
	case "omp", "oh-my-pi":
		return "OMP"
	default:
		return ""
	}
}

func (h *HTTPHandler) callTool(ctx context.Context, req *protocol.CallToolRequest, call Call) (*protocol.CallToolResult, any, error) {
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
	turn, _ := meta["x-codex-turn-metadata"].(map[string]any)
	codexThread, _ := turn["thread_id"].(string)
	codexTitle, _ := turn["thread_title"].(string)
	codexWorkspace, _ := turn["cwd"].(string)
	call.SessionID = req.Session.ID()
	call.RequestID, _ = meta["callId"].(string)
	call.Antigravity = req.Extra.Header.Get("X-Agenta-Host") == "antigravity"
	call.MainAgent = mainAgent(call.Antigravity, codexThread != "" || codexTitle != "" || codexWorkspace != "", req.Session)
	call.ThreadID, _ = meta["threadId"].(string)
	if call.ThreadID == "" {
		call.ThreadID, _ = meta["conversationId"].(string)
	}
	if call.ThreadID == "" {
		call.ThreadID = codexThread
	}
	if id, _ := meta["ai.opencode/sessionID"].(string); call.ThreadID == "" && origin.ValidOpenCodeID(id) &&
		(call.MainAgent == "" || call.MainAgent == "OpenCode") {
		call.MainAgent, call.NativeSession = "OpenCode", id
	}
	call.SessionTitle, _ = meta["threadTitle"].(string)
	if call.SessionTitle == "" {
		call.SessionTitle, _ = meta["conversationTitle"].(string)
	}
	if call.SessionTitle == "" {
		call.SessionTitle = codexTitle
	}
	if call.Workspace == "" {
		call.Workspace, _ = meta["cwd"].(string)
	}
	if call.Workspace == "" {
		call.Workspace = codexWorkspace
	}
	result, err := handler(ctx, call)
	return nil, result, err
}
