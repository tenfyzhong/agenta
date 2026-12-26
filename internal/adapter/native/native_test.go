package native

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

const testMCPURL = "http://127.0.0.1:47331/mcp"

func TestCommandStartsNativeTUI(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	const binary = "/a path/agenta"
	const prompt = "Agenta delivery abc123. Read the task."
	for _, tc := range []struct {
		provider string
		mode     string
		want     []string
	}{
		{"codex", "read", []string{"codex", "--sandbox", "read-only", prompt}},
		{"codex", "write", []string{"codex", "--sandbox", "workspace-write", prompt}},
		{"claude", "read", []string{"claude", "--permission-mode", "plan", prompt}},
		{"claude", "write", []string{"claude", "--permission-mode", "manual", prompt}},
		{"agy", "read", []string{"agy", "--mode", "plan", "--sandbox", "--prompt-interactive", prompt}},
		{"antigravity", "write", []string{"agy", "--prompt-interactive", prompt}},
	} {
		t.Run(tc.provider+"/"+tc.mode, func(t *testing.T) {
			argv, err := Command(tc.provider, binary, prompt, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			var present []string
			for _, value := range argv {
				if slices.Contains(tc.want, value) {
					present = append(present, value)
				}
			}
			if !slices.Equal(present, tc.want) || argv[0] != tc.want[0] {
				t.Fatalf("unexpected argv: %q", argv)
			}
			for _, flag := range []string{"--print", "--dangerously-bypass-hook-trust", "--dangerously-skip-permissions"} {
				if slices.Contains(argv, flag) {
					t.Fatalf("unsafe or non-interactive flag in %q", argv)
				}
			}
		})
	}
}

func TestCommandScopesNativeHooks(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	const binary = "/work with 'quotes'/agenta"
	command, err := Command("claude", binary, "Agenta delivery a1.", "write")
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	i := slices.Index(command, "--settings")
	if i < 0 || json.Unmarshal([]byte(command[i+1]), &settings) != nil {
		t.Fatalf("missing inline settings in %q", command)
	}
	for _, name := range []string{"UserPromptSubmit", "Stop", "StopFailure", "SessionEnd"} {
		if got := settings.Hooks[name]; len(got) != 1 || len(got[0].Hooks) != 1 ||
			got[0].Hooks[0].Type != "command" || !strings.Contains(got[0].Hooks[0].Command, `'/work with '\''quotes'\''/agenta' hook claude`) {
			t.Errorf("invalid %s hook: %#v", name, got)
		}
	}
	command, err = Command("codex", binary, "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hooks.UserPromptSubmit=", "hooks.Stop=", "hooks.Interrupt=", "hooks.SessionEnd="} {
		if !slices.ContainsFunc(command, func(arg string) bool { return strings.HasPrefix(arg, key) }) {
			t.Errorf("missing %s in %q", key, command)
		}
	}
}

func TestCommandUsesHTTPMCP(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	t.Setenv("AGENTA_TOKEN", "test-only-worker-token")

	codexArgs, err := Command("codex", "/bin/agenta", "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	codexConfig := `mcp_servers.agenta={url="http://127.0.0.1:47331/mcp",bearer_token_env_var="AGENTA_TOKEN"}`
	if !slices.Contains(codexArgs, codexConfig) {
		t.Errorf("expected a process-local HTTP Codex config, got %q", codexArgs)
	}

	claudeArgs, err := Command("claude", "/bin/agenta", "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(claudeArgs, "--mcp-config")
	if i < 0 || i+1 >= len(claudeArgs) {
		t.Fatalf("missing inline MCP config in %q", claudeArgs)
	}
	var config struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(claudeArgs[i+1]), &config); err != nil {
		t.Fatal(err)
	}
	server := config.Servers["agenta"]
	if server.Type != "http" || server.URL != testMCPURL || server.Headers["Authorization"] != "Bearer ${AGENTA_TOKEN}" {
		t.Errorf("expected an HTTP Claude config with a worker credential reference, got %#v", server)
	}
	for _, args := range [][]string{codexArgs, claudeArgs} {
		if strings.Contains(strings.Join(args, " "), "test-only-worker-token") {
			t.Fatal("worker token included in command arguments")
		}
	}
}

func TestInstalledCodexOverridesHTTPMCPConfig(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") == "" {
		t.Skip("set AGENTA_TEST_NATIVE to exercise the installed Codex CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(`[mcp_servers.agenta]
url = "http://127.0.0.1:1/mcp"
bearer_token_env_var = "AGENTA_MCP_TOKEN"
`), 0600); err != nil {
		t.Fatal(err)
	}
	argv, err := Command("codex", "/bin/agenta", "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	var overrides []string
	for _, arg := range argv {
		if strings.HasPrefix(arg, "mcp_servers.") {
			overrides = append(overrides, "-c", arg)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append(overrides, "mcp", "get", "agenta", "--json")...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Codex MCP discovery: %v\n%s", err, output)
	}
	var config struct {
		Transport struct {
			Type              string `json:"type"`
			URL               string `json:"url"`
			BearerTokenEnvVar string `json:"bearer_token_env_var"`
		} `json:"transport"`
	}
	if err := json.Unmarshal(output, &config); err != nil {
		t.Fatal(err)
	}
	if got := config.Transport; got.Type != "streamable_http" || got.URL != testMCPURL || got.BearerTokenEnvVar != "AGENTA_TOKEN" {
		t.Fatalf("Codex resolved incorrect transport config: %+v", got)
	}
}

func TestInstalledClaudeAuthenticatesWithInlineHTTPMCPConfig(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") == "" {
		t.Skip("set AGENTA_TEST_NATIVE to exercise the installed Claude Code CLI")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	var authenticated atomic.Bool
	toolServer := protocol.NewServer(&protocol.Implementation{Name: "agenta-test", Version: "test"}, nil)
	transport := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server {
		return toolServer
	}, &protocol.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-only-worker-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authenticated.Store(true)
		transport.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	t.Setenv("AGENTA_MCP_URL", endpoint.URL+"/mcp")
	argv, err := Command("claude", "/bin/agenta", "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(argv, "--mcp-config")
	if i < 0 || i+1 >= len(argv) {
		t.Fatal("missing inline MCP config")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, binary, "-p", "--strict-mcp-config", "--mcp-config", argv[i+1], "--", "/mcp")
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"CLAUDE_CONFIG_DIR=" + filepath.Join(dir, "config"),
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"ENABLE_CLAUDEAI_MCP_SERVERS=false", "AGENTA_TOKEN=test-only-worker-token",
		"ANTHROPIC_AUTH_TOKEN=test-only", "ANTHROPIC_BASE_URL=http://127.0.0.1:1",
	}
	if output, err := cmd.CombinedOutput(); err != nil || !authenticated.Load() {
		t.Fatalf("Claude Code MCP discovery: %v\n%s", err, output)
	}
}

func TestCommandRejectsInvalidInputs(t *testing.T) {
	for _, tc := range [][4]string{
		{"unknown", "/a/agenta", "hello", "read"},
		{"codex", "agenta", "hello", "read"},
		{"codex", "/a/agenta", "", "read"},
		{"codex", "/a/agenta", "hello", "unsafe"},
		{"codex", "/a/agenta", "hello", ""},
	} {
		if _, err := Command(tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Errorf("accepted invalid input %q", tc)
		}
	}
}

func TestDecodePublicLifecycle(t *testing.T) {
	for _, tc := range []struct {
		provider string
		payload  string
		want     Event
	}{
		{"codex", `{"hook_event_name":"UserPromptSubmit","session_id":"cs","turn_id":"ct","prompt":"Agenta delivery a1. First","last_assistant_message":"old"}`, Event{"start", "cs", "ct", "Agenta delivery a1. First"}},
		{"codex", `{"hook_event_name":"Stop","session_id":"cs","turn_id":"ct","last_assistant_message":"public","reasoning":"private"}`, Event{"stop", "cs", "ct", "public"}},
		{"codex", `{"hook_event_name":"Interrupt","session_id":"cs","turn_id":"ct","last_assistant_message":"old"}`, Event{"interrupt", "cs", "ct", ""}},
		{"codex", `{"hook_event_name":"SessionEnd","session_id":"cs","reason":"exit"}`, Event{"exit", "cs", "", ""}},
		{"codex", `{"hook_event_name":"SubagentStop","session_id":"cs","turn_id":"ct","last_assistant_message":"child"}`, Event{Kind: "ignore"}},
		{"claude", `{"hook_event_name":"UserPromptSubmit","session_id":"ls","prompt":"Agenta delivery a2."}`, Event{"start", "ls", "", "Agenta delivery a2."}},
		{"claude-code", `{"hook_event_name":"Stop","session_id":"ls","last_assistant_message":"answer"}`, Event{"stop", "ls", "", "answer"}},
		{"claude", `{"hook_event_name":"StopFailure","session_id":"ls","last_assistant_message":"authentication_failed"}`, Event{"interrupt", "ls", "", ""}},
		{"claude", `{"hook_event_name":"SessionEnd","session_id":"ls","reason":"clear"}`, Event{"exit", "ls", "", ""}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{"start", "as", "", "Agenta delivery a3."}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":1,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","rootConversationId":"other","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":true}`, Event{"stop", "as", "", ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":false}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"USER_CANCELED","fullyIdle":true}`, Event{"interrupt", "as", "", ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"MAX_INVOCATIONS","fullyIdle":true}`, Event{"interrupt", "as", "", ""}},
	} {
		t.Run(tc.provider+"/"+tc.payload, func(t *testing.T) {
			got, err := Decode(tc.provider, strings.NewReader(tc.payload))
			if err != nil || got != tc.want {
				t.Fatalf("Decode = %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

func TestDecodeRejectsInvalidPayloads(t *testing.T) {
	for _, value := range []string{`{`, `[]`, `{}`, `{"hook_event_name":"Stop"}`, `{"hook_event_name":"Stop","session_id":"cs"} {}`} {
		if _, err := Decode("codex", strings.NewReader(value)); err == nil {
			t.Errorf("accepted invalid payload %q", value)
		}
	}
}

func TestWakeQueuesCodexPromptWithoutResume(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$AGENTA_TEST_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	record := filepath.Join(dir, "args")
	t.Setenv("AGENTA_TEST_ARGS", record)
	if err := Wake(context.Background(), "codex", "thread-id", "Agenta delivery a3."); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil || string(data) != "queue\n--thread\nthread-id\n--message\nAgenta delivery a3.\n" {
		t.Fatalf("wake arguments = %q, %v", data, err)
	}
	if err := Wake(context.Background(), "agy", "conversation-id", "Agenta delivery a4."); err == nil {
		t.Fatal("agy wake succeeded with no native queue")
	}
}

func TestAGYTranscriptUsesOnlyCurrentPublicTurn(t *testing.T) {
	const start = `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:11:00Z","content":"<USER_REQUEST>Agenta delivery abc.</USER_REQUEST>"}` + "\n"
	const visible = `{"type":"PLANNER_RESPONSE","source":"MODEL","content":"public text","thinking":"private thought"}` + "\n"
	const private = `{"type":"PLANNER_THOUGHT","source":"MODEL","content":"internal text"}` + "\n"
	const tool = `{"type":"PLANNER_RESPONSE","source":"TOOL","content":"tool credentials"}` + "\n"
	const toolRequest = `{"type":"PLANNER_RESPONSE","source":"MODEL","content":"running tests","tool_calls":[{"name":"run_command"}]}` + "\n"
	const next = `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:12:00Z","content":"Agenta delivery def."}` + "\n"
	for _, tc := range []struct {
		name, transcript, prompt, wantText string
		hasTurn                            bool
	}{
		{"visible", start + visible + private + tool, "Agenta delivery abc.", "public text", true},
		{"newer", start + visible + next, "Agenta delivery abc.", "", false},
		{"next-without-answer", start + visible + next, "Agenta delivery def.", "", true},
		{"tools-without-final-answer", start + visible + toolRequest + tool, "Agenta delivery abc.", "", true},
		{"incomplete-newer-row", start + visible + `{"type":"USER_INPUT","source":"USER_EXPLICIT"`, "Agenta delivery abc.", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn, text := readAGYTurn(strings.NewReader(tc.transcript), int64(len(tc.transcript)), "session1", tc.prompt)
			if (turn != "") != tc.hasTurn || text != tc.wantText {
				t.Fatalf("readAGYTurn = %q, %q", turn, text)
			}
		})
	}
}

func TestAGYHookDoesNotReadUnrelatedTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	unrelated := filepath.Join(home, "transcript.jsonl")
	data := `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:11:00Z","content":"Agenta delivery abc."}` + "\n" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"public reply"}` + "\n"
	if err := os.WriteFile(unrelated, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "session1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, transcript := range []string{path, unrelated} {
		payload := `{"hookEventName":"Stop","conversationId":"session1","terminationReason":"NO_TOOL_CALL","fullyIdle":true,"lastUserInput":"Agenta delivery abc.","transcriptPath":`
		encoded, err := json.Marshal(transcript)
		if err != nil {
			t.Fatal(err)
		}
		event, err := Decode("agy", strings.NewReader(payload+string(encoded)+"}"))
		if err != nil {
			t.Fatal(err)
		}
		if transcript == path && (event.Text != "public reply" || event.Turn == "") {
			t.Errorf("managed transcript projected as %#v", event)
		}
		if transcript != path && (event.Text != "" || event.Turn != "") {
			t.Errorf("unrelated transcript was read: %#v", event)
		}
	}
}
