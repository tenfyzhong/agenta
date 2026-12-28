package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/mcp"
	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestUsageAdvertisesPlanHelp(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"help"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`agenta call help '{"topic":"plan"}'`, "write tasks"} {
		if !strings.Contains(out.String(), part) {
			t.Errorf("CLI usage is missing %q", part)
		}
	}
}

func TestReadCallParams(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		stdin   string
		tty     bool
		want    string
		wantErr bool
	}{
		{name: "read from pipe", stdin: " \n{\"topic\":\"help\"}\n", want: `{"topic":"help"}`},
		{name: "empty pipe", stdin: "\n  ", want: "{}"},
		{name: "terminal uses defaults", stdin: "ignored", tty: true, want: "{}"},
		{name: "argument overrides pipe", args: []string{`{"topic":"call"}`}, stdin: "ignored", want: `{"topic":"call"}`},
		{name: "requires object", stdin: "[]", wantErr: true},
		{name: "rejects trailing JSON", stdin: "{} {}", wantErr: true},
		{name: "rejects too many arguments", args: []string{"{}", "{}"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readCallParams(tc.args, strings.NewReader(tc.stdin), tc.tty)
			if (err != nil) != tc.wantErr || !tc.wantErr && string(got) != tc.want {
				t.Fatalf("readCallParams = %q, %v; want %q, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestRequestOrigin(t *testing.T) {
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("AGENTA_SESSION", "")
	t.Setenv("REX_BLOCK", "")
	workspace := t.TempDir()
	resolved, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTA_WORKSPACE", workspace)
	cli, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	request := func(o requestOrigin, thread string) transport.Request {
		return o.request(thread, "call-id", "help", json.RawMessage(`{"root":"fake"}`))
	}
	if q := request(cli, ""); q.Root != "workspace" || q.Directory != resolved || q.RequestID != "call-id" {
		t.Fatalf("unexpected local request %+v", q)
	}

	t.Setenv("AGENTA_SESSION", "shared-session")
	t.Setenv("REX_BLOCK", "block:anchor")
	configured, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	if explicit := request(configured, ""); explicit.Root != "session:shared-session" || explicit.Anchor != "block:anchor" {
		t.Fatalf("unexpected configured request %+v", explicit)
	}
	if native := request(configured, "thread-a"); native.Root != "thread:thread-a" {
		t.Fatalf("configured fallback overrode thread: %+v", native)
	}

	t.Setenv("AGENTA_SESSION", "")
	anchored, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "")
	unanchored, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	if request(anchored, "").Root == request(unanchored, "").Root {
		t.Fatal("Rex block should scope CLI calls")
	}

	t.Setenv("AGENTA_TOKEN", "worker-capability")
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(workspace, "missing"))
	worker, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	workerRequest := worker.request("ignored", "", "next", nil)
	if workerRequest.Token != "worker-capability" || workerRequest.Root != "" || workerRequest.Anchor != "" || workerRequest.Directory != "" || workerRequest.RequestID == "" {
		t.Fatalf("unexpected worker request %+v", workerRequest)
	}
	other := worker.request("ignored", "", "next", nil)
	if workerRequest.RequestID == other.RequestID {
		t.Fatal("generated request ID was reused")
	}
}

func TestLocalMainSessionMetadata(t *testing.T) {
	t.Setenv("AGENTA_WORKSPACE", t.TempDir())
	t.Setenv("REX_BLOCK", "")
	const codexThread = "abc12345-1234-1234-abcd-abc123456789"
	cases := []struct {
		name, agent, session, title, named, codexThread, token string
		wantAgent, wantSession, wantTitle, wantRoot            string
	}{
		{
			name: "native host metadata", agent: "pi", session: "pi-session", title: "Review models",
			named: "configured", codexThread: codexThread, wantAgent: "Pi", wantSession: "pi-session",
			wantTitle: "Review models", wantRoot: "session:configured",
		},
		{
			name: "codex shell", codexThread: codexThread,
			wantAgent: "Codex", wantSession: codexThread, wantRoot: "workspace",
		},
		{
			name: "named CLI session", named: "manual-session",
			wantSession: "manual-session", wantRoot: "session:manual-session",
		},
		{
			name: "unknown host and non-session values", agent: "unknown", session: "never-played",
			title: "Unrelated title", codexThread: "request\ninvalid", wantRoot: "workspace",
		},
		{
			name: "worker capability", token: "worker-capability", agent: "omp", session: "worker-session",
			title: "Worker task", codexThread: codexThread,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENTA_MAIN_AGENT", tc.agent)
			t.Setenv("AGENTA_MAIN_SESSION", tc.session)
			t.Setenv("AGENTA_SESSION_TITLE", tc.title)
			t.Setenv("AGENTA_SESSION", tc.named)
			t.Setenv("CODEX_THREAD_ID", tc.codexThread)
			t.Setenv("AGENTA_TOKEN", tc.token)
			env, err := readOrigin()
			if err != nil {
				t.Fatal(err)
			}
			req := env.request("", "call-id", "help", nil)
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]string
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["main_agent"] != tc.wantAgent || fields["main_session"] != tc.wantSession ||
				fields["session_title"] != tc.wantTitle || req.Root != tc.wantRoot || req.Token != tc.token {
				t.Errorf("unexpected local request: %s", raw)
			}
		})
	}
}

func TestAntigravityOriginHook(t *testing.T) {
	userDir := t.TempDir()
	agentaDir := filepath.Join(userDir, "data")
	workspace := t.TempDir()
	t.Setenv("HOME", userDir)
	t.Setenv("AGENTA_HOME", agentaDir)
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(workspace, "missing"))
	const conversation = "11111111-2222-4333-8444-555555555555"
	transcript := filepath.Join(userDir, ".gemini", "antigravity", "brain", conversation, "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{
		"hookEventName":  "PreToolUse",
		"conversationId": conversation,
		"workspacePaths": []string{workspace},
		"transcriptPath": transcript,
		"toolCall": map[string]any{
			"name": "agenta",
			"args": map[string]any{
				"workspace": workspace,
				"method":    "delegate",
				"params":    map[string]string{"task": "private task text"},
			},
		},
	}
	runHook := func(t *testing.T) {
		t.Helper()
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()
		err = json.NewEncoder(writer).Encode(event)
		if err = errors.Join(err, writer.Close()); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = run(t.Context(), []string{"hook", "agy-origin"}, reader, &out)
		if err != nil || out.String() != "{}\n" {
			t.Fatalf("origin hook output = %q, error = %v", out.String(), err)
		}
	}
	t.Run("no existing service", func(t *testing.T) {
		runHook(t)
		if _, err := os.Stat(agentaDir); !os.IsNotExist(err) {
			t.Fatalf("created state without a running service: %v", err)
		}
	})

	local, err := resolveLocalPaths(agentaDir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(local.socket) != local.home {
		t.Cleanup(func() {
			_ = os.Remove(local.socket + ".lock")
			_ = os.Remove(filepath.Dir(local.socket))
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	requests := make(chan transport.Request, 8)
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	go func() {
		done <- transport.Serve(ctx, local.socket, func(_ context.Context, request transport.Request) (any, error) {
			if request.Method == "probe" {
				return nil, nil
			}
			requests <- request
			return map[string]string{"decision": "allow"}, nil
		})
	}()
	startup, stopStartup := context.WithTimeout(ctx, 2*time.Second)
	defer stopStartup()
	for {
		_, err := transport.Call(startup, local.socket, transport.Request{Method: "probe"})
		if err == nil {
			break
		}
		if startup.Err() != nil {
			t.Fatalf("test transport did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Run("forwards only a receipt", func(t *testing.T) {
		runHook(t)
		select {
		case req := <-requests:
			if req.Method != originMethod || req.Token != "" || req.Root != "" || req.Directory != "" || req.Anchor != "" {
				t.Fatalf("unexpected request: %+v", req)
			}
			var receipt map[string]string
			if err := json.Unmarshal(req.Params, &receipt); err != nil || len(receipt) != 2 || receipt["id"] != conversation || len(receipt["digest"]) != 64 {
				t.Fatalf("unexpected receipt: %s, %v", req.Params, err)
			}
		default:
			t.Fatal("did not forward the origin receipt")
		}
	})
	t.Run("ignores managed workers", func(t *testing.T) {
		t.Setenv("AGENTA_TOKEN", "worker-capability")
		runHook(t)
		select {
		case req := <-requests:
			t.Fatalf("forwarded a managed worker hook: %s", req.Method)
		default:
		}
	})
	t.Run("ignores other hooks", func(t *testing.T) {
		event["hookEventName"] = "Stop"
		runHook(t)
		select {
		case req := <-requests:
			t.Fatalf("forwarded an unrelated hook: %s", req.Method)
		default:
		}
	})
}

func TestResolveLocalPaths(t *testing.T) {
	parent, err := os.MkdirTemp("/tmp", "agenta-cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	short, err := resolveLocalPaths(filepath.Join(parent, "home"))
	if err != nil {
		t.Fatal(err)
	}
	if short.socket != filepath.Join(short.home, "bus.sock") {
		t.Fatalf("short socket path = %q, home = %q", short.socket, short.home)
	}
	longHome := filepath.Join(parent, strings.Repeat("a", 90))
	long, err := resolveLocalPaths(longHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Dir(long.socket)) })
	second, err := resolveLocalPaths(longHome)
	if err != nil {
		t.Fatal(err)
	}
	if long.socket == filepath.Join(long.home, "bus.sock") || len(long.socket) >= len(syscall.RawSockaddrUnix{}.Path) || second.socket != long.socket {
		t.Fatalf("long socket path is not short and stable: %q and %q", long.socket, second.socket)
	}
	for _, dir := range []string{short.home, long.home, filepath.Dir(long.socket)} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s permissions = %v, want 0700", dir, info.Mode().Perm())
		}
	}
	unsafe := filepath.Join(parent, "unsafe")
	if err := os.Mkdir(unsafe, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveLocalPaths(unsafe); err == nil {
		t.Fatal("accepted publicly accessible home")
	}
	symlink := filepath.Join(parent, "link")
	if err := os.Symlink(short.home, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveLocalPaths(symlink); err == nil {
		t.Fatal("accepted symlink as home")
	}
}

func TestCallStartsOnlyUnavailableDaemon(t *testing.T) {
	settings, err := resolveLocalPaths(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	if settings.socket != filepath.Join(settings.home, "bus.sock") {
		t.Cleanup(func() {
			_ = os.Remove(settings.socket + ".lock")
			_ = os.Remove(filepath.Dir(settings.socket))
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan error, 1)
	starts := 0
	defer func() {
		cancel()
		if starts != 0 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	start := func() error {
		starts++
		go func() {
			done <- transport.Serve(ctx, settings.socket, func(_ context.Context, req transport.Request) (any, error) {
				if req.Method == "error" {
					return nil, errors.New("handler refused")
				}
				return req.RequestID, nil
			})
		}()
		return nil
	}
	v, err := callWithAutostart(ctx, settings.socket, transport.Request{Method: "test", RequestID: "request"}, start)
	if err != nil || string(v) != `"request"` || starts != 1 {
		t.Fatalf("initial call = %s, %v; starts = %d", v, err, starts)
	}
	_, err = callWithAutostart(ctx, settings.socket, transport.Request{Method: "error"}, start)
	if err == nil || err.Error() != "handler refused" || starts != 1 {
		t.Fatalf("failed call = %v; starts = %d", err, starts)
	}
}

func TestDetachedDaemonAndOwnerStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "agenta-stop-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	data := filepath.Join(root, "data")
	home := filepath.Join(data, "agenta")
	config := filepath.Join(root, "config")
	binary := filepath.Join(root, "agenta")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build agenta: %v\n%s", err, out)
	}
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, binary, args...)
		// Keep the daemon independent of other Agenta installations.
		command.Env = append(daemonEnvironment(os.Environ(), ""), "AGENTA_WORKSPACE="+root,
			"XDG_DATA_HOME="+data, "XDG_CONFIG_HOME="+config, "AGENTA_MCP_PORT=0")
		return command.CombinedOutput()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = run(ctx, "stop")
	})
	if out, err := run(ctx, "stop"); err != nil {
		t.Fatalf("stop when absent: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, "daemon.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stop started the daemon or could not check its log: %v", err)
	}
	paths, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	credentials := func(dir string) mcpTestConfig {
		t.Helper()
		command := exec.CommandContext(ctx, binary, "setup", "claude")
		command.Env = append(daemonEnvironment(os.Environ(), home), "AGENTA_MCP_PORT=0")
		return testMCPSetup(t, command, dir)
	}
	configA := credentials(root)
	configB := credentials(data)
	if configA.URL != configB.URL || configA.Token == configB.Token {
		t.Fatal("expected a shared URL and distinct credentials")
	}
	if out, err := run(ctx, "start"); err != nil || !strings.Contains(string(out), configA.URL) || strings.Contains(string(out), configA.Token) {
		t.Fatal("start must return the active endpoint without credentials")
	}
	if out, err := run(ctx, "call", "help"); err != nil || !json.Valid(out) {
		t.Fatalf("call help: %v\n%s", err, out)
	}
	if info, err := os.Stat(filepath.Join(home, "bus.sqlite")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("missing XDG database: %v", err)
	}
	if _, err := os.Stat(config); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon wrote to config directory: %v", err)
	}
	first, err := os.ReadFile(filepath.Join(home, "stop.token"))
	if err != nil || len(first) == 0 {
		t.Fatalf("missing private stop credential: %v", err)
	}
	info, err := os.Stat(filepath.Join(home, "stop.token"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("stop credential permissions = %v, want 0600", info.Mode().Perm())
	}
	if _, err := transport.Call(ctx, paths.socket, transport.Request{Method: "stop", Token: "wrong"}); err == nil {
		t.Fatal("unauthorized stop succeeded")
	}
	if out, err := run(ctx, "call", "stop"); err == nil {
		t.Fatalf("generic tool call could stop the daemon: %s", out)
	}
	session := testMCPConnect(t, ctx, configA)
	t.Run("Antigravity hook and HTTP client share the same conversation", func(t *testing.T) {
		testAntigravityHTTP(t, ctx, binary, home, root, session)
	})
	// Check the same caller thread across requests on one HTTP session.
	roots := map[string]string{}
	for _, thread := range []string{"example-a", "example-b", "example-a"} {
		team := testMCPTeam(t, ctx, session, thread, root)
		if previous := roots[thread]; previous != "" && previous != team {
			t.Fatal("unstable root")
		}
		roots[thread] = team
	}
	if roots["example-a"] == roots["example-b"] {
		t.Fatal("two threads shared a team")
	}
	teamB := testMCPTeam(t, ctx, session, "example-a", data)
	if teamB == roots["example-a"] {
		t.Fatal("the same thread and token shared a team across workspaces")
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(data, alias); err != nil {
		t.Fatal(err)
	}
	other := testMCPConnect(t, ctx, configB)
	if testMCPTeam(t, ctx, other, "example-a", alias) != teamB {
		t.Fatal("different client or symlink changed the same workspace and thread")
	}
	second := testMCPConnect(t, ctx, configA)
	if testMCPTeam(t, ctx, second, "example-a", root) != roots["example-a"] {
		t.Fatal("lost the thread on reconnect")
	}
	if testMCPTeam(t, ctx, second, "", root) == testMCPTeam(t, ctx, session, "", root) {
		t.Fatal("unidentified sessions shared a team")
	}
	t.Run("plan review over the shared MCP connection", func(t *testing.T) {
		call := func(thread, method string, params map[string]string, wantError bool) string {
			t.Helper()
			res, err := session.CallTool(ctx, &protocol.CallToolParams{
				Name: "agenta", Meta: protocol.Meta{"threadId": thread},
				Arguments: map[string]any{"workspace": root, "method": method, "params": params},
			})
			if err != nil || res.IsError != wantError || len(res.Content) != 1 {
				t.Fatalf("%s: %+v, %v", method, res, err)
			}
			return res.Content[0].(*protocol.TextContent).Text
		}
		var problem struct {
			Error        string
			Instructions []string
		}
		response := call("example-a", "delegate", map[string]string{"agent": "pi", "mode": "write", "task": "test"}, true)
		if err := json.Unmarshal([]byte(response), &problem); err != nil || problem.Error != "plan_required" || len(problem.Instructions) == 0 {
			t.Fatalf("missing MCP recovery instructions: %s", response)
		}
		var draft struct {
			Ref string `json:"plan_ref"`
		}
		var prepared map[string]any
		if err := json.Unmarshal([]byte(call("example-a", "plan.prepare", map[string]string{}, false)), &prepared); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prepared["plan_file"].(string), []byte("# Test plan"), 0600); err != nil {
			t.Fatal(err)
		}
		response = call("example-a", "plan.create", map[string]string{"draft_id": prepared["draft_id"].(string)}, false)
		if err := json.Unmarshal([]byte(response), &draft); err != nil || draft.Ref == "" {
			t.Fatalf("invalid draft: %s", response)
		}
		params := map[string]string{"plan_ref": draft.Ref}
		call("example-b", "plan.approve", params, true)
		approved := call("example-a", "plan.approve", params, false)
		var revision struct{ State string }
		if err := json.Unmarshal([]byte(approved), &revision); err != nil || revision.State != "approved" {
			t.Fatalf("approval failed: %s", approved)
		}
	})
	for _, method := range []string{"stop", "event", "next", "offline", "mcp.setup", "mcp.endpoint", "dashboard.list", "dashboard.watch_list", "dashboard.snapshot", "dashboard.watch", "wait.poll"} {
		result, err := session.CallTool(ctx, &protocol.CallToolParams{
			Name: "agenta", Arguments: map[string]string{"method": method},
		})
		if err != nil || result == nil || !result.IsError || !strings.Contains(result.Content[0].(*protocol.TextContent).Text, "reserved") {
			t.Fatalf("MCP control method %s was not blocked: %+v, %v", method, result, err)
		}
	}
	if out, err := run(ctx, "call", "mcp.setup"); err == nil || !bytes.Contains(out, []byte("reserved")) {
		t.Fatal("generic CLI exposed credential issuance")
	}
	if out, err := run(ctx, "stop"); err != nil || !strings.Contains(string(out), "acknowledged") {
		t.Fatalf("owner stop did not acknowledge: %v\n%s", err, out)
	}
	awaitDaemonStop(t, ctx, paths)

	if out, err := run(ctx, "call", "help"); err != nil || !json.Valid(out) {
		log, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
		t.Fatalf("restart after stopping: %v\n%s\n%s", err, out, log)
	}
	configB.URL = credentials(data).URL
	if got := testMCPTeam(t, ctx, testMCPConnect(t, ctx, configB), "example-a", data); got != teamB {
		t.Fatal("restart lost workspace access or thread identity")
	}
	if _, err := transport.Call(ctx, paths.socket, transport.Request{Method: "stop", Token: string(first)}); err == nil {
		t.Fatal("previous daemon's stop credential was accepted")
	}
	if out, err := run(ctx, "stop"); err != nil {
		t.Fatalf("owner stop after restart: %v\n%s", err, out)
	}
	awaitDaemonStop(t, ctx, paths)
}

func awaitDaemonStop(t *testing.T, ctx context.Context, paths localPaths) {
	t.Helper()
	delay := time.NewTicker(10 * time.Millisecond)
	defer delay.Stop()
	for {
		_, socketErr := os.Lstat(paths.socket)
		_, tokenErr := os.Lstat(filepath.Join(paths.home, "stop.token"))
		if errors.Is(socketErr, os.ErrNotExist) && errors.Is(tokenErr, os.ErrNotExist) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("daemon did not clean up socket and stop credential: %v; %v", socketErr, tokenErr)
		case <-delay.C:
		}
	}
}

func TestPathsShowsXDGLayoutWithoutStartingService(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("AGENTA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "cfg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "state"))
	var out strings.Builder
	if err := run(context.Background(), []string{"paths"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	var got struct{ Data, Config, Plans string }
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "state", "agenta")
	if got.Data != data || got.Config != filepath.Join(root, "cfg", "agenta") || got.Plans != filepath.Join(data, "plans") {
		t.Fatalf("unexpected XDG layout: %+v", got)
	}
	if err := run(context.Background(), []string{"paths", "extra"}, nil, &out); err == nil {
		t.Fatal("paths accepted extra arguments")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("paths must have no side effects: %v, %v", entries, err)
	}
}

func TestLocalCommandsUseXDGDataHome(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "agenta-xdg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("AGENTA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "cfg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	if err := run(context.Background(), []string{"stop"}, nil, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "data", "agenta")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("missing private data directory at %s: %v, %v", dir, info, err)
	}
	if _, err := os.Stat(filepath.Join(root, "cfg")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("service touched configuration: %v", err)
	}
}

func TestRestartWaitsForServiceLockAfterSocketRemoval(t *testing.T) {
	t.Setenv("AGENTA_MCP_PORT", "0")
	home, err := os.MkdirTemp("/tmp", "agenta-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	// The previous daemon has removed its socket and token, but is still closing SQLite.
	lock, err := os.OpenFile(filepath.Join(home, "service.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	socket := filepath.Join(home, "bus.sock")
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- serve(ctx, home, socket)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("service shutdown: %v", err)
		}
	}()
	select {
	case err := <-done:
		t.Fatalf("restart failed before the previous daemon released its lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(home, "bus.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart accessed SQLite while the old daemon held the lock: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	result, err := callWithAutostart(ctx, socket, transport.Request{Method: "help"}, func() error { return nil })
	if err != nil || !json.Valid(result) {
		t.Fatalf("restart did not become ready after the lock was released: %s, %v", result, err)
	}
}

type mcpTestConfig struct{ URL, Token string }

func testMCPSetup(t testing.TB, cmd *exec.Cmd, dir string) mcpTestConfig {
	t.Helper()
	cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+dir)
	if err := cmd.Run(); err != nil {
		t.Fatalf("set up HTTP MCP: %v", err)
	}
	return readClaudeConfig(t, dir)
}

func readClaudeConfig(t testing.TB, dir string) mcpTestConfig {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]struct {
			URL     string
			Headers map[string]string
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.MCPServers["agenta"]
	token, ok := strings.CutPrefix(s.Headers["Authorization"], "Bearer ")
	c := mcpTestConfig{URL: s.URL, Token: token}
	if !ok || len(c.Token) < 24 {
		t.Fatal("no HTTP MCP credentials")
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "0" || u.Path != "/mcp" || u.RawQuery != "" || u.User != nil {
		t.Fatal("expected a loopback MCP endpoint without credentials")
	}
	return c
}

type testBearerTransport string

func (token testBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(req)
}

func (c mcpTestConfig) connect(ctx context.Context) (*protocol.ClientSession, error) {
	client := protocol.NewClient(&protocol.Implementation{Name: "agenta-test", Version: "test"}, nil)
	return client.Connect(ctx, &protocol.StreamableClientTransport{
		Endpoint: c.URL, HTTPClient: &http.Client{Transport: testBearerTransport(c.Token)},
	}, nil)
}

func testMCPConnect(t *testing.T, ctx context.Context, c mcpTestConfig) *protocol.ClientSession {
	t.Helper()
	session, err := c.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func testMCPTeam(t *testing.T, ctx context.Context, s *protocol.ClientSession, thread, workspace string) string {
	t.Helper()
	result, err := s.CallTool(ctx, &protocol.CallToolParams{
		Name: "agenta", Meta: protocol.Meta{"threadId": thread},
		Arguments: map[string]any{"method": "read", "workspace": workspace, "params": map[string]string{"ref": "team"}},
	})
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatal(result, err)
	}
	var identity struct {
		Team, Self string
		Members    []struct{ Directory string }
	}
	if err = json.Unmarshal([]byte(result.Content[0].(*protocol.TextContent).Text), &identity); err != nil || identity.Team == "" || identity.Self == "" {
		t.Fatal(result, err)
	}
	canonical, err := filepath.EvalSymlinks(workspace)
	if err != nil || len(identity.Members) == 0 || identity.Members[0].Directory != canonical {
		t.Fatalf("unexpected team workspace: %+v, want %s, %v", identity.Members, canonical, err)
	}
	return identity.Team
}

func TestMCPRejectsWorkerProvisioning(t *testing.T) {
	req := transport.Request{Method: "mcp.setup", Token: "worker"}
	if _, err := handleMCPControl(t.Context(), nil, "", req); err == nil {
		t.Fatal("worker was allowed to provision a desktop credential")
	}
}

func TestMCPOriginRespectsCredentialScope(t *testing.T) {
	workspace := t.TempDir()
	legacy := bus.Access{Directory: workspace, Session: "session:desktop"}
	call := mcp.Call{Method: "read", SessionID: "test"}
	if got, err := mcpOrigin(legacy, call); err != nil || got.directory != workspace || got.fallback != legacy.Session {
		t.Fatalf("lost the original scope: %+v, %v", got, err)
	}
	call.Workspace = t.TempDir()
	if _, err := mcpOrigin(legacy, call); err == nil {
		t.Fatal("legacy credential accessed a different workspace")
	}
	worker := bus.Access{Token: "worker"}
	if got, err := mcpOrigin(worker, call); err != nil || got != (requestOrigin{token: worker.Token}) {
		t.Fatalf("worker identity changed with the caller's workspace: %+v, %v", got, err)
	}
	if _, err := mcpOrigin(bus.Access{}, mcp.Call{Method: "help"}); err != nil {
		t.Fatalf("help required a workspace: %v", err)
	}
}

func TestDesktopSetupDoesNotPromoteScopedCredentials(t *testing.T) {
	dir := t.TempDir()
	b, err := bus.Open(filepath.Join(dir, "test.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	legacy := bus.Access{Directory: dir, Session: "session:desktop"}
	old, err := b.Grant(t.Context(), legacy)
	if err != nil {
		t.Fatal(err)
	}
	previous, _ := json.Marshal(old)
	req := transport.Request{Method: "mcp.setup", Root: legacy.Session, Directory: dir, Anchor: "block:temporary", Params: previous}
	v, err := handleMCPControl(t.Context(), b, "http://127.0.0.1:2200/mcp", req)
	if err != nil {
		t.Fatal(err)
	}
	if access, ok := b.Resolve(t.Context(), old); !ok || access != legacy {
		t.Fatal("setup changed the scope of an existing credential")
	}
	token := v.(map[string]string)["token"]
	if access, ok := b.Resolve(t.Context(), token); !ok || access != (bus.Access{Session: req.Root}) {
		t.Fatal("new credential was not global")
	}
}

func TestMCPPortCannotChangeBindAddress(t *testing.T) {
	for _, value := range []string{"65536", "-1", "0.0.0.0:8080", "localhost:http"} {
		t.Setenv("AGENTA_MCP_PORT", value)
		if l, err := listenMCP(); err == nil {
			_ = l.Close()
			t.Fatalf("invalid port accepted: %q", value)
		}
	}
}
