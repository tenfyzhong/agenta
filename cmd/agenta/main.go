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

	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/transport"
)

var version = "dev"

const usage = `Usage: agenta <command>

  agenta call <method> [JSON]  Call a bus method. Omit JSON to read piped input.
  agenta mcp setup [--dry-run] [all|CLIENT ...]
                               Configure detected clients or select codex, claude, agy, opencode, pi, omp.
  agenta mcp config            Start the service and issue a workspace HTTP URL and bearer token.
  agenta mcp revoke            Revoke desktop MCP tokens for this workspace.
  agenta start                 Start the local service and print its MCP URL.
  agenta serve                 Run the bus and Streamable HTTP MCP service in the foreground.
  agenta stop                  Stop the local message bus.
  agenta paths                 Show the data, config and plans directories as JSON.
  agenta worker <ticket>       Launch the worker described by a local ticket.
  agenta hook <provider>       Forward a worker lifecycle event from stdin.
  agenta help                  Show this help.
  agenta version               Show the installed version.

Run agenta call help for the available bus methods.
Run agenta call help '{"topic":"plan"}' to prepare an approved plan for write tasks.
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
		_, err := io.WriteString(stdout, usage)
		return err
	case "version", "-v", "--version":
		_, err := fmt.Fprintln(stdout, version)
		return err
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
	case "serve", "start", "stop", "mcp", "worker", "hook", "call":
		if args[0] == "mcp" && len(args) > 1 && args[1] == "setup" {
			return setupMCP(ctx, args[2:], stdout)
		}
		return runLocal(ctx, args, stdin, stdout)
	default:
		return fmt.Errorf("unknown command %q. Run agenta help for usage", args[0])
	}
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
	case "serve":
		if len(args) != 1 {
			return errors.New("usage: agenta serve")
		}
		return serve(ctx, local.home, local.socket)
	case "stop":
		if len(args) != 1 {
			return errors.New("usage: agenta stop")
		}
		return local.stop(ctx, stdout)
	case "start":
		if len(args) != 1 {
			return errors.New("usage: agenta start")
		}
		return local.mcpControl(ctx, endpointMethod, stdout)
	case "mcp":
		if len(args) != 2 || (args[1] != "config" && args[1] != "revoke") {
			return errors.New("usage: agenta mcp <setup|config|revoke>")
		}
		return local.mcpControl(ctx, "mcp."+args[1], stdout)
	case "worker":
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
		return hook(ctx, args[1], func(method string, params json.RawMessage) error {
			_, err := local.call(ctx, origin.request("", "", method, params))
			return err
		})
	case "call":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
			return errors.New("usage: agenta call <method> [JSON]")
		}
		if ownerMethod(args[1]) {
			return fmt.Errorf("%s is reserved for owner control commands", args[1])
		}
		params, err := readCallParams(args[2:], stdin, terminalFile(stdin))
		if err != nil {
			return err
		}
		origin, err := readOrigin()
		if err != nil {
			return err
		}
		result, err := local.call(ctx, origin.request("", os.Getenv("AGENTA_REQUEST_ID"), args[1], params))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(result))
		return err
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
	token, fallback, directory, anchor string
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
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return requestOrigin{}, fmt.Errorf("resolve workspace: %w", err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		return requestOrigin{}, fmt.Errorf("inspect workspace: %w", err)
	}
	if !info.IsDir() {
		return requestOrigin{}, errors.New("workspace must be a directory")
	}
	anchor := os.Getenv("REX_BLOCK")
	var fallback string
	switch session := os.Getenv("AGENTA_SESSION"); {
	case session != "":
		fallback = "session:" + session
	case anchor != "":
		fallback = "rex:" + anchor
	default:
		fallback = "workspace"
	}
	return requestOrigin{fallback: fallback, directory: directory, anchor: anchor}, nil
}

func (o requestOrigin) request(thread, requestID, method string, params json.RawMessage) transport.Request {
	if requestID == "" {
		requestID = rand.Text()
	}
	root := o.fallback
	if o.token == "" && thread != "" {
		root = "thread:" + thread
	}
	return transport.Request{
		Token: o.token, Root: root, Directory: o.directory, Anchor: o.anchor,
		Method: method, RequestID: requestID, Params: params,
	}
}

type localPaths struct {
	home, socket string
}

func resolveLocalPaths(home string) (localPaths, error) {
	if home == "" {
		return localPaths{}, errors.New("missing Agenta data directory")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return localPaths{}, fmt.Errorf("resolve Agenta home: %w", err)
	}
	if err := privateDirectory(home); err != nil {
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
		if err := privateDirectory(dir); err != nil {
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
	command := exec.Command(binary, "serve")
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
		case "AGENTA_HOME", "AGENTA_TOKEN", "AGENTA_SESSION", "AGENTA_REQUEST_ID", "AGENTA_WORKSPACE", "AGENTA_MCP_URL", "AGENTA_MCP_TOKEN",
			"REX_BLOCK", "REX_CLIENT", "REX_SERVER":
		default:
			result = append(result, variable)
		}
	}
	return result
}
