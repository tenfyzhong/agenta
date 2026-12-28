package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

const (
	parentBearer = "Bearer test-only-parent-token"
	workerBearer = "Bearer test-only-worker-token"
)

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

func TestCommandPreservesTitledPrompt(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	const title = "Optimize sources and governance (phase 1)"
	const prompt = title + "\nAgenta delivery abc123. Read the task."
	for _, provider := range []string{"codex", "claude", "claude-code", "agy"} {
		t.Run(provider, func(t *testing.T) {
			argv, err := Command(provider, "/bin/agenta", prompt, "read")
			if err != nil {
				t.Fatal(err)
			}
			if argv[len(argv)-1] != prompt {
				t.Fatalf("initial prompt changed in %q", argv)
			}
			name := slices.Index(argv, "--name")
			if provider == "claude" || provider == "claude-code" {
				if name < 0 || name+1 >= len(argv)-2 || argv[name+1] != title {
					t.Fatalf("Claude session display name missing from %q", argv)
				}
			} else if name != -1 || slices.Contains(argv, "--title") {
				t.Fatalf("unexpected display name argument for %s in %q", provider, argv)
			}
		})
	}
}

func TestCommandLeavesUntitledClaudePromptUnnamed(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	for _, prompt := range []string{"Agenta delivery abc123. Read the task.", "Ordinary session 🌐\nAgenta delivery abc123. Read the task.", "Review the sources"} {
		argv, err := Command("claude", "/bin/agenta", prompt, "read")
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(argv, "--name") || argv[len(argv)-1] != prompt {
			t.Fatalf("untitled prompt changed in %q", argv)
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
	endpoint, authenticated, inherited, other := testMCPServer(t)
	dir := t.TempDir()
	t.Setenv("AGENTA_MCP_URL", endpoint+"/worker")
	configText := fmt.Sprintf(`[mcp_servers.agenta]
url = %q
http_headers = { Authorization = %q }

[mcp_servers.other]
url = %q
`, endpoint+"/parent", parentBearer, endpoint+"/other")
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(configText), 0600); err != nil {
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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append(overrides, "mcp", "get", "agenta", "--json")...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "CODEX_HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"AGENTA_TOKEN=test-only-worker-token", "CODEX_DISABLE_TELEMETRY=1",
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "xdg"),
	}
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
	if got := config.Transport; got.Type != "streamable_http" || got.URL != endpoint+"/worker" || got.BearerTokenEnvVar != "AGENTA_TOKEN" {
		t.Fatalf("Codex resolved incorrect transport config: %+v", got)
	}
	app := exec.CommandContext(ctx, binary, append(overrides, "app-server")...)
	app.Dir, app.Env = dir, cmd.Env
	runCodexMCPDiscovery(t, app)
	if !authenticated.Load() || inherited.Load() || !other.Load() {
		t.Fatalf("Codex transport isolation failed: authenticated=%t inherited=%t other=%t", authenticated.Load(), inherited.Load(), other.Load())
	}
	authenticated.Store(false)
	withoutWorkerToken := exec.CommandContext(ctx, binary, append(overrides, "app-server")...)
	withoutWorkerToken.Dir = dir
	withoutWorkerToken.Env = append(cmd.Env, "AGENTA_TOKEN=")
	runCodexMCPDiscovery(t, withoutWorkerToken)
	if authenticated.Load() || inherited.Load() {
		t.Fatal("Codex used a credential after the worker token was removed")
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
	endpoint, authenticated, inherited, other := testMCPServer(t)
	t.Setenv("AGENTA_MCP_URL", endpoint+"/worker")
	argv, err := Command("claude", "/bin/agenta", "Check the worker transport\nAgenta delivery a1.", "read")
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
	config := fmt.Sprintf(`{"mcpServers":{"agenta":{"type":"http","url":%q,"headers":{"Authorization":%q}},"other":{"type":"http","url":%q}}}`, endpoint+"/parent", parentBearer, endpoint+"/other")
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	name := slices.Index(argv, "--name")
	if name < 0 || name+1 >= len(argv) {
		t.Fatal("missing Claude session display name")
	}
	cmd := exec.CommandContext(ctx, binary, "-p", "--name", argv[name+1], "--mcp-config", argv[i+1], "--", "/mcp")
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"CLAUDE_CONFIG_DIR=" + dir,
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"ENABLE_CLAUDEAI_MCP_SERVERS=false", "AGENTA_TOKEN=test-only-worker-token",
		"ANTHROPIC_AUTH_TOKEN=test-only", "ANTHROPIC_BASE_URL=http://127.0.0.1:1",
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Claude Code MCP discovery: %v\n%s", err, output)
	}
	if !authenticated.Load() || inherited.Load() || !other.Load() {
		t.Fatalf("Claude Code transport isolation failed: authenticated=%t inherited=%t other=%t", authenticated.Load(), inherited.Load(), other.Load())
	}
}

func testMCPServer(t *testing.T) (string, *atomic.Bool, *atomic.Bool, *atomic.Bool) {
	t.Helper()
	var authenticated, inherited, other atomic.Bool
	toolServer := protocol.NewServer(&protocol.Implementation{Name: "agenta-test", Version: "test"}, nil)
	transport := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server {
		return toolServer
	}, &protocol.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := r.Header.Values("Authorization")
		if r.URL.Path == "/parent" || slices.Contains(headers, parentBearer) {
			inherited.Store(true)
			http.Error(w, "parent server reached", http.StatusForbidden)
			return
		}
		switch {
		case r.URL.Path == "/other":
			other.Store(true)
		case r.URL.Path == "/worker" && slices.Equal(headers, []string{workerBearer}):
			authenticated.Store(true)
		default:
			http.Error(w, "worker credential required", http.StatusUnauthorized)
			return
		}
		transport.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	return endpoint.URL, &authenticated, &inherited, &other
}

func runCodexMCPDiscovery(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	response := bufio.NewScanner(stdout)
	response.Buffer(make([]byte, 16<<10), 1<<20)
	call := func(id int, method string, params any) {
		t.Helper()
		msg := map[string]any{"id": id, "method": method, "params": params}
		if err := json.NewEncoder(stdin).Encode(msg); err != nil {
			t.Fatal(err)
		}
		for response.Scan() {
			var reply struct {
				ID    int
				Error json.RawMessage
			}
			if err := json.Unmarshal(response.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if reply.ID == id {
				if len(reply.Error) > 0 {
					t.Fatalf("Codex %s: %s", method, reply.Error)
				}
				return
			}
		}
		_ = stdin.Close()
		_ = cmd.Wait()
		t.Fatalf("Codex exited during %s: %v\n%s", method, response.Err(), &stderr)
	}
	call(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "agenta-test", "version": "test"}})
	if _, err := fmt.Fprintln(stdin, `{"method":"initialized"}`); err != nil {
		t.Fatal(err)
	}
	call(2, "mcpServerStatus/list", map[string]string{"detail": "toolsAndAuthOnly"})
	_ = stdin.Close()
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

func TestTrustArgsScopesCodexWorkspaceTrust(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real project")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	args, err := TrustArgs("codex", link)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-c", fmt.Sprintf(`projects.%q.trust_level="trusted"`, link),
		"-c", fmt.Sprintf(`projects.%q.trust_level="trusted"`, resolved),
	}
	if !slices.Equal(args, want) {
		t.Fatalf("TrustArgs(codex) = %q, want %q", args, want)
	}
	if args, err := TrustArgs("claude", target); err != nil || len(args) != 0 {
		t.Fatalf("TrustArgs(claude) = %q, %v", args, err)
	}
	if args, err := TrustArgs("agy", target); err != nil || len(args) != 0 {
		t.Fatalf("TrustArgs(agy) = %q, %v", args, err)
	}
	for _, bad := range []string{"relative/dir", "/bad\npath"} {
		if _, err := TrustArgs("codex", bad); err == nil {
			t.Errorf("accepted invalid workspace %q", bad)
		}
	}
}

func TestDecodePublicLifecycle(t *testing.T) {
	for _, tc := range []struct {
		provider string
		payload  string
		want     Event
	}{
		{"codex", `{"hook_event_name":"UserPromptSubmit","session_id":"cs","turn_id":"ct","prompt":"Agenta delivery a1. First","last_assistant_message":"old"}`, Event{Kind: "start", Session: "cs", Turn: "ct", Text: "Agenta delivery a1. First"}},
		{"codex", `{"hook_event_name":"Stop","session_id":"cs","turn_id":"ct","last_assistant_message":"public","reasoning":"private"}`, Event{Kind: "stop", Session: "cs", Turn: "ct", Text: "public"}},
		{"codex", `{"hook_event_name":"Interrupt","session_id":"cs","turn_id":"ct","last_assistant_message":"old"}`, Event{Kind: "interrupt", Session: "cs", Turn: "ct", Text: ""}},
		{"codex", `{"hook_event_name":"SessionEnd","session_id":"cs","reason":"exit"}`, Event{Kind: "exit", Session: "cs", Turn: "", Text: ""}},
		{"codex", `{"hook_event_name":"SubagentStop","session_id":"cs","turn_id":"ct","last_assistant_message":"child"}`, Event{Kind: "ignore"}},
		{"claude", `{"hook_event_name":"UserPromptSubmit","session_id":"ls","prompt":"Agenta delivery a2."}`, Event{Kind: "start", Session: "ls", Turn: "", Text: "Agenta delivery a2."}},
		{"claude-code", `{"hook_event_name":"Stop","session_id":"ls","last_assistant_message":"answer"}`, Event{Kind: "stop", Session: "ls", Turn: "", Text: "answer"}},
		{"claude", `{"hook_event_name":"StopFailure","session_id":"ls","last_assistant_message":"authentication_failed"}`, Event{Kind: "interrupt", Session: "ls", Turn: "", Text: ""}},
		{"claude", `{"hook_event_name":"SessionEnd","session_id":"ls","reason":"clear"}`, Event{Kind: "exit", Session: "ls", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "start", Session: "as", Turn: "", Text: "Agenta delivery a3."}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":1,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","rootConversationId":"other","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":true}`, Event{Kind: "stop", Session: "as", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":false}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"USER_CANCELED","fullyIdle":true}`, Event{Kind: "interrupt", Session: "as", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"MAX_INVOCATIONS","fullyIdle":true}`, Event{Kind: "interrupt", Session: "as", Turn: "", Text: ""}},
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
