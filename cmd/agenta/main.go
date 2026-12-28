package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/extensions"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/config"
	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/transport"
)

var version = "dev"

const usage = `Usage: agenta <command>

  ` + planUsage + `
  agenta call <method> [JSON]  Call a bus method. Omit JSON to read piped input.
  ` + completionUsage + `
                               Print a shell completion script.
  agenta dashboard [--team ID | --all]
                               Watch an active team. Use --all to include team history.
  agenta status [--team ID | --all] [--json]
                               Show daemon status, a team snapshot or all teams.
  ` + waitUsage + `
                               Wait for queued Agenta events without acknowledging them.
  ` + installUsage + `
                               Install delegation plugins for detected or selected clients.
  ` + uninstallUsage + `
                               Remove Agenta plugins and keep task data.
  agenta stop                  Stop the local message bus.
  agenta paths                 Show the data, config and plans directories as JSON.
  agenta help                  Show this help.
  ` + helpUsage + `
                               Inspect an operation or a single field offline.
  agenta version               Show the installed version.

Topics: delegate, plan, team, receive, collect, worker, integrate.
Run agenta help plan to prepare an approved plan for write tasks.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	stop()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin *os.File, stdout io.Writer) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) > 1 {
			return runHelp(args[1:], stdout)
		}
		_, err := io.WriteString(stdout, usage)
		return err
	case "version", "-v", "--version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	case "completion":
		return writeCompletion(args[1:], stdout)
	case "__complete":
		for _, word := range completionWords(args[1:]) {
			if _, err := fmt.Fprintln(stdout, word); err != nil {
				return err
			}
		}
		return nil
	case "paths":
		if len(args) != 1 {
			return errors.New("usage: agenta paths")
		}
		data, err := paths.DataDir()
		if err != nil {
			return err
		}
		config, err := paths.ConfigDir()
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(map[string]string{
			"data": data, "config": config, "plans": filepath.Join(data, "plans"),
		})
	case "install", "uninstall":
		return runPluginCommand(ctx, args[0], args[1:], stdout)
	case "dashboard", "status":
		return runDashboard(ctx, args, stdout)
	case "wait":
		return runWait(ctx, args[1:], stdout)
	case "call":
		return runCall(ctx, args[1:], stdin, stdout)
	case "plan", "__daemon", "stop", "worker", "hook":
		return runLocal(ctx, args, stdin, stdout)
	default:
		return fmt.Errorf("unknown command %q. Run agenta help for usage", args[0])
	}
}

func runCall(ctx context.Context, args []string, stdin *os.File, out io.Writer) error {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("usage: agenta call <method> [JSON]")
	}
	method := args[0]
	if ownerMethod(method) {
		return fmt.Errorf("%s is reserved for owner control commands", method)
	}
	params, err := readCallParams(args[1:], stdin, stdin == nil || terminalFile(stdin))
	if err != nil {
		return err
	}
	if method == "help" {
		result, err := bus.Help(params)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	}
	source, err := readOrigin()
	if err != nil {
		return err
	}
	home, err := paths.DataDir()
	if err != nil {
		return err
	}
	local, err := resolveLocalPaths(home)
	if err != nil {
		return err
	}
	return local.callAndPrint(ctx, source.request(os.Getenv("AGENTA_REQUEST_ID"), method, params), out)
}

func runLocal(ctx context.Context, args []string, stdin *os.File, stdout io.Writer) error {
	home, err := paths.DataDir()
	if err != nil {
		return err
	}
	local, err := resolveLocalPaths(home)
	if err != nil {
		return err
	}
	switch args[0] {
	case "__daemon":
		if len(args) != 1 {
			return errors.New("unexpected daemon arguments")
		}
		return serve(ctx, local.home, local.socket)
	case "stop":
		if len(args) != 1 {
			return errors.New("usage: agenta stop")
		}
		return local.stop(ctx, stdout)
	case "worker":
		if len(args) == 3 && args[1] == "--opencode-config" {
			cli, server, err := extensions.OpenCodeConfig(args[2])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(stdout, cli+"\n"+server)
			return err
		}
		if len(args) != 2 || args[1] == "" {
			return errors.New("usage: agenta worker <ticket>")
		}
		return runWorker(ctx, local.home, args[1])
	case "hook":
		if len(args) != 2 || args[1] == "" {
			return errors.New("usage: agenta hook <provider>")
		}
		origin, err := readOrigin()
		if err != nil {
			return err
		}
		return hook(args[1], stdin, stdout, func(method string, params json.RawMessage) (json.RawMessage, error) {
			return local.call(ctx, origin.request("", method, params))
		})
	case "plan":
		return local.plan(ctx, args[1:], stdout)
	default:
		return fmt.Errorf("unknown local command %q", args[0])
	}
}

func terminalFile(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func readCallParams(args []string, stdin io.Reader, terminal bool) (json.RawMessage, error) {
	const limit = 1 << 20
	var data []byte
	switch {
	case len(args) > 1:
		return nil, errors.New("usage: agenta call <method> [JSON]")
	case len(args) == 1:
		data = []byte(args[0])
	case !terminal:
		var err error
		data, err = io.ReadAll(io.LimitReader(stdin, limit+1))
		if err != nil {
			return nil, fmt.Errorf("read call parameters: %w", err)
		}
	}
	if len(data) > limit {
		return nil, errors.New("call parameters exceed 1 MiB")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return json.RawMessage("{}"), nil
	}
	if data[0] != '{' || !json.Valid(data) {
		return nil, errors.New("call parameters must be one JSON object")
	}
	return json.RawMessage(data), nil
}

type requestOrigin struct {
	token, fallback, directory, anchor   string
	mainAgent, mainSession, sessionTitle string
}

func namedSession() string {
	if session := os.Getenv("AGENTA_SESSION"); session != "" {
		return "session:" + session
	}
	return ""
}

func readOrigin() (requestOrigin, error) {
	if token := os.Getenv("AGENTA_TOKEN"); token != "" {
		return requestOrigin{token: token}, nil
	}
	directory := os.Getenv("AGENTA_WORKSPACE")
	if directory == "" {
		directory = "."
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return requestOrigin{}, fmt.Errorf("resolve workspace: %w", err)
	}
	directory, err = canonicalWorkspace(directory)
	if err != nil {
		return requestOrigin{}, err
	}
	anchor := os.Getenv("REX_BLOCK")
	fallback := namedSession()
	o := requestOrigin{directory: directory, anchor: anchor, fallback: fallback}
	if fallback == "" {
		o.fallback = "workspace"
		if anchor != "" {
			o.fallback = "rex:" + anchor
		}
	}
	o.mainAgent, o.mainSession = hostSession()
	if o.mainAgent != "" {
		o.sessionTitle = origin.DisplayText(os.Getenv("AGENTA_SESSION_TITLE"))
		if fallback == "" && o.mainSession != "" {
			o.fallback = "thread:" + o.mainSession
		}
	} else {
		o.mainSession = strings.TrimPrefix(fallback, "session:")
	}
	return o, nil
}

// Prefer explicit host integration metadata to variables inherited from a
// parent terminal. Only native conversation IDs can be used for push.
func hostSession() (string, string) {
	session := origin.DisplayText(os.Getenv("AGENTA_MAIN_SESSION"))
	switch strings.ToLower(os.Getenv("AGENTA_MAIN_AGENT")) {
	case "pi":
		return "Pi", session
	case "omp":
		return "OMP", session
	case "claude", "claude code":
		return "Claude Code", session
	case "agy", "antigravity":
		return "Antigravity", session
	case "opencode":
		if origin.ValidOpenCodeID(session) {
			return "OpenCode", session
		}
	case "codex":
		if origin.IsNativeID(session) {
			return "Codex", session
		}
	}
	if id := os.Getenv("OPENCODE_SESSION_ID"); origin.ValidOpenCodeID(id) {
		return "OpenCode", id
	}
	if id := origin.DisplayText(os.Getenv("PI_SESSION_ID")); id != "" {
		if strings.Contains(os.Getenv("PI_SESSION_FILE"), "/.omp/") || os.Getenv("OMP_PROFILE") != "" || os.Getenv("PI_TOOL_CALL_ID") != "" {
			return "OMP", id
		}
		return "Pi", id
	}
	if id := os.Getenv("CLAUDE_CODE_SESSION_ID"); origin.IsNativeID(id) {
		return "Claude Code", id
	}
	if id := os.Getenv("CODEX_THREAD_ID"); origin.IsNativeID(id) {
		return "Codex", id
	}
	return "", ""
}

func canonicalWorkspace(directory string) (string, error) {
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		return "", fmt.Errorf("inspect workspace: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("workspace must be a directory")
	}
	return directory, nil
}

func (o requestOrigin) request(requestID, method string, params json.RawMessage) transport.Request {
	if requestID == "" {
		requestID = rand.Text()
	}
	return transport.Request{
		Token: o.token, Root: o.fallback, Directory: o.directory, Anchor: o.anchor,
		MainAgent: o.mainAgent, MainSession: o.mainSession, SessionTitle: o.sessionTitle,
		Method: method, RequestID: requestID, Params: params,
	}
}

type localPaths struct {
	home, socket string
}

func resolveLocalPaths(home string) (localPaths, error) {
	return resolveLocalPathsWith(home, privateDirectory)
}

func resolveLocalPathsWith(home string, checkDir func(string) error) (localPaths, error) {
	if home == "" {
		return localPaths{}, errors.New("missing Agenta data directory")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return localPaths{}, fmt.Errorf("resolve Agenta home: %w", err)
	}
	if err := checkDir(home); err != nil {
		return localPaths{}, err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return localPaths{}, fmt.Errorf("resolve Agenta home: %w", err)
	}
	socket := filepath.Join(home, "bus.sock")
	if len(socket) >= len(syscall.RawSockaddrUnix{}.Path) {
		sum := sha256.Sum256([]byte(home))
		dir := filepath.Join("/tmp", fmt.Sprintf("agenta-%d-%x", os.Geteuid(), sum[:8]))
		if err := checkDir(dir); err != nil {
			return localPaths{}, err
		}
		socket = filepath.Join(dir, "bus.sock")
	}
	return localPaths{home: home, socket: socket}, nil
}

func privateDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create Agenta directory %q: %w", dir, err)
	}
	return checkPrivateDirectory(dir)
}

func checkPrivateDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect Agenta directory %q: %w", dir, err)
	}
	if !info.IsDir() || !privateOwner(info) {
		return fmt.Errorf("the Agenta directory %q must be private and owned by the current user", dir)
	}
	return nil
}

func privateOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && info.Mode().Perm()&0o077 == 0
}

func (p localPaths) call(ctx context.Context, request transport.Request) (json.RawMessage, error) {
	return callWithAutostart(ctx, p.socket, request, p.start)
}

func (p localPaths) callAndPrint(ctx context.Context, request transport.Request, output io.Writer) error {
	raw, err := p.call(ctx, request)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, string(raw))
	return err
}

func callWithAutostart(ctx context.Context, socket string, request transport.Request, start func() error) (json.RawMessage, error) {
	result, err := transport.Call(ctx, socket, request)
	if !errors.Is(err, transport.ErrUnavailable) {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	retry := time.NewTicker(30 * time.Millisecond)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, fmt.Errorf("wait for Agenta daemon. See daemon.log in the Agenta home directory: %w", err)
		case <-retry.C:
			result, err = transport.Call(ctx, socket, request)
			if !errors.Is(err, transport.ErrUnavailable) {
				return result, err
			}
		}
	}
}

func (p localPaths) start() error {
	if _, err := config.Load(); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate Agenta executable: %w", err)
	}
	log, err := os.OpenFile(filepath.Join(p.home, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return fmt.Errorf("open Agenta daemon log: %w", err)
	}
	defer func() { _ = log.Close() }()
	info, err := log.Stat()
	if err != nil {
		return fmt.Errorf("inspect Agenta daemon log: %w", err)
	}
	if !info.Mode().IsRegular() || !privateOwner(info) {
		return errors.New("the Agenta daemon log must be a private regular file owned by the current user")
	}
	command := exec.Command(binary, "__daemon")
	command.Dir = p.home
	command.Env = daemonEnvironment(command.Environ(), p.home)
	command.Stdout = log
	command.Stderr = log
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start Agenta daemon: %w", err)
	}
	go func() { _ = command.Wait() }()
	return nil
}

func daemonEnvironment(env []string, home string) []string {
	result := []string{"AGENTA_HOME=" + home}
	for _, variable := range env {
		key, _, _ := strings.Cut(variable, "=")
		switch key {
		case "AGENTA_HOME", "AGENTA_TOKEN", "AGENTA_SESSION", "AGENTA_REQUEST_ID", "AGENTA_WORKSPACE", "CODEX_THREAD_ID", "PI_SESSION_ID", "PI_SESSION_FILE", "PI_TOOL_CALL_ID", "OPENCODE_SESSION_ID", "CLAUDE_CODE_SESSION_ID",
			"AGENTA_MAIN_AGENT", "AGENTA_MAIN_SESSION", "AGENTA_SESSION_TITLE",
			"REX_BLOCK", "REX_CLIENT", "REX_SERVER":
		default:
			result = append(result, variable)
		}
	}
	return result
}
