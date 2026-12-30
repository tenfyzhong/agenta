package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/bus"
)

func TestWorkerLoginShellSelection(t *testing.T) {
	t.Setenv("AGENTA_LOGIN_SHELL", "")
	t.Setenv("SHELL", "")
	account := accountLoginShell()
	t.Setenv("SHELL", "/stale/rex/shell")
	if account == "" {
		account = os.Getenv("SHELL")
	}
	if got, err := loginShell(); err != nil || got != account {
		t.Errorf("expected account shell %s, got %q (%v)", account, got, err)
	}
	t.Setenv("AGENTA_LOGIN_SHELL", "/explicit/fish")
	if got, err := loginShell(); err != nil || got != "/explicit/fish" {
		t.Errorf("expected explicit shell, got %q (%v)", got, err)
	}
	t.Setenv("AGENTA_LOGIN_SHELL", "fish")
	if _, err := loginShell(); err == nil {
		t.Fatal("accepted a relative shell override")
	}
}

func workerFixture(t *testing.T, name, startup string) (string, string) {
	t.Helper()
	shell, err := exec.LookPath(name)
	if err != nil {
		t.Skip(name + " is unavailable")
	}
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", "/stale/rex/shell")
	t.Setenv("AGENTA_LOGIN_SHELL", shell)
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("AGENTA_HOME", home)
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", home)
	t.Setenv("XDG_DATA_DIRS", home)
	t.Setenv("TERM", "dumb")
	t.Setenv("BASH_ENV", "")
	t.Setenv("ENV", "")
	config := map[string]string{"bash": ".bash_profile", "zsh": ".zshrc", "fish": "fish/config.fish", "sh": ".profile"}[name]
	path := filepath.Join(home, config)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(startup), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "work 'project Δ' $(false) \\test")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+":/usr/bin:/bin")
	return home, dir
}

func launchFixtureWorker(t *testing.T, home, dir, provider, prompt string) error {
	t.Helper()
	return launchWithOptions(t, home, bus.Launch{Provider: provider, Dir: dir, Mode: "read", Token: "worker-capability", Prompt: prompt})
}

func launchWithOptions(t *testing.T, home string, launch bus.Launch) error {
	t.Helper()
	var key string
	h := host{home: home, binary: "/fixture/agenta", socket: filepath.Join(home, "missing.sock"), launch: func(_ context.Context, l rex.Launch) (string, string, error) {
		key = l.Argv[len(l.Argv)-1]
		return "block:1", "session:1", nil
	}}
	if _, _, err := h.Start(t.Context(), launch); err != nil {
		return err
	}
	return runWorker(t.Context(), home, key)
}

func TestPiExpectedOptionsMatchTicket(t *testing.T) {
	for _, model := range []string{"openai/test-model", ""} {
		home, dir := workerFixture(t, "bash", "pi() { printf '%s|%s' \"$AGENTA_EXPECTED_MODEL\" \"$AGENTA_EXPECTED_EFFORT\" > \"$HOME/result\"; }\n")
		t.Setenv("AGENTA_EXPECTED_MODEL", "inherited")
		t.Setenv("AGENTA_EXPECTED_EFFORT", "inherited")
		launch := bus.Launch{Provider: "pi", Dir: dir, Mode: "read", Token: "worker-capability", Prompt: "Agenta delivery m1.", Model: model}
		if model != "" {
			launch.Effort = "high"
		}
		if err := launchWithOptions(t, home, launch); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(home, "result")); err != nil || string(got) != model+"|"+launch.Effort {
			t.Fatalf("Pi received %q (%v)", got, err)
		}
	}
}

func TestWorkerUsesFishFunctionForEveryProvider(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "agy", "pi", "omp", "opencode"} {
		t.Run(provider, func(t *testing.T) {
			home, dir := workerFixture(t, "fish", `
status is-interactive; and status is-login; or exit 41
test "$SHELL" = "$AGENTA_LOGIN_SHELL"; or exit 45
if test -n "$AGENTA_TOKEN"
    exit 42
end
set -gx AGENTA_SESSION parent
set -gx AGENTA_WORKSPACE parent
set -gx AGENTA_REQUEST_ID parent
set -gx CODEX_THREAD_ID parent
set -gx CLAUDE_CODE_SESSION_ID parent
set -gx ANTIGRAVITY_CONVERSATION_ID parent
set -gx ANTIGRAVITY_PROJECT_ID parent
set -gx ANTIGRAVITY_LS_ADDRESS parent
set -gx ANTIGRAVITY_CSRF_TOKEN parent
set -gx STARTUP_READY yes
cd "$HOME"
function `+provider+`
    if set -q AGENTA_SESSION; or set -q AGENTA_REQUEST_ID; or set -q AGENTA_WORKSPACE; or set -q CODEX_THREAD_ID; or set -q CLAUDE_CODE_SESSION_ID; or set -q ANTIGRAVITY_CONVERSATION_ID; or set -q ANTIGRAVITY_PROJECT_ID; or set -q ANTIGRAVITY_LS_ADDRESS; or set -q ANTIGRAVITY_CSRF_TOKEN
        return 43
    end
    printf '%s\0' "$PWD" "$STARTUP_READY" "$AGENTA_TOKEN" "$AGENTA_BIN" $argv > "$HOME/result"
end
`)
			// The daemon sees a binary too. A normal interactive command prefers the function.
			if err := os.WriteFile(filepath.Join(home, provider), []byte("#!/bin/sh\nexit 44\n"), 0700); err != nil {
				t.Fatal(err)
			}
			prompt := "Agenta delivery m1. Do not evaluate ' \" $(touch poison) (touch poison) $HOME \\\nSecond line – done"
			if err := launchFixtureWorker(t, home, dir, provider, prompt); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(home, "result"))
			if err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			prefix := strings.Join([]string{dir, "yes", "worker-capability", binary, ""}, "\x00")
			if !strings.HasPrefix(string(data), prefix) || !strings.HasSuffix(string(data), "\x00"+prompt+"\x00") {
				t.Fatalf("function got wrong metadata or arguments: %q", data)
			}
			if _, err := os.Stat(filepath.Join(dir, "poison")); !os.IsNotExist(err) {
				t.Fatal("shell evaluated the prompt")
			}
		})
	}
}

func TestWorkerAutoloadsCodexProfileWrapper(t *testing.T) {
	home, dir := workerFixture(t, "fish", `set -gx CODEX_DEFAULT_PROFILE "project one"
set -gx PATH "$HOME" /usr/bin /bin
`)
	functions := filepath.Join(home, "fish", "functions")
	if err := os.MkdirAll(functions, 0700); err != nil {
		t.Fatal(err)
	}
	wrapper := `function codex
    command codex --profile "$CODEX_DEFAULT_PROFILE" $argv
end
`
	if err := os.WriteFile(filepath.Join(functions, "codex.fish"), []byte(wrapper), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$HOME/result\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := launchFixtureWorker(t, home, dir, "codex", "Agenta delivery m2."); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "result"))
	if err != nil || !strings.HasPrefix(string(data), "--profile\nproject one\n-c\nhooks.UserPromptSubmit=") || strings.Contains(string(data), "--sandbox\n") || !strings.HasSuffix(string(data), "--\nAgenta delivery m2.\n") {
		t.Fatalf("missing wrapper profile or managed arguments: %v %q", err, data)
	}
}

func TestWorkerOpenCodePreservesShellConfigAndManagedSettings(t *testing.T) {
	for _, name := range []string{"bash", "fish", "zsh"} {
		t.Run(name, func(t *testing.T) {
			startup := `export OPENCODE_CONFIG_CONTENT='{"env":{"custom":"from login"}}'
export OPENCODE_CLI_CONFIG_CONTENT='{"plugins":["private-plugin"]}'
opencode() { printf '%s\n' "$OPENCODE_CONFIG_CONTENT" "$OPENCODE_CLI_CONFIG_CONTENT" > "$HOME/result"; }`
			if name == "fish" {
				startup = `set -gx OPENCODE_CONFIG_CONTENT '{"env":{"custom":"from login"}}'
set -gx OPENCODE_CLI_CONFIG_CONTENT '{"plugins":["private-plugin"]}'
function opencode
    printf '%s\n' "$OPENCODE_CONFIG_CONTENT" "$OPENCODE_CLI_CONFIG_CONTENT" > "$HOME/result"
end`
			}
			home, dir := workerFixture(t, name, startup+"\n")
			if err := launchFixtureWorker(t, home, dir, "opencode", "Agenta delivery m3."); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(home, "result"))
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"from login", "private-plugin", `"effect":"deny"`, `"package"`} {
				if !strings.Contains(string(data), part) {
					t.Errorf("missing %s after shell initialization", part)
				}
			}
		})
	}
}

func TestWorkerKeepsCredentialsOutOfShellTrace(t *testing.T) {
	for _, name := range []string{"bash", "fish", "zsh"} {
		t.Run(name, func(t *testing.T) {
			startup := "set -x\ncodex() { test -n \"$AGENTA_TOKEN\"; }\n"
			if name == "fish" {
				startup = "set -g fish_trace 1\nfunction codex; test -n \"$AGENTA_TOKEN\"; end\n"
			}
			home, dir := workerFixture(t, name, startup+"echo tracing >&2\n")
			trace, err := os.CreateTemp(home, "trace-")
			if err != nil {
				t.Fatal(err)
			}
			stderr := os.Stderr
			os.Stderr = trace
			t.Cleanup(func() {
				os.Stderr = stderr
				trace.Close()
			})
			if err := launchFixtureWorker(t, home, dir, "codex", "Agenta delivery m4."); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(trace.Name())
			if err != nil || !strings.Contains(string(data), "tracing") {
				t.Fatal("shell did not initialize tracing", err)
			}
			if strings.Contains(string(data), "worker-capability") {
				t.Error("worker token appeared in the shell trace")
			}
		})
	}
}

func TestSystemShellCanReadPrivateWorkerToken(t *testing.T) {
	home, dir := workerFixture(t, "sh", `export CODEX_THREAD_ID=parent
export CLAUDE_CODE_SESSION_ID=parent
export ANTIGRAVITY_CONVERSATION_ID=parent
export ANTIGRAVITY_PROJECT_ID=parent
export ANTIGRAVITY_LS_ADDRESS=parent
export ANTIGRAVITY_CSRF_TOKEN=parent
codex() { test -z "$CODEX_THREAD_ID$CLAUDE_CODE_SESSION_ID$ANTIGRAVITY_CONVERSATION_ID$ANTIGRAVITY_PROJECT_ID$ANTIGRAVITY_LS_ADDRESS$ANTIGRAVITY_CSRF_TOKEN" || return 43; printf '%s' "$AGENTA_TOKEN" > "$HOME/result"; }`+"\n")
	t.Setenv("AGENTA_LOGIN_SHELL", "/bin/sh")
	if err := launchFixtureWorker(t, home, dir, "codex", "Agenta delivery m1."); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(home, "result")); err != nil || string(data) != "worker-capability" {
		t.Fatal("missing managed worker identity", err)
	}
}

func TestWorkerShellEnablesJobControlForTTY(t *testing.T) {
	if !strings.Contains(fishLaunch, "status job-control full") {
		t.Fatalf("fishLaunch does not enable TTY job control:\n%s", fishLaunch)
	}
	if !strings.Contains(posixLaunch, "set -m") {
		t.Fatalf("posixLaunch does not enable TTY job control:\n%s", posixLaunch)
	}
}

func TestWorkerShellResolution(t *testing.T) {
	for _, name := range []string{"bash", "zsh", "fish"} {
		for _, test := range []string{"function-only", "path", "unsafe-path", "missing"} {
			t.Run(name+"/"+test, func(t *testing.T) {
				profile := map[string]string{
					"function-only": `codex() { printf '%s' "$PWD" > "$HOME/result"; }`,
					"path":          `export PATH="$HOME/bin:/usr/bin:/bin"`,
					"unsafe-path":   `export PATH=".:/bin:/usr/bin"`,
					"missing":       `export PATH=/usr/bin:/bin`,
				}[test]
				if name == "fish" && test == "function-only" {
					profile = `function codex; printf '%s' "$PWD" > "$HOME/result"; end`
				}
				home, dir := workerFixture(t, name, profile+"\n")
				if test == "path" || test == "unsafe-path" {
					target := dir
					if test == "path" {
						target = filepath.Join(home, "bin")
						if err := os.Mkdir(target, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(filepath.Join(target, "codex"), []byte("#!/bin/sh\nprintf '%s' \"$PWD\" > \"$HOME/result\"\n"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				err := launchFixtureWorker(t, home, dir, "codex", "Agenta delivery m1.")
				data, readErr := os.ReadFile(filepath.Join(home, "result"))
				if test == "unsafe-path" || test == "missing" {
					if err == nil || !os.IsNotExist(readErr) {
						t.Fatalf("did not reject %s: %v %q", test, err, data)
					}
				} else if err != nil || string(data) != dir {
					t.Fatalf("worker did not run in the project: %v %q", err, data)
				}
			})
		}
	}
}
