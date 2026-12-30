package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestUsageAdvertisesPlanHelp(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"help"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"agenta help plan", "write tasks"} {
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
	clearNativeHost(t)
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
	request := func(o requestOrigin) transport.Request {
		return o.request("call-id", "help", json.RawMessage(`{"root":"fake"}`))
	}
	if q := request(cli); q.Root != "workspace" || q.Directory != resolved || q.RequestID != "call-id" {
		t.Fatalf("unexpected local request %+v", q)
	}

	t.Setenv("AGENTA_SESSION", "shared-session")
	t.Setenv("REX_BLOCK", "block:anchor")
	configured, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	if explicit := request(configured); explicit.Root != "session:shared-session" || explicit.Anchor != "block:anchor" {
		t.Fatalf("unexpected configured request %+v", explicit)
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
	if request(anchored).Root == request(unanchored).Root {
		t.Fatal("Rex block should scope CLI calls")
	}

	t.Setenv("AGENTA_TOKEN", "worker-capability")
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(workspace, "missing"))
	worker, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}
	workerRequest := worker.request("", "next", nil)
	if workerRequest.Token != "worker-capability" || workerRequest.Root != "" || workerRequest.Anchor != "" || workerRequest.Directory != "" || workerRequest.RequestID == "" {
		t.Fatalf("unexpected worker request %+v", workerRequest)
	}
	other := worker.request("", "next", nil)
	if workerRequest.RequestID == other.RequestID {
		t.Fatal("generated request ID was reused")
	}
}

func clearNativeHost(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AGENTA_MAIN_AGENT", "AGENTA_MAIN_SESSION", "PI_SESSION_ID", "PI_SESSION_FILE", "PI_TOOL_CALL_ID", "OMP_PROFILE", "OPENCODE_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "ANTIGRAVITY_CONVERSATION_ID"} {
		t.Setenv(key, "")
	}
}

func TestNativeShellSessionIdentity(t *testing.T) {
	clearNativeHost(t)
	const uuid = "abc12345-1234-1234-abcd-abc123456789"
	for _, tc := range []struct{ agent, key, id, extra, value string }{
		{"Pi", "PI_SESSION_ID", "pi-1", "", ""},
		{"OMP", "PI_SESSION_ID", "omp-1", "PI_SESSION_FILE", "/home/user/.omp/agent/sessions/one.jsonl"},
		{"OMP", "PI_SESSION_ID", "omp-2", "PI_TOOL_CALL_ID", "tool-42"},
		{"OpenCode", "OPENCODE_SESSION_ID", "ses_one", "", ""},
		{"Claude Code", "CLAUDE_CODE_SESSION_ID", uuid, "", ""},
		{"Antigravity", "ANTIGRAVITY_CONVERSATION_ID", uuid, "", ""},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			t.Setenv(tc.key, tc.id)
			if tc.extra != "" {
				t.Setenv(tc.extra, tc.value)
			}
			if name, id := hostSession(); name != tc.agent || id != tc.id {
				t.Fatalf("identity %q %q, want %q %q", name, id, tc.agent, tc.id)
			}
		})
	}
	t.Run("rejects malformed antigravity conversation id", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "bad\nid")
		if name, id := hostSession(); name != "" || id != "" {
			t.Fatalf("accepted malformed antigravity ID: %q %q", name, id)
		}
	})
	env := daemonEnvironment([]string{
		"PI_SESSION_ID=one", "PI_TOOL_CALL_ID=two", "PI_SESSION_FILE=file",
		"ANTIGRAVITY_CONVERSATION_ID=" + uuid, "ANTIGRAVITY_PROJECT_ID=proj",
		"ANTIGRAVITY_LS_ADDRESS=127.0.0.1:1234", "ANTIGRAVITY_CSRF_TOKEN=secret",
	}, "home")
	if len(env) != 1 {
		t.Fatalf("session metadata leaked to daemon: %q", env)
	}
}

func TestLocalMainSessionMetadata(t *testing.T) {
	clearNativeHost(t)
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
			wantAgent: "Codex", wantSession: codexThread, wantRoot: "thread:" + codexThread,
		},
		{
			name: "Claude plugin", agent: "claude", session: "abc12345-1234-1234-abcd-abc123456780", wantAgent: "Claude Code", wantSession: "abc12345-1234-1234-abcd-abc123456780", wantRoot: "thread:abc12345-1234-1234-abcd-abc123456780",
		}, {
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
			req := env.request("call-id", "help", nil)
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
	t.Run("owner", func(t *testing.T) { testAutostart(t, "") })
	t.Run("worker", func(t *testing.T) { testAutostart(t, "worker") })
}

func testAutostart(t *testing.T, token string) {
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
	start := func(context.Context, bool) error {
		starts++
		go func() {
			done <- transport.Serve(ctx, settings.socket, func(_ context.Context, req transport.Request) (any, error) {
				if req.Method == daemonStatusMethod {
					return daemonStatus{Running: true, Version: version}, nil
				}
				if req.Method == "error" {
					return nil, errors.New("handler refused")
				}
				return req.RequestID, nil
			})
		}()
		return nil
	}
	v, err := settings.callWithAutostart(ctx, transport.Request{Token: token, Method: "test", RequestID: "request"}, start)
	if err != nil || string(v) != `"request"` || starts != 1 {
		t.Fatalf("initial call = %s, %v; starts = %d", v, err, starts)
	}
	_, err = settings.callWithAutostart(ctx, transport.Request{Token: token, Method: "error"}, start)
	if err == nil || err.Error() != "handler refused" || starts != 1 {
		t.Fatalf("failed call = %v; starts = %d", err, starts)
	}
	if token == "" {
		return
	}
	// A running daemon must be reachable even if a worker cannot open the lock.
	lock := filepath.Join(settings.home, "startup.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"receive", "block", "event"} {
		got, err := settings.callWithAutostart(ctx, transport.Request{Token: token, Method: method, RequestID: method}, start)
		if err != nil || string(got) != strconv.Quote(method) || starts != 1 {
			t.Fatalf("worker %s: %s, %v; starts = %d", method, got, err, starts)
		}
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
			"XDG_DATA_HOME="+data, "XDG_CONFIG_HOME="+config)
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
	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"help", "plan"}, {"call", "help", "{}"}} {
		out, err := run(ctx, args...)
		if err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		if args[0] == "status" && len(args) == 1 && !strings.Contains(string(out), "not running") {
			t.Fatal(string(out))
		}
		if len(args) > 1 && args[0] == "status" && strings.TrimSpace(string(out)) != "{\"running\":false}" {
			t.Fatal(string(out))
		}
	}
	if _, err := os.Stat(filepath.Join(home, "daemon.log")); !os.IsNotExist(err) {
		t.Fatal("passive commands started a daemon")
	}
	if out, err := run(ctx, "call", "read", "{\"ref\":\"self\"}"); err != nil || !json.Valid(out) {
		t.Fatalf("read: %s %v", out, err)
	}
	var status daemonStatus
	if out, err := run(ctx, "status", "--json"); err != nil || json.Unmarshal(out, &status) != nil || !status.Running || status.PID <= 0 || status.IdleTimeout != "30m0s" {
		t.Fatalf("status %s %v", out, err)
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
	if out, err := run(ctx, "stop"); err != nil || !strings.Contains(string(out), "acknowledged") {
		t.Fatalf("owner stop did not acknowledge: %v\n%s", err, out)
	}
	awaitDaemonStop(t, ctx, paths)

	if out, err := run(ctx, "call", "read", "{\"ref\":\"self\"}"); err != nil || !json.Valid(out) {
		log, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
		t.Fatalf("restart after stopping: %v\n%s\n%s", err, out, log)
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
	local := localPaths{home: home, socket: socket}
	result, err := local.callWithAutostart(ctx, transport.Request{Method: "help"}, func(context.Context, bool) error { return nil })
	if err != nil || !json.Valid(result) {
		t.Fatalf("restart did not become ready after the lock was released: %s, %v", result, err)
	}
}

func TestDaemonExitsAfterIdleAndRestarts(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "agenta-idle-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	t.Setenv("XDG_CONFIG_HOME", root)
	if err := os.MkdirAll(filepath.Join(root, "agenta"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agenta", "config.toml"), []byte("[daemon]\nidle_timeout='200ms'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	local, err := resolveLocalPaths(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	var original string
	for range 2 {
		done := make(chan error, 1)
		go func() { done <- serve(ctx, local.home, local.socket) }()
		var data json.RawMessage
		for {
			select {
			case err := <-done:
				t.Fatalf("daemon failed before call: %v", err)
			default:
			}
			data, err = transport.Call(ctx, local.socket, transport.Request{Method: "read", Params: json.RawMessage("{\"ref\":\"self\"}"), Root: "thread:fixture", Directory: root})
			if !errors.Is(err, transport.ErrUnavailable) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		var self struct{ Team string }
		if err != nil || json.Unmarshal(data, &self) != nil || self.Team == "" || original != "" && self.Team != original {
			t.Fatalf("self %s: %v", data, err)
		}
		original = self.Team
		if err := <-done; err != nil || ctx.Err() != nil {
			t.Fatalf("idle exit %v %v", err, ctx.Err())
		}
		awaitDaemonStop(t, ctx, local)
	}
}
