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
