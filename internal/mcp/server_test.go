package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport string

type testHostHeader struct{}

func (token bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(token))
	if host, ok := req.Context().Value(testHostHeader{}).(string); ok {
		req.Header.Set("X-Agenta-Host", host)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func connect(t *testing.T, ctx context.Context, endpoint, token string) *protocol.ClientSession {
	t.Helper()
	return connectAs(t, ctx, endpoint, token, "agenta-test")
}

func connectAs(t *testing.T, ctx context.Context, endpoint, token, clientName string) *protocol.ClientSession {
	t.Helper()
	client := protocol.NewClient(&protocol.Implementation{Name: clientName, Version: "test"}, nil)
	session, err := client.Connect(ctx, &protocol.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearerTransport(token)},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

const validToken = "local-test-token"

func TestStreamableHTTPTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	handler := NewHandler(func(_ context.Context, token string) Handler {
		if token != validToken {
			return nil
		}
		return func(_ context.Context, call Call) (any, error) {
			if call.Method == "test.fail" {
				return nil, errors.New("worker is unavailable")
			}
			return []any{call.SessionID, call.SessionTitle, call.Antigravity, call.ThreadID, call.RequestID, call.Method, call.Params}, nil
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(handler.Close)
	session := connect(t, ctx, server.URL+"/mcp", validToken)
	if session.ID() == "" {
		t.Fatal("missing MCP session ID")
	}

	if initResult := session.InitializeResult(); initResult == nil {
		t.Fatal("missing MCP initialize result")
	} else {
		instructions := initResult.Instructions
		t.Logf("Advertised instructions: %s", instructions)
		if len(instructions) > 640 {
			t.Fatalf("server instructions grew to %d bytes", len(instructions))
		}
		for _, part := range []string{
			"agenta", "codex", "claude", "Claude Code", "agy", "Antigravity",
			"opencode", "pi, omp", "without mentioning Agenta", "shell",
			"roles.list", "workers.list", "workspace", "plan.prepare", "collect", "ack", `help {topic:"plan"}`,
		} {
			if !strings.Contains(instructions, part) {
				t.Errorf("server instructions are missing %q", part)
			}
		}
	}

	result, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "agenta" {
		t.Fatalf("tools = %+v, want only agenta", result.Tools)
	}

	definition, err := json.Marshal(result.Tools[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Advertised definition: %s", definition)
	if len(definition) > 760 {
		t.Fatalf("tool description grew to %d bytes", len(definition))
	}
	for _, part := range []string{
		"Delegate", "codex", "claude", "Claude Code", "agy", "Antigravity",
		"opencode", "pi, omp", "roles/workers", "without naming Agenta",
		"workspace", "absolute", "roles.list", "workers.list", "delegate",
		"role/worker/agent", "short English title", "tasks[].title",
		"session_title", "team_title", "Write tasks", "auto-rebase",
		"approved plan", `help {topic:"plan"}`,
	} {
		if !strings.Contains(result.Tools[0].Description, part) {
			t.Errorf("tool description is missing %q", part)
		}
	}

	for _, tc := range []struct {
		name, args, want, host, title string
		meta                          protocol.Meta
		antigravity, wantError        bool
	}{
		{
			name: "route thread A",
			meta: protocol.Meta{
				"threadId":          "thread-a",
				"threadTitle":       "Thread A",
				"conversationId":    "other-conversation",
				"conversationTitle": "Other conversation",
				"sessionId":         "root",
				"callId":            "call-a",
				"x-codex-turn-metadata": map[string]any{
					"thread_id":    "other-thread",
					"thread_title": "Other thread",
				},
			},
			args:  `{"method":"send","params":{"to":"worker-a","text":"first"}}`,
			want:  `["thread-a","call-a","send",{"to":"worker-a","text":"first"}]`,
			title: "Thread A",
		},
		{
			name: "read Antigravity host and conversation",
			meta: protocol.Meta{
				"conversationId":    "antigravity-id",
				"conversationTitle": "Query performance review 🚀",
			},
			args:        `{"method":"read","params":{"ref":"team"}}`,
			want:        `["antigravity-id","","read",{"ref":"team"}]`,
			host:        "antigravity",
			title:       "Query performance review 🚀",
			antigravity: true,
		},
		{
			name: "route thread B on same connection",
			meta: protocol.Meta{"threadId": "thread-b", "sessionId": "root", "callId": "call-b"},
			args: `{"method":"receive","params":{"wait_ms":50}}`,
			want: `["thread-b","call-b","receive",{"wait_ms":50}]`,
		},
		{
			name: "default omitted params to an empty object",
			args: `{"method":"help"}`,
			want: `["","","help",{}]`,
		},
		{
			name: "OpenCode metadata leaves routing unchanged",
			meta: protocol.Meta{"ai.opencode/sessionID": "ses_123abc"},
			args: `{"method":"read","params":{"ref":"team"}}`,
			want: `["","","read",{"ref":"team"}]`,
		},
		{
			name: "read nested thread metadata",
			meta: protocol.Meta{
				"x-codex-turn-metadata": map[string]any{"thread_id": "nested-thread", "thread_title": "Saved Codex title"},
			},
			args:  `{"method":"read","params":{"ref":"artifact"}}`,
			want:  `["nested-thread","","read",{"ref":"artifact"}]`,
			title: "Saved Codex title",
		},
		{
			name: "ignore model supplied identity and non string metadata",
			meta: protocol.Meta{
				"threadId": 42, "callId": []any{"fake"}, "sessionId": "unbound",
				"threadTitle": false, "conversationId": 7, "conversationTitle": 5.0,
			},
			host: "Antigravity",
			args: `{"method":"help","params":{"threadId":"fake","callId":"fake","threadTitle":"fake","antigravity":true}}`,
			want: `["","","help",{"threadId":"fake","callId":"fake","threadTitle":"fake","antigravity":true}]`,
		},
		{
			name: "workspace is separate from method params",
			args: `{"workspace":"/example","method":"read","params":{"ref":"team"}}`,
			want: `["","","read",{"ref":"team"}]`,
		},
		{
			name:      "reject extra envelope field",
			args:      `{"method":"help","params":{},"threadId":"fake"}`,
			wantError: true,
		},
		{
			name:      "reject missing method",
			args:      `{"params":{}}`,
			wantError: true,
		},
		{
			name:      "reject nonobject params",
			args:      `{"method":"help","params":[]}`,
			wantError: true,
		},
		{
			name:      "reject explicit null params",
			args:      `{"method":"help","params":null}`,
			wantError: true,
		},
		{
			name:      "show domain error as tool error",
			args:      `{"method":"test.fail","params":{}}`,
			want:      "worker is unavailable",
			wantError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(ctx, testHostHeader{}, tc.host)
			result, err := session.CallTool(ctx, &protocol.CallToolParams{
				Name:      "agenta",
				Meta:      tc.meta,
				Arguments: json.RawMessage(tc.args),
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tc.wantError {
				t.Fatalf("IsError = %v, want %v (content %+v)", result.IsError, tc.wantError, result.Content)
			}
			if len(result.Content) != 1 {
				t.Fatalf("content = %+v, want one text entry", result.Content)
			}
			content, ok := result.Content[0].(*protocol.TextContent)
			if !ok {
				t.Fatalf("content type = %T, want TextContent", result.Content[0])
			}
			if tc.wantError {
				if tc.want != "" && content.Text != tc.want {
					t.Errorf("tool error = %q, want %q", content.Text, tc.want)
				}
				return
			}
			metadataJSON, _ := json.Marshal([]any{session.ID(), tc.title, tc.antigravity})
			want := strings.TrimSuffix(string(metadataJSON), "]") + "," + tc.want[1:]
			assertJSON(t, content.Text, want)
			structured, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			assertJSON(t, string(structured), want)
		})
	}
}

func TestMainAgentFromMCPHost(t *testing.T) {
	handler := NewHandler(func(_ context.Context, token string) Handler {
		if token != validToken {
			return nil
		}
		return func(_ context.Context, call Call) (any, error) {
			return map[string]string{"agent": call.MainAgent, "native": call.NativeSession}, nil
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(handler.Close)

	codexMeta := protocol.Meta{"x-codex-turn-metadata": map[string]any{"thread_id": "codex-thread"}}
	for _, tc := range []struct {
		name, client, host, want, native string
		meta                             protocol.Meta
	}{
		{name: "Antigravity header takes priority", client: "codex", host: "antigravity", meta: codexMeta, want: "Antigravity"},
		{name: "Codex turn takes priority", client: "claude-code", meta: codexMeta, want: "Codex"},
		{name: "Codex client", client: "codex-cli", want: "Codex"},
		{name: "Antigravity client", client: "Antigravity", want: "Antigravity"},
		{name: "Claude Code client", client: "Claude Code", want: "Claude Code"},
		{name: "OpenCode client", client: "opencode", want: "OpenCode"},
		{name: "OpenCode client metadata", client: "generic", meta: protocol.Meta{"ai.opencode/sessionID": "ses_123abc"}, want: "OpenCode", native: "ses_123abc"},
		{name: "unrelated metadata", client: "generic", meta: protocol.Meta{"ai.opencode/sessionID": "../other"}},
		{name: "Pi client", client: "pi-coding-agent", want: "Pi"},
		{name: "OMP client", client: "oh-my-pi", want: "OMP"},
		{name: "unknown client", client: "codex-wrapper", meta: protocol.Meta{"threadId": "unrelated-thread"}},
		{name: "invalid turn metadata", client: "unrelated", meta: protocol.Meta{"x-codex-turn-metadata": map[string]any{"thread_id": 42}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			session := connectAs(t, ctx, server.URL+"/mcp", validToken, tc.client)
			result, err := session.CallTool(context.WithValue(ctx, testHostHeader{}, tc.host), &protocol.CallToolParams{
				Name:      "agenta",
				Meta:      tc.meta,
				Arguments: json.RawMessage(`{"method":"read","params":{"ref":"team","main_agent":"forged"}}`),
			})
			if err != nil || result.IsError {
				t.Fatalf("call failed: %+v, %v", result, err)
			}
			if len(result.Content) != 1 {
				t.Fatalf("content = %+v, want one result", result.Content)
			}
			got, ok := result.Content[0].(*protocol.TextContent)
			if !ok {
				t.Fatalf("content type = %T, want TextContent", result.Content[0])
			}
			want, _ := json.Marshal(map[string]string{"agent": tc.want, "native": tc.native})
			assertJSON(t, got.Text, string(want))
		})
	}
}

func assertJSON(t *testing.T, got, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(got), &gotValue); err != nil {
		t.Fatalf("invalid JSON in tool result %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(gotValue)
	wantJSON, _ := json.Marshal(wantValue)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("JSON result = %s, want %s", gotJSON, wantJSON)
	}
}

func TestHTTPTrustBoundary(t *testing.T) {
	var revoked atomic.Bool
	handler := NewHandler(func(_ context.Context, token string) Handler {
		if token == validToken && revoked.Load() {
			return nil
		}
		switch token {
		case validToken, "different-test-token":
			return func(_ context.Context, call Call) (any, error) {
				return call.SessionID, nil
			}
		}
		return nil
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(handler.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	endpoint := server.URL + "/mcp"
	session := connect(t, ctx, endpoint, validToken)
	second := connect(t, ctx, endpoint, validToken)
	if second.ID() == session.ID() {
		t.Fatal("two connections using the same credential share an MCP session")
	}

	for _, tc := range []struct {
		name       string
		httpMethod string
		path       string
		host       string
		origins    []string
		tokens     []string
		body       string
		chunked    bool
		revoke     bool
		want       int
	}{
		{name: "missing token", want: http.StatusUnauthorized},
		{name: "unknown token", tokens: []string{"unknown"}, want: http.StatusUnauthorized},
		{name: "revoked token", tokens: []string{validToken}, revoke: true, want: http.StatusUnauthorized},
		{name: "duplicate authorization", tokens: []string{validToken, validToken}, want: http.StatusUnauthorized},
		{name: "session replay on POST", tokens: []string{"different-test-token"}, want: http.StatusForbidden},
		{name: "session replay on GET", httpMethod: http.MethodGet, tokens: []string{"different-test-token"}, want: http.StatusForbidden},
		{name: "session replay on DELETE", httpMethod: http.MethodDelete, tokens: []string{"different-test-token"}, want: http.StatusForbidden},
		{name: "foreign Host", host: "example.com", tokens: []string{validToken}, want: http.StatusForbidden},
		{name: "wrong port", host: "127.0.0.1:1", tokens: []string{validToken}, want: http.StatusForbidden},
		{name: "foreign Origin", origins: []string{"https://example.com"}, tokens: []string{validToken}, want: http.StatusForbidden},
		{name: "empty Origin", origins: []string{""}, tokens: []string{validToken}, want: http.StatusForbidden},
		{name: "duplicate Origin", origins: []string{server.URL, server.URL}, tokens: []string{validToken}, want: http.StatusForbidden},
		{name: "other path", path: "/sse", tokens: []string{validToken}, want: http.StatusNotFound},
		{name: "credential in URL", path: "/mcp?token=" + validToken, want: http.StatusNotFound},
		{name: "oversized body", tokens: []string{validToken}, body: strings.Repeat(" ", 1<<20+1), want: http.StatusRequestEntityTooLarge},
		{name: "oversized chunked body", tokens: []string{validToken}, body: strings.Repeat(" ", 1<<20+1), chunked: true, want: http.StatusRequestEntityTooLarge},
		{name: "allowed Origin", origins: []string{server.URL}, tokens: []string{validToken}, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revoked.Store(tc.revoke)
			defer revoked.Store(false)
			method, path, body := tc.httpMethod, tc.path, tc.body
			if method == "" {
				method = http.MethodPost
			}
			if path == "" {
				path = "/mcp"
			}
			if body == "" && method == http.MethodPost {
				body = `{"jsonrpc":"2.0","id":"boundary-test","method":"ping"}`
			}
			req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.chunked {
				req.ContentLength = -1
			}
			if tc.host != "" {
				req.Host = tc.host
			}
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mcp-Session-Id", session.ID())
			for _, token := range tc.tokens {
				req.Header.Add("Authorization", "Bearer "+token)
			}
			for _, origin := range tc.origins {
				req.Header.Add("Origin", origin)
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusOK && resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", resp.Header.Get("Content-Type"))
			}
		})
	}
}

func TestCloseCancelsPendingToolCalls(t *testing.T) {
	started, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	handler := NewHandler(func(_ context.Context, token string) Handler {
		if token != validToken {
			return nil
		}
		return func(ctx context.Context, call Call) (any, error) {
			if call.Method == "receive" {
				started <- struct{}{}
				<-ctx.Done()
				ended <- struct{}{}
				return nil, ctx.Err()
			}
			return call.SessionID, nil
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(handler.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	endpoint := server.URL + "/mcp"
	first := connect(t, ctx, endpoint, validToken)
	second := connect(t, ctx, endpoint, validToken)
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()

	call := func(ctx context.Context, session *protocol.ClientSession, method string) (*protocol.CallToolResult, error) {
		return session.CallTool(ctx, &protocol.CallToolParams{
			Name:      "agenta",
			Arguments: map[string]any{"method": method},
		})
	}
	wait := func(ch <-chan struct{}, description string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", description)
		}
	}
	pending := func(ctx context.Context, session *protocol.ClientSession) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = call(ctx, session, "receive")
		}()
		wait(started, "long poll to start")
		return done
	}

	cancelled := pending(callCtx, first)
	cancelCall()
	wait(cancelled, "client cancellation")
	wait(ended, "server cancellation")
	result, err := call(ctx, second, "help")
	if err != nil || result.IsError || result.StructuredContent != second.ID() {
		t.Fatalf("independent session response = %+v, %v", result, err)
	}
	closed := pending(ctx, second)
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		handler.Close()
	}()
	wait(ended, "shutdown cancellation")
	wait(shutdown, "handler shutdown")
	wait(closed, "client request to finish after shutdown")
}
