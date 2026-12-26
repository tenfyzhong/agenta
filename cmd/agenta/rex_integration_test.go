package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	rexIntegrationAssignment = "Read the integration fixture through the Agenta bus."
	rexIntegrationResult     = "The fake Codex received the assignment and completed it."
	rexIntegrationMarker     = ".agenta-rex-integration-workspace"
)

type rexIntegrationMessage struct {
	Events []struct {
		Type, Text, Task, Ref string
	}
}

// The test copies its own executable to a private path named codex. This
// entrypoint implements the provider fixture without invoking an agent.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "codex" {
		fixture := filepath.Dir(os.Args[0])
		if workspace, err := os.ReadFile(filepath.Join(fixture, rexIntegrationMarker)); err == nil {
			if err := runRexIntegrationCodex(string(workspace)); err != nil {
				fmt.Fprintln(os.Stderr, err)
				_ = os.WriteFile(filepath.Join(fixture, "codex-error.log"), []byte(err.Error()), 0o600)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func runRexIntegrationCodex(workspace string) error {
	current, err := os.Getwd()
	if err != nil {
		return err
	}
	current, err = filepath.EvalSymlinks(current)
	if err != nil || current != workspace {
		return fmt.Errorf("fake Codex was launched outside the fixture workspace")
	}
	if len(os.Args) < 4 || os.Args[1] != "--sandbox" || os.Args[2] != "read-only" {
		return fmt.Errorf("fake Codex requires read-only sandbox arguments")
	}
	prompt := os.Args[len(os.Args)-1]
	if !strings.HasPrefix(prompt, "Agenta delivery ") {
		return fmt.Errorf("fake Codex did not receive an Agenta delivery prompt")
	}
	bin := os.Getenv("AGENTA_BIN")
	if !filepath.IsAbs(bin) || os.Getenv("AGENTA_TOKEN") == "" || os.Getenv("AGENTA_HOME") == "" {
		return fmt.Errorf("worker environment is missing the Agenta executable, token or home")
	}
	if !strings.HasPrefix(os.Getenv("REX_BLOCK"), "block:") {
		return fmt.Errorf("fake Codex was launched outside a Rex block")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	hook := func(name, field, text string) error {
		req, err := json.Marshal(map[string]string{
			"hook_event_name": name, "session_id": "agenta-integration-fake-codex",
			"turn_id": "fixture-turn", field: text,
		})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, bin, "hook", "codex")
		cmd.Stdin = bytes.NewReader(req)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("send %s hook: %w", name, err)
		}
		return nil
	}

	if err := hook("UserPromptSubmit", "prompt", prompt); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, bin, "call", "receive", "{}").Output()
	if err != nil {
		return fmt.Errorf("receive worker assignment: %w", err)
	}
	var assignment rexIntegrationMessage
	if err := json.Unmarshal(out, &assignment); err != nil {
		return fmt.Errorf("decode worker assignment: %w", err)
	}
	if len(assignment.Events) != 1 || assignment.Events[0].Type != "task.assign" || assignment.Events[0].Text != rexIntegrationAssignment {
		return fmt.Errorf("fake Codex received an unexpected worker assignment")
	}
	return hook("Stop", "last_assistant_message", rexIntegrationResult)
}

func TestRexDelegationEndToEnd(t *testing.T) {
	if os.Getenv("AGENTA_REX_INTEGRATION") != "1" {
		t.Skip("set AGENTA_REX_INTEGRATION=1 to run against a local Rex server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	temp, err := os.MkdirTemp("/tmp", "agenta-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	workspace := filepath.Join(root, "workspace")
	fakeBin := filepath.Join(root, "bin")
	for _, dir := range []string{home, workspace, fakeBin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(root, "agenta")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build agenta executable: %v\n%s", err, out)
	}
	rexBin, err := exec.LookPath("rex")
	if err != nil || !filepath.IsAbs(rexBin) {
		t.Fatalf("resolve real Rex CLI: %q, %v", rexBin, err)
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(gitBin) {
		t.Fatalf("resolve Git CLI: %q, %v", gitBin, err)
	}
	if err := os.Symlink(gitBin, filepath.Join(fakeBin, "git")); err != nil {
		t.Fatal(err)
	}
	copyRexIntegrationProvider(t, filepath.Join(fakeBin, "codex"))
	if err := os.WriteFile(filepath.Join(fakeBin, rexIntegrationMarker), []byte(workspace), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + fakeBin,
		"HOME=" + os.Getenv("HOME"),
		"USER=" + os.Getenv("USER"),
		"AGENTA_HOME=" + home,
		"AGENTA_REX_BIN=" + rexBin,
		"AGENTA_SESSION=fixture-root",
	}
	sessionLabel := "Agenta e2e " + filepath.Base(root)
	anchor := createRexIntegrationAnchor(t, ctx, rexBin, env, sessionLabel, workspace)
	logpath := filepath.Join(root, "serve.log")
	startRexIntegrationDaemon(t, ctx, binary, logpath, workspace, env)

	call := func(method, params string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, "call", method, params)
		cmd.Dir = workspace
		cmd.Env = append(env, "REX_BLOCK="+anchor)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("call %s: %v%s", method, err, rexIntegrationLogs(logpath, filepath.Join(fakeBin, "codex-error.log")))
		}
		return out
	}
	delegate := struct{ Agent, Task, Mode string }{"codex", rexIntegrationAssignment, "read"}
	params, err := json.Marshal(delegate)
	if err != nil {
		t.Fatal(err)
	}
	var assignment struct{ Agent, Task, Status string }
	if err := json.Unmarshal(call("delegate", string(params)), &assignment); err != nil {
		t.Fatal(err)
	}
	if assignment.Status != "queued" || assignment.Agent == "" || assignment.Task == "" {
		t.Fatalf("invalid worker assignment: %+v", assignment)
	}
	var results rexIntegrationMessage
	if err := json.Unmarshal(call("receive", `{"wait_ms":20000}`), &results); err != nil {
		t.Fatal(err)
	}
	if len(results.Events) != 1 {
		t.Fatalf("expected one result, got %+v%s", results, rexIntegrationLogs(logpath, filepath.Join(fakeBin, "codex-error.log")))
	}
	result := results.Events[0]
	if result.Type != "task.result" || result.Text != rexIntegrationResult || result.Task != assignment.Task || result.Ref == "" {
		t.Fatalf("unexpected result %+v%s", result, rexIntegrationLogs(logpath, filepath.Join(fakeBin, "codex-error.log")))
	}
}

func copyRexIntegrationProvider(t *testing.T, destination string) {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := io.Copy(out, in)
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("copy the fake Codex executable: %v, %v", writeErr, closeErr)
	}
}

func createRexIntegrationAnchor(t *testing.T, ctx context.Context, rexBin string, env []string, label, dir string) string {
	t.Helper()
	block := map[string]any{
		"flavor": "com.superlogical.terminal.shell",
		"options": map[string]any{
			"command": []string{"/bin/sleep", "90"}, "shell": "none", "cwd": dir,
			"exit": map[string]any{"on_completion": false},
		},
	}
	req := map[string]any{
		"label": label,
		"initial_windows": []map[string]any{
			{"layout": map[string]any{"block": block}},
		},
	}
	var session struct {
		ID      string `json:"session_id"`
		Windows []struct {
			Blocks []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := rexIntegrationAPI(ctx, rexBin, env, "session.create", req, &session); err != nil {
		t.Fatal(err)
	}
	if session.ID == "" {
		t.Fatal("Rex did not return the fixture session ID")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rexIntegrationAPI(ctx, rexBin, env, "session.destroy", map[string]string{"session_id": session.ID}, &struct{}{}); err != nil {
			t.Errorf("destroy fixture Rex session: %v", err)
		}
	})
	if len(session.Windows) != 1 || len(session.Windows[0].Blocks) != 1 {
		t.Fatalf("Rex did not return one fixture block: %+v", session)
	}
	return session.Windows[0].Blocks[0]
}

func rexIntegrationAPI(ctx context.Context, rexBin string, env []string, method string, params, result any) error {
	input, err := json.Marshal(params)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, rexBin, "--autostart=false", "api", "call", method, "-")
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("Rex %s: %w", method, err)
	}
	return json.Unmarshal(out, result)
}

func startRexIntegrationDaemon(t *testing.T, ctx context.Context, bin, logpath, dir string, env []string) {
	t.Helper()
	log, err := os.Create(logpath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd := exec.CommandContext(ctx, bin, "serve")
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	exited := false
	t.Cleanup(func() {
		if exited {
			return
		}
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Logf("daemon shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("forced daemon shutdown: %v", err)
			}
		}
	})
	socket := filepath.Join(filepath.Dir(logpath), "home", "bus.sock")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			exited = true
			t.Fatalf("agenta serve exited before startup: %v%s", err, rexIntegrationLogs(logpath))
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}
		conn, err := net.DialTimeout("unix", socket, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("agenta did not listen on its fixture socket%s", rexIntegrationLogs(logpath))
}

func rexIntegrationLogs(paths ...string) string {
	var logs strings.Builder
	for _, path := range paths {
		if data, err := os.ReadFile(path); err == nil && len(data) != 0 {
			fmt.Fprintf(&logs, "\n%s:\n%s", filepath.Base(path), data)
		}
	}
	return logs.String()
}
