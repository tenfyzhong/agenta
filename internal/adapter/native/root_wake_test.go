package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFakeCLI(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWakeRootCodexUsesResumeAndChecksWarnings(t *testing.T) {
	binDir := t.TempDir()
	argsFile := filepath.Join(binDir, "codex.args")
	writeFakeCLI(t, binDir, "codex", `printf '%s\n' "$@" > "`+argsFile+`"`+"\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	const session = "019a1111-1111-7111-8111-111111111111"
	const prompt = "Agenta update for team g1. Call receive."
	if err := WakeRoot(context.Background(), "Codex", session, prompt); err != nil {
		t.Fatalf("WakeRoot(Codex): %v", err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	want := []string{"queue", "--thread", session, "--resume", "--message", prompt}
	if !slices.Equal(got, want) {
		t.Fatalf("codex args = %q, want %q", got, want)
	}

	// Simulate `codex queue --resume` printing a resume failure warning while exiting 0.
	writeFakeCLI(t, binDir, "codex", "echo 'warning: failed to resume thread' >&2\nexit 0\n")
	if err := WakeRoot(context.Background(), "Codex", session, prompt); err == nil {
		t.Fatal("expected WakeRoot to return error when codex queue --resume warns of resume failure")
	}

	// Reject malformed session IDs.
	for _, bad := range []string{"", "-flag", "bad\nid"} {
		if err := WakeRoot(context.Background(), "Codex", bad, prompt); err == nil {
			t.Errorf("expected error for invalid Codex session %q", bad)
		}
	}
}

func TestWakeRootCodexActiveWriterWarningMatrix(t *testing.T) {
	const session = "019a1111-1111-7111-8111-111111111111"
	const prompt = "Agenta update for team g1. Call receive."
	cases := []struct {
		name    string
		output  string
		wantErr bool
	}{
		{
			name:    "codex desktop active writer queued",
			output:  "Warning: message was queued, but could not resume thread " + session + ": thread/resume failed: thread " + session + " already has an active writer (code -32600)",
			wantErr: false,
		},
		{
			name:    "resume failed thread not found",
			output:  "Warning: message was queued, but could not resume thread " + session + ": thread not found",
			wantErr: true,
		},
		{
			name:    "active writer without queued confirmation",
			output:  "Warning: could not resume thread " + session + ": already has an active writer",
			wantErr: true,
		},
		{
			name:    "generic resume warning",
			output:  "warning: failed to resume thread",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			writeFakeCLI(t, binDir, "codex", "printf '%s\\n' "+strconvQuoteForShell(tc.output)+" >&2\nexit 0\n")
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			err := WakeRoot(context.Background(), "Codex", session, prompt)
			if (err != nil) != tc.wantErr {
				t.Fatalf("WakeRoot err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}

	t.Run("unrelated stderr warning with resume on stdout succeeds", func(t *testing.T) {
		binDir := t.TempDir()
		writeFakeCLI(t, binDir, "codex", "echo 'warning: deprecated config key' >&2\necho 'queued: Fix resume bug'\nexit 0\n")
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := WakeRoot(context.Background(), "Codex", session, prompt); err != nil {
			t.Fatalf("false-positive resume warning across stdout/stderr: %v", err)
		}
	})

	t.Run("Wake rejects malformed codex session", func(t *testing.T) {
		binDir := t.TempDir()
		writeFakeCLI(t, binDir, "codex", "exit 0\n")
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		for _, bad := range []string{"", "-flag", "bad\nid"} {
			if err := Wake(context.Background(), "codex", bad, prompt); err == nil {
				t.Errorf("Wake accepted invalid Codex session %q", bad)
			}
		}
	})
}

func strconvQuoteForShell(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func TestResolveExecutableAndWakeUnderStrippedPATH(t *testing.T) {
	const codexSession = "019a1111-1111-7111-8111-111111111111"
	const openCodeSession = "ses_abc123XYZ"
	const prompt = "Agenta update for team g1. Call receive."

	t.Run("home local bin codex when PATH stripped", func(t *testing.T) {
		home := t.TempDir()
		localBin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(localBin, 0o700); err != nil {
			t.Fatal(err)
		}
		argsFile := filepath.Join(home, "codex.args")
		writeFakeCLI(t, localBin, "codex", `printf '%s\n' "$@" > "`+argsFile+`"`+"\n")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("AGENTA_LOGIN_SHELL", "/bin/sh")

		if !CanWakeRoot(context.Background(), "Codex", codexSession) {
			t.Fatal("CanWakeRoot(Codex) = false, want true via $HOME/.local/bin")
		}
		if err := WakeRoot(context.Background(), "Codex", codexSession, prompt); err != nil {
			t.Fatalf("WakeRoot(Codex) under stripped PATH: %v", err)
		}
		if err := Wake(context.Background(), "codex", codexSession, prompt); err != nil {
			t.Fatalf("Wake(codex) under stripped PATH: %v", err)
		}
	})

	t.Run("home opencode bin when PATH stripped", func(t *testing.T) {
		home := t.TempDir()
		ocBin := filepath.Join(home, ".opencode", "bin")
		if err := os.MkdirAll(ocBin, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFakeCLI(t, ocBin, "opencode", "exit 0\n")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("AGENTA_LOGIN_SHELL", "/bin/sh")

		if !CanWakeRoot(context.Background(), "OpenCode", openCodeSession) {
			t.Fatal("CanWakeRoot(OpenCode) = false, want true via $HOME/.opencode/bin")
		}
		if err := WakeRoot(context.Background(), "OpenCode", openCodeSession, prompt); err != nil {
			t.Fatalf("WakeRoot(OpenCode) under stripped PATH: %v", err)
		}
	})

	t.Run("login shell PATH fallback", func(t *testing.T) {
		home := t.TempDir()
		customBin := filepath.Join(home, "custom-tools")
		if err := os.MkdirAll(customBin, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFakeCLI(t, customBin, "codex", "exit 0\n")
		if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH=\""+customBin+":$PATH\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("AGENTA_LOGIN_SHELL", "/bin/sh")

		got, err := ResolveExecutable(context.Background(), "codex")
		if err != nil {
			t.Fatalf("ResolveExecutable(codex) via login shell: %v", err)
		}
		if got != filepath.Join(customBin, "codex") {
			t.Fatalf("ResolveExecutable(codex) = %q, want %q", got, filepath.Join(customBin, "codex"))
		}
	})

	t.Run("propagates resolved login shell PATH to env-based shims", func(t *testing.T) {
		home := t.TempDir()
		runtimeBin := filepath.Join(home, "runtime-bin")
		toolBin := filepath.Join(home, "tool-bin")
		if err := os.MkdirAll(runtimeBin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(toolBin, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFakeCLI(t, runtimeBin, "fake-node", "exit 0\n")
		writeFakeCLI(t, toolBin, "codex", "exec /usr/bin/env fake-node \"$@\"\n")
		writeFakeCLI(t, toolBin, "opencode", "exec /usr/bin/env fake-node \"$@\"\n")
		// Noisy startup output without trailing newline and logout noise.
		profile := "printf 'banner-without-newline'\nexport PATH=\"" + toolBin + ":" + runtimeBin + ":$PATH\"\ntrap 'echo logout-noise' EXIT\n"
		if err := os.WriteFile(filepath.Join(home, ".profile"), []byte(profile), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("AGENTA_LOGIN_SHELL", "/bin/sh")

		if err := WakeRoot(context.Background(), "Codex", codexSession, prompt); err != nil {
			t.Fatalf("WakeRoot(Codex) did not propagate resolved PATH to shim: %v", err)
		}
		if err := Wake(context.Background(), "codex", codexSession, prompt); err != nil {
			t.Fatalf("Wake(codex) did not propagate resolved PATH to shim: %v", err)
		}
		if err := WakeRoot(context.Background(), "OpenCode", openCodeSession, prompt); err != nil {
			t.Fatalf("WakeRoot(OpenCode) did not propagate resolved PATH to shim: %v", err)
		}
	})

	t.Run("rejects dot executable names", func(t *testing.T) {
		for _, bad := range []string{".", ".."} {
			if got, err := ResolveExecutable(context.Background(), bad); err == nil {
				t.Fatalf("ResolveExecutable(%q) = %q, want error", bad, got)
			}
		}
	})

	t.Run("rejects relative PATH entry", func(t *testing.T) {
		home := t.TempDir()
		work := t.TempDir()
		fakeShell := writeFakeCLI(t, t.TempDir(), "sh", "printf '%s\\n' '/usr/bin:/bin'\n")
		writeFakeCLI(t, work, "codex", "exit 0\n")
		t.Chdir(work)
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("PATH", ".:/usr/bin:/bin")
		t.Setenv("AGENTA_LOGIN_SHELL", fakeShell)

		if got, err := ResolveExecutable(context.Background(), "codex"); err == nil {
			t.Fatalf("expected relative codex to be rejected, got %q", got)
		}
		if CanWakeRoot(context.Background(), "Codex", codexSession) {
			t.Fatal("CanWakeRoot accepted relative PATH executable")
		}
	})

	t.Run("CanWakeRoot matrix", func(t *testing.T) {
		home := t.TempDir()
		binDir := t.TempDir()
		fakeShell := writeFakeCLI(t, t.TempDir(), "sh", "printf '%s\\n' '/usr/bin:/bin'\n")
		writeFakeCLI(t, binDir, "codex", "exit 0\n")
		writeFakeCLI(t, binDir, "opencode", "exit 0\n")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("AGENTA_LOGIN_SHELL", fakeShell)

		for _, tc := range []struct {
			name    string
			agent   string
			session string
			path    string
			want    bool
		}{
			{"codex ready", "Codex", codexSession, binDir + ":/usr/bin:/bin", true},
			{"codex missing session", "Codex", "", binDir + ":/usr/bin:/bin", false},
			{"codex invalid session", "Codex", "-flag", binDir + ":/usr/bin:/bin", false},
			{"codex missing binary", "Codex", codexSession, "/usr/bin:/bin", false},
			{"opencode ready", "OpenCode", openCodeSession, binDir + ":/usr/bin:/bin", true},
			{"opencode invalid session", "OpenCode", "bad-id", binDir + ":/usr/bin:/bin", false},
			{"opencode missing binary", "OpenCode", openCodeSession, "/usr/bin:/bin", false},
			{"antigravity unsupported push", "Antigravity", codexSession, binDir + ":/usr/bin:/bin", false},
			{"claude unsupported push", "Claude Code", codexSession, binDir + ":/usr/bin:/bin", false},
			{"pi unsupported push", "Pi", "pi-1", binDir + ":/usr/bin:/bin", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("PATH", tc.path)
				if got := CanWakeRoot(context.Background(), tc.agent, tc.session); got != tc.want {
					t.Fatalf("CanWakeRoot(%q, %q) = %v, want %v", tc.agent, tc.session, got, tc.want)
				}
			})
		}
	})
}

func TestWakeRootOpenCodeCallsSessionPromptAPI(t *testing.T) {
	binDir := t.TempDir()
	argsFile := filepath.Join(binDir, "opencode.args")
	writeFakeCLI(t, binDir, "opencode", `printf '%s\n' "$@" > "`+argsFile+`"`+"\n")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	const session = "ses_abc123XYZ"
	const prompt = "Agenta update for team g2. Call receive."
	if err := WakeRoot(context.Background(), "OpenCode", session, prompt); err != nil {
		t.Fatalf("WakeRoot(OpenCode): %v", err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(got) != 6 || got[0] != "api" || got[1] != "session.prompt" || got[2] != "--param" || got[3] != "sessionID="+session || got[4] != "--data" {
		t.Fatalf("unexpected opencode args: %q", got)
	}
	var body struct {
		Text   string `json:"text"`
		Resume bool   `json:"resume"`
	}
	if err := json.Unmarshal([]byte(got[5]), &body); err != nil {
		t.Fatalf("invalid JSON payload %q: %v", got[5], err)
	}
	if body.Text != prompt || !body.Resume {
		t.Fatalf("unexpected OpenCode payload: %+v", body)
	}

	// Reject invalid OpenCode session IDs.
	for _, bad := range []string{"", "not-opencode", "ses_bad id"} {
		if err := WakeRoot(context.Background(), "OpenCode", bad, prompt); err == nil {
			t.Errorf("expected error for invalid OpenCode session %q", bad)
		}
	}
}

func TestWakeRootUnsupportedHosts(t *testing.T) {
	for _, agent := range []string{"Antigravity", "Claude Code", "Pi", "OMP", ""} {
		err := WakeRoot(context.Background(), agent, "session-1", "hello")
		if !errors.Is(err, ErrWakeUnsupported) {
			t.Errorf("WakeRoot(%q) = %v, want ErrWakeUnsupported", agent, err)
		}
	}
}
