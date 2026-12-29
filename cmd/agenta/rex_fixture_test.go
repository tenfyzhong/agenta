package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const (
	rexFixtureAnchor  = "block:fixture-anchor"
	rexFixtureSession = "session:fixture"
	rexFixtureWorker  = "block:fixture-worker"
	rexFixtureBoard   = "block:fixture-dashboard"
	rexFixtureWindow  = "window:fixture"
)

func rexFixtureView() error {
	layer := fields{"layout": fields{"block_id": rexFixtureAnchor}}
	window := fields{"window_id": rexFixtureWindow, "layers": []fields{layer}}
	return json.NewEncoder(os.Stdout).Encode(fields{"windows": []fields{window}})
}

// Implement the Rex calls used to add a worker and dashboard to the fixture session.
// Running the worker synchronously lets the fixture reap it on exit.
func runRexFixture(workspace string) error {
	args := os.Args[1:]
	if len(args) != 5 || !slices.Equal(args[:3], []string{"--autostart=false", "api", "call"}) || args[4] != "-" {
		return fmt.Errorf("unexpected Rex fixture arguments: %v", args)
	}
	switch args[3] {
	case "target.resolve":
		var req struct{ Kinds, Queries []string }
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		if !slices.Equal(req.Kinds, []string{"block"}) || !slices.Equal(req.Queries, []string{rexFixtureAnchor}) {
			return fmt.Errorf("unexpected Rex fixture target: %+v", req)
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"results": []map[string]any{{
				"status": "resolved",
				"target": map[string]string{"block_id": rexFixtureAnchor, "session_id": rexFixtureSession, "window_id": rexFixtureWindow},
			}},
		})
	case "session.view":
		return rexFixtureView()
	case "session.new_split":
		return launchRexFixtureWorker(workspace)
	case "session.list_blocks":
		var req struct {
			SessionID string `json:"session_id"`
		}
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		if req.SessionID != rexFixtureSession {
			return fmt.Errorf("unexpected Rex fixture block list target: %s", req.SessionID)
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"blocks": []any{}})
	case "session.new_window":
		return launchRexFixtureDashboard(workspace)
	case "session.move_window":
		var req map[string]string
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		if req["session_id"] != rexFixtureSession || req["window_id"] != "window:fixture-dashboard" || req["before_window_id"] != rexFixtureWindow {
			return fmt.Errorf("unexpected Rex dashboard move: %v", req)
		}
		marker := filepath.Join(filepath.Dir(workspace), rexFixtureDashboardMarker)
		if err := os.Rename(marker+".pending", marker); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(fields{})
	default:
		return fmt.Errorf("unexpected Rex fixture method: %s", args[3])
	}
}

func launchRexFixtureDashboard(workspace string) error {
	var req struct {
		SessionID   string `json:"session_id"`
		WindowLabel string `json:"window_label"`
		Focus       *bool
		Layout      struct {
			Block struct {
				Label, Flavor string
				Options       struct {
					CWD, Shell string
					Command    []string
					Exit       struct {
						OnCompletion bool `json:"on_completion"`
					}
				}
			}
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return err
	}
	block := req.Layout.Block
	opts := block.Options
	if req.SessionID != rexFixtureSession || req.WindowLabel != rexDashboardWindowLabel ||
		req.Focus == nil || *req.Focus || block.Flavor != "com.superlogical.terminal.shell" ||
		opts.CWD != workspace || opts.Shell != "none" || !opts.Exit.OnCompletion {
		return fmt.Errorf("unexpected Rex fixture dashboard window")
	}
	root := filepath.Dir(workspace)
	home := filepath.Join(root, "data", "agenta")
	if len(opts.Command) != 6 || !slices.Equal(opts.Command[:5], []string{
		"/usr/bin/env", "AGENTA_HOME=" + home, filepath.Join(root, "agenta"), "dashboard", "--team",
	}) || block.Label != rexDashboardBlockPrefix+opts.Command[5] {
		return fmt.Errorf("unexpected Rex fixture dashboard command")
	}
	if err := os.WriteFile(filepath.Join(root, rexFixtureDashboardMarker+".pending"), []byte(opts.Command[5]), 0o600); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"window_id": "window:fixture-dashboard", "block_ids": []string{rexFixtureBoard},
	})
}

func launchRexFixtureWorker(workspace string) error {
	var req struct {
		SessionID string `json:"session_id"`
		AnchorID  string `json:"anchor_id"`
		Layout    struct {
			Block struct {
				Flavor  string
				Options struct {
					Command    []string
					CWD, Shell string
					Exit       struct {
						OnCompletion bool `json:"on_completion"`
					}
				}
			}
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return err
	}
	if req.SessionID != rexFixtureSession || req.AnchorID != rexFixtureAnchor {
		return fmt.Errorf("unexpected Rex fixture split target")
	}
	block := req.Layout.Block
	opts := block.Options
	if block.Flavor != "com.superlogical.terminal.shell" || opts.CWD != workspace || opts.Shell != "none" || len(opts.Command) == 0 || !opts.Exit.OnCompletion {
		return fmt.Errorf("unexpected Rex fixture terminal configuration")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	shell := os.Getenv("FIXTURE_SHELL")
	cmd := exec.CommandContext(ctx, opts.Command[0], opts.Command[1:]...)
	cmd.Dir = workspace
	// Model a GUI server whose hook tools and exported variables are only
	// available after the user's login and interactive startup files run.
	cmd.Env = append(os.Environ(), "PATH=/usr/bin:/bin", "AGENTA_LOGIN_SHELL="+shell, "REX_BLOCK="+rexFixtureWorker)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("run Agenta fixture worker: %w\n%s", err, out)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string][]string{"block_ids": {rexFixtureWorker}})
}

func writeRexFixtureShell(t *testing.T, shell, shellHome, config string) {
	t.Helper()
	path := filepath.Join(shellHome, ".bash_profile")
	body := `export PATH="$FIXTURE_BIN:/usr/bin:/bin"
export FIXTURE_SHELL_STARTS=$((${FIXTURE_SHELL_STARTS:-0} + 1))
case "$-" in *i*) export FIXTURE_SHELL_READY=1;; esac
if shopt -q login_shell; then export FIXTURE_LOGIN_READY=1; fi
codex() {
    FIXTURE_SHELL_WRAPPED=1 "$FIXTURE_BIN/codex" "$@"
}
`
	if filepath.Base(shell) == "fish" {
		path = filepath.Join(config, "fish", "config.fish")
		body = `set -gx PATH "$FIXTURE_BIN" /usr/bin /bin
set -q FIXTURE_SHELL_STARTS; or set -gx FIXTURE_SHELL_STARTS 0
set -gx FIXTURE_SHELL_STARTS (math "$FIXTURE_SHELL_STARTS + 1")
if status is-interactive
    set -gx FIXTURE_SHELL_READY 1
end
if status is-login
    set -gx FIXTURE_LOGIN_READY 1
end
function codex
    set -lx FIXTURE_SHELL_WRAPPED 1
    command "$FIXTURE_BIN/codex" $argv
end
`
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runRexIsolatedClient() error {
	bin, socket := os.Getenv("FIXTURE_REX_BIN"), os.Getenv("FIXTURE_REX_SOCKET")
	if !filepath.IsAbs(bin) || !filepath.IsAbs(socket) {
		return fmt.Errorf("missing isolated Rex endpoint")
	}
	cmd := exec.Command(bin, append([]string{"-S", "unix://" + socket}, os.Args[1:]...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	args := os.Args[1:]
	if len(args) == 5 && slices.Equal(args[:3], []string{"--autostart=false", "api", "call"}) && args[4] == "-" &&
		(args[3] == "session.new_split" || args[3] == "session.new_window" || args[3] == "session.create") {
		input, err := isolatedRexTerminalInput()
		if err != nil {
			return err
		}
		cmd.Stdin = bytes.NewReader(input)
	}
	return cmd.Run()
}

func isolatedRexTerminalInput() ([]byte, error) {
	var req map[string]any
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return nil, err
	}
	window := req
	if initial, ok := req["initial_windows"].([]any); ok && len(initial) == 1 {
		window, _ = initial[0].(map[string]any)
	}
	layout, _ := window["layout"].(map[string]any)
	block, _ := layout["block"].(map[string]any)
	options, _ := block["options"].(map[string]any)
	args, _ := options["command"].([]any)
	if len(args) == 0 || options["shell"] != "none" {
		return nil, fmt.Errorf("expected a direct Rex terminal command")
	}

	// Rex can reset HOME and SHELL to the account defaults. Set fixture
	// values at the command boundary before the terminal process starts.
	prefix := []any{"/usr/bin/env"}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		value := os.Getenv(key)
		if !filepath.IsAbs(value) {
			return nil, fmt.Errorf("missing isolated Rex fixture directory for %s", key)
		}
		prefix = append(prefix, key+"="+value)
	}
	shell, bin := os.Getenv("FIXTURE_SHELL"), os.Getenv("FIXTURE_BIN")
	if !filepath.IsAbs(shell) || !filepath.IsAbs(bin) {
		return nil, fmt.Errorf("missing isolated Rex fixture shell or executables")
	}
	prefix = append(prefix, "AGENTA_LOGIN_SHELL="+shell, "PATH="+bin)
	if role := os.Getenv("FIXTURE_ROLE"); role != "" {
		prefix = append(prefix, "FIXTURE_ROLE="+role)
	}
	for _, key := range []string{"FIXTURE_REX_BIN", "FIXTURE_REX_SOCKET", "FIXTURE_DASHBOARD_GATE"} {
		if value := os.Getenv(key); value != "" {
			prefix = append(prefix, key+"="+value)
		}
	}
	options["command"] = append(prefix, args...)
	return json.Marshal(req)
}

func startIsolatedRexServer(t *testing.T, ctx context.Context, bin, root, socket, logPath string, env []string) {
	t.Helper()
	config := filepath.Join(root, "rex.lua")
	if err := os.WriteFile(config, []byte("-- Isolated test server\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, "server", "run", "--listen", "unix://"+socket, "--restore=false", "--log-level", "warn",
		"--state-dir", filepath.Join(root, "rex-state"), "--config", config, "--max-sessions", "1")
	cmd.Dir, cmd.Env = root, env
	startRexIntegrationProcess(t, ctx, cmd, "isolated Rex", logPath, socket)
}
