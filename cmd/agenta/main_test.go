package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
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
	mcpA, err := readOrigin("stdio-a")
	if err != nil {
		t.Fatal(err)
	}
	mcpB, err := readOrigin("stdio-b")
	if err != nil {
		t.Fatal(err)
	}
	request := func(o requestOrigin, thread string) transport.Request {
		return o.request(thread, "call-id", "help", json.RawMessage(`{"root":"fake"}`))
	}
	isolatedA := request(mcpA, "")
	isolatedB := request(mcpB, "")
	if isolatedA.Root == "" || isolatedA.Root == isolatedB.Root || isolatedA.Directory != resolved {
		t.Fatalf("unexpected fallback requests %+v and %+v", isolatedA, isolatedB)
	}
	a, b := request(mcpA, "thread-a"), request(mcpA, "thread-b")
	if a.Root == b.Root || a.Root == isolatedA.Root || a.Root == "fake" || a.RequestID != "call-id" {
		t.Fatalf("unexpected thread requests %+v and %+v", a, b)
	}
	if afterRestart := request(mcpB, "thread-a"); a.Root != afterRestart.Root {
		t.Fatalf("same thread changed scope across processes: %+v and %+v", a, afterRestart)
	}

	t.Setenv("AGENTA_SESSION", "shared-session")
	t.Setenv("REX_BLOCK", "block:anchor")
	configured, err := readOrigin("otherstdio")
	if err != nil {
		t.Fatal(err)
	}
	cli, err := readOrigin("")
	if err != nil {
		t.Fatal(err)
	}
	if explicit := request(configured, ""); explicit.Root == isolatedA.Root || explicit.Root != request(cli, "").Root || explicit.Anchor != "block:anchor" {
		t.Fatalf("unexpected configured request %+v", explicit)
	}
	if native := request(configured, "thread-a"); native.Root != a.Root {
		t.Fatalf("configured fallback overrode thread: %+v", native)
	}

	t.Setenv("AGENTA_SESSION", "")
	anchored, err := readOrigin("")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "")
	unanchored, err := readOrigin("")
	if err != nil {
		t.Fatal(err)
	}
	if request(anchored, "").Root == request(unanchored, "").Root {
		t.Fatal("Rex block should scope CLI calls")
	}

	t.Setenv("AGENTA_TOKEN", "worker-capability")
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(workspace, "missing"))
	worker, err := readOrigin("ignored")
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
		// The CLI resolves XDG paths, while the MCP client below uses the
		// equivalent explicit home that a detached worker receives.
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
	if out, err := run(ctx, "call", "help"); err != nil || !json.Valid(out) {
		t.Fatalf("autostart and call help: %v\n%s", err, out)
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
	command := exec.CommandContext(ctx, binary, "mcp")
	command.Env = append(daemonEnvironment(os.Environ(), home), "AGENTA_WORKSPACE="+root)
	client := protocol.NewClient(&protocol.Implementation{Name: "agenta-stop-test", Version: "test"}, nil)
	session, err := client.Connect(ctx, &protocol.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	// Prove that the real bridge passes the bus result through as JSON, scoped
	// to the caller thread across multiple calls on this stdio connection.
	roots := map[string]string{}
	for _, thread := range []string{"example-a", "example-b", "example-a"} {
		result, e := session.CallTool(ctx, &protocol.CallToolParams{Name: "agenta", Meta: protocol.Meta{"threadId": thread}, Arguments: json.RawMessage(`{"method":"read","params":{"ref":"self"}}`)})
		if e != nil || result.IsError || len(result.Content) != 1 {
			t.Fatal(result, e)
		}
		var identity struct{ Team, Self string }
		if e = json.Unmarshal([]byte(result.Content[0].(*protocol.TextContent).Text), &identity); e != nil || identity.Team == "" || identity.Self == "" {
			t.Fatal(e, result)
		}
		if previous := roots[thread]; previous != "" && previous != identity.Team {
			t.Fatal("unstable root")
		}
		roots[thread] = identity.Team
	}
	if roots["example-a"] == roots["example-b"] {
		t.Fatal("two threads shared a team")
	}
	t.Run("plan review over the shared MCP connection", func(t *testing.T) {
		call := func(thread, method string, params map[string]string, wantError bool) string {
			t.Helper()
			res, err := session.CallTool(ctx, &protocol.CallToolParams{
				Name: "agenta", Meta: protocol.Meta{"threadId": thread},
				Arguments: map[string]any{"method": method, "params": params},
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
		response = call("example-a", "plan.create", map[string]string{"plan": "# Test plan"}, false)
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
	mcpResult, err := session.CallTool(ctx, &protocol.CallToolParams{
		Name:      "agenta",
		Arguments: json.RawMessage(`{"method":"stop"}`),
	})
	if err != nil || mcpResult == nil || !mcpResult.IsError {
		t.Fatalf("MCP tool could stop the daemon: %+v, %v", mcpResult, err)
	}
	if out, err := run(ctx, "stop"); err != nil || !strings.Contains(string(out), "acknowledged") {
		t.Fatalf("owner stop did not acknowledge: %v\n%s", err, out)
	}
	awaitDaemonStop(t, ctx, paths)

	if out, err := run(ctx, "call", "help"); err != nil || !json.Valid(out) {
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
	result, err := callWithAutostart(ctx, socket, transport.Request{Method: "help"}, func() error { return nil })
	if err != nil || !json.Valid(result) {
		t.Fatalf("restart did not become ready after the lock was released: %s, %v", result, err)
	}
}
