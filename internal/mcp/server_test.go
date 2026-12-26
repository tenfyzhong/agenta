package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgentaMCPServerProcess$")
	command.Env = append(os.Environ(), "AGENTA_TEST_MCP_PROCESS=1")
	client := protocol.NewClient(&protocol.Implementation{Name: "agenta-test", Version: "test"}, nil)
	session, err := client.Connect(ctx, &protocol.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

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
	if len(definition) > 400 {
		t.Fatalf("tool description grew to %d bytes", len(definition))
	}
	for _, part := range []string{"Write tasks", "approved plan", `help {topic:"plan"}`} {
		if !strings.Contains(result.Tools[0].Description, part) {
			t.Errorf("tool description is missing %q", part)
		}
	}

	for _, tc := range []struct {
		name      string
		meta      protocol.Meta
		args      string
		want      string
		wantError bool
	}{
		{
			name: "route thread A",
			meta: protocol.Meta{
				"threadId":  "thread-a",
				"sessionId": "root",
				"callId":    "call-a",
				"x-codex-turn-metadata": map[string]any{
					"thread_id": "other-thread",
				},
			},
			args: `{"method":"send","params":{"to":"worker-a","text":"first"}}`,
			want: `["thread-a","call-a","send",{"to":"worker-a","text":"first"}]`,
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
			name: "read nested thread metadata",
			meta: protocol.Meta{
				"x-codex-turn-metadata": map[string]any{"thread_id": "nested-thread"},
			},
			args: `{"method":"read","params":{"ref":"artifact"}}`,
			want: `["nested-thread","","read",{"ref":"artifact"}]`,
		},
		{
			name: "ignore model supplied identity and non string metadata",
			meta: protocol.Meta{"threadId": 42, "callId": []any{"fake"}, "sessionId": "unbound"},
			args: `{"method":"help","params":{"threadId":"fake","callId":"fake"}}`,
			want: `["","","help",{"threadId":"fake","callId":"fake"}]`,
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
			assertJSON(t, content.Text, tc.want)
			structured, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			assertJSON(t, string(structured), tc.want)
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

func TestAgentaMCPServerProcess(t *testing.T) {
	if os.Getenv("AGENTA_TEST_MCP_PROCESS") != "1" {
		return
	}
	err := Serve(t.Context(), func(_ context.Context, identity, requestID, method string, params json.RawMessage) (any, error) {
		if method == "test.fail" {
			return nil, errors.New("worker is unavailable")
		}
		return []any{identity, requestID, method, params}, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
