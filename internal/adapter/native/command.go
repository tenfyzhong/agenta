// Package native adapts provider CLIs and lifecycle hooks to the Agenta bus.
package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/delivery"
)

const (
	codex  = "codex"
	claude = "claude"
	agy    = "agy"
)

var ErrWakeUnsupported = errors.New("native session queue is unavailable")

func canonical(provider string) (string, error) {
	switch provider {
	case codex:
		return codex, nil
	case claude, "claude-code":
		return claude, nil
	case agy, "antigravity":
		return agy, nil
	default:
		return "", fmt.Errorf("unsupported native provider %q", provider)
	}
}

// Command returns a native interactive launch command. binary is the absolute
// path to Agenta. The launcher exports the same path as AGENTA_BIN after
// shell initialization. Keep user input separate from shell source.
func Command(provider, binary, prompt, mode string) ([]string, error) {
	return CommandWithResume(provider, binary, prompt, mode, "")
}

// CommandWithResume returns a native interactive launch command, optionally
// resuming an existing provider session ID (supported on agy and claude).
func CommandWithResume(provider, binary, prompt, mode, resumeSession string) ([]string, error) {
	host, err := canonical(provider)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(binary) || !utf8.ValidString(binary) || strings.ContainsFunc(binary, unicode.IsControl) {
		return nil, errors.New("the Agenta binary must be an absolute path without control characters")
	}
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return nil, errors.New("native worker prompt must be nonempty and contain no NUL")
	}
	if mode != "read" && mode != "write" {
		return nil, fmt.Errorf("unsupported native worker mode %q", mode)
	}
	if resumeSession != "" {
		switch host {
		case agy:
			if !validResumeSession(host, resumeSession) {
				return nil, fmt.Errorf("invalid Antigravity resume session ID %q", resumeSession)
			}
		case claude:
			if !validResumeSession(host, resumeSession) {
				return nil, fmt.Errorf("invalid Claude resume session ID %q", resumeSession)
			}
		default:
			return nil, fmt.Errorf("resume launch is unsupported for provider %q", host)
		}
	}

	switch host {
	case codex:
		return codexCommand(prompt), nil
	case claude:
		permission := "manual"
		if mode == "read" {
			permission = "plan"
		}
		return claudeCommand(binary, prompt, permission, resumeSession)
	default:
		args := []string{agy}
		if mode == "read" {
			args = append(args, "--mode", "plan", "--sandbox")
		}
		if resumeSession != "" {
			args = append(args, "--resume", resumeSession)
		}
		return append(args, "--prompt-interactive", prompt), nil
	}
}

func validResumeSession(host, session string) bool {
	if session == "" || len(session) > 128 || strings.HasPrefix(session, "-") {
		return false
	}
	if host == agy {
		return agySessionID.MatchString(session)
	}
	for _, r := range session {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func codexCommand(prompt string) []string {
	args := []string{codex}
	// Codex workers inherit the sandbox selected by Codex and its active profile.
	// Codex hashes the command for hook review. Keep versioned installation
	// paths out of it and never fall back to a PATH lookup.
	// Codex may launch the hook with fish, which cannot parse POSIX case.
	command := strconv.Quote(`exec /bin/sh -c 'case "$AGENTA_BIN" in /*) exec "$AGENTA_BIN" hook codex ;; *) exit 1 ;; esac'`)
	for _, event := range []string{"UserPromptSubmit", "Stop", "Interrupt", "SessionEnd"} {
		args = append(args, "-c", fmt.Sprintf(`hooks.%s=[{hooks=[{type="command",command=%s}]}]`, event, command))
	}
	return append(args, "--", prompt)
}

type commandHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type hookGroup struct {
	Hooks []commandHook `json:"hooks"`
}

func claudeCommand(binary, prompt, permission, resumeSession string) ([]string, error) {
	settings := struct {
		Hooks map[string][]hookGroup `json:"hooks"`
	}{Hooks: make(map[string][]hookGroup)}
	command := shellHook(binary, claude)
	for _, event := range []string{"UserPromptSubmit", "Stop", "StopFailure", "SessionEnd"} {
		settings.Hooks[event] = []hookGroup{{Hooks: []commandHook{{Type: "command", Command: command}}}}
	}
	hooks, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode Claude Code hooks: %w", err)
	}
	args := []string{claude}
	if resumeSession != "" {
		args = append(args, "--resume", resumeSession)
	}
	args = append(args, "--permission-mode", permission, "--settings", string(hooks))
	if resumeSession == "" {
		if _, title := delivery.Parse(prompt); title != "" {
			args = append(args, "--name", title)
		}
	}
	return append(args, "--", prompt), nil
}

func shellHook(binary, provider string) string {
	quoted := "'" + strings.ReplaceAll(binary, "'", `'\''`) + "'"
	return "exec " + quoted + " hook " + provider
}

// TrustArgs returns session-scoped CLI overrides that trust workspace for a
// native worker launch without editing the user's global provider config.
func TrustArgs(provider, workspace string) ([]string, error) {
	host, err := canonical(provider)
	if err != nil {
		return nil, err
	}
	if host != codex || workspace == "" {
		return nil, nil
	}
	paths, err := trustedWorkspacePaths(workspace)
	if err != nil {
		return nil, err
	}
	// Codex splits -c keys on every dot, even inside quoted paths. Keep
	// both the workspace and its resolved path in one TOML value.
	entries := make([]string, len(paths))
	for i, p := range paths {
		entries[i] = fmt.Sprintf(`%q={trust_level="trusted"}`, p)
	}
	return []string{"-c", "projects={" + strings.Join(entries, ",") + "}"}, nil
}

// Wake submits a prompt using a provider's native queue. A successful return
// confirms queue acceptance. The prompt's lifecycle hook confirms delivery.
func Wake(ctx context.Context, provider, session, prompt string) error {
	host, err := canonical(provider)
	if err != nil {
		return err
	}
	if host != codex {
		return fmt.Errorf("%s: %w", host, ErrWakeUnsupported)
	}
	session = strings.TrimSpace(session)
	if !validCodexSession(session) || strings.TrimSpace(prompt) == "" {
		return errors.New("native queue requires a valid session and a prompt")
	}
	binary, pathEnv, err := resolveExecutable(ctx, host)
	if err != nil {
		return fmt.Errorf("queue Codex prompt: %w", err)
	}
	cmd := commandWithPath(ctx, binary, pathEnv, "queue", "--thread", session, "--message", prompt)
	if output, err := cmd.CombinedOutput(); err != nil {
		if detail := strings.TrimSpace(string(output)); detail != "" {
			return fmt.Errorf("queue Codex prompt: %w (%s)", err, detail)
		}
		return fmt.Errorf("queue Codex prompt: %w", err)
	}
	return nil
}

// WakeRoot injects a follow-up prompt into a live or idle main-agent session
// when the host exposes a supported server-side queue or prompt API.
func WakeRoot(ctx context.Context, agent, session, prompt string) error {
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return errors.New("root wake prompt must be nonempty and contain no NUL")
	}
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case codex:
		return wakeCodexRoot(ctx, session, prompt)
	case "opencode", "open code":
		return wakeOpenCodeRoot(ctx, session, prompt)
	default:
		return fmt.Errorf("%s: %w", agent, ErrWakeUnsupported)
	}
}

func wakeCodexRoot(ctx context.Context, session, prompt string) error {
	session = strings.TrimSpace(session)
	if !validCodexSession(session) {
		return errors.New("invalid Codex thread ID")
	}
	binary, pathEnv, err := resolveExecutable(ctx, codex)
	if err != nil {
		return fmt.Errorf("queue Codex root prompt: %w", err)
	}
	var stdout, stderr bytes.Buffer
	cmd := commandWithPath(ctx, binary, pathEnv, "queue", "--thread", session, "--resume", "--message", prompt)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(strings.TrimSpace(stderr.String()) + "\n" + strings.TrimSpace(stdout.String()))
		if detail != "" {
			return fmt.Errorf("queue Codex root prompt: %w (%s)", err, detail)
		}
		return fmt.Errorf("queue Codex root prompt: %w", err)
	}
	return codexResumeWarning(stderr.String())
}

func codexResumeWarning(stderr string) error {
	for _, rawLine := range strings.Split(strings.ReplaceAll(stderr, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "warning") || !strings.Contains(lower, "resume") {
			continue
		}
		// When Codex Desktop or an interactive Codex TUI already owns the thread,
		// `codex queue --resume` queues the prompt and only warns that resume
		// skipped attaching a second writer. The active writer consumes the queue.
		if strings.Contains(lower, "message was queued") && strings.Contains(lower, "already has an active writer") {
			continue
		}
		return fmt.Errorf("resume Codex root thread failed (%s)", line)
	}
	return nil
}

func wakeOpenCodeRoot(ctx context.Context, session, prompt string) error {
	session = strings.TrimSpace(session)
	if !validOpenCodeSession(session) {
		return errors.New("invalid OpenCode session ID")
	}
	binary, pathEnv, err := resolveExecutable(ctx, "opencode")
	if err != nil {
		return fmt.Errorf("prompt OpenCode root session: %w", err)
	}
	payload, err := json.Marshal(struct {
		Text   string `json:"text"`
		Resume bool   `json:"resume"`
	}{Text: prompt, Resume: true})
	if err != nil {
		return err
	}
	cmd := commandWithPath(ctx, binary, pathEnv, "api", "session.prompt", "--param", "sessionID="+session, "--data", string(payload))
	if output, err := cmd.CombinedOutput(); err != nil {
		if detail := strings.TrimSpace(string(output)); detail != "" {
			return fmt.Errorf("prompt OpenCode root session: %w (%s)", err, detail)
		}
		return fmt.Errorf("prompt OpenCode root session: %w", err)
	}
	return nil
}
