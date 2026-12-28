// Package native adapts provider CLIs and lifecycle hooks to the Agenta bus.
package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/paths"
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
// path to Agenta. Keep each argument separate and never interpolate user
// input into shell source.
func Command(provider, binary, prompt, mode string) ([]string, error) {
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

	switch host {
	case codex:
		sandbox := "workspace-write"
		if mode == "read" {
			sandbox = "read-only"
		}
		return codexCommand(binary, prompt, sandbox), nil
	case claude:
		permission := "manual"
		if mode == "read" {
			permission = "plan"
		}
		return claudeCommand(binary, prompt, permission)
	default:
		args := []string{agy}
		if mode == "read" {
			args = append(args, "--mode", "plan", "--sandbox")
		}
		return append(args, "--prompt-interactive", prompt), nil
	}
}

func codexCommand(binary, prompt, sandbox string) []string {
	args := []string{codex, "--sandbox", sandbox}
	command := strconv.Quote(shellHook(binary, codex))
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

func claudeCommand(binary, prompt, permission string) ([]string, error) {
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
	args := []string{claude, "--permission-mode", permission, "--settings", string(hooks)}
	if _, title := delivery.Parse(prompt); title != "" {
		args = append(args, "--name", title)
	}
	return append(args, "--", prompt), nil
}

// WorkerHook ships with the plugin. Only managed launches register it.
const WorkerHook = `#!/bin/sh
case "$1" in
    claude|codex) ;;
    *) exit 1 ;;
esac
if [ -n "$AGENTA_TOKEN" ]; then
    exec "$2" hook "$1"
fi
printf '{}\n'
`

func installedWorkerHook() string {
	config, err := paths.ConfigDir()
	if err != nil {
		return ""
	}
	hook := filepath.Join(config, "plugins", paths.PluginPackage, "hooks", "worker.sh")
	info, err := os.Lstat(hook)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(WorkerHook)) {
		return ""
	}
	if data, err := os.ReadFile(hook); err != nil || string(data) != WorkerHook {
		return ""
	}
	return hook
}

func shellHook(binary, provider string) string {
	quote := func(binary string) string { return "'" + strings.ReplaceAll(binary, "'", `'\''`) + "'" }
	if hook := installedWorkerHook(); hook != "" {
		return "exec /bin/sh " + quote(hook) + " " + provider + " " + quote(binary)
	}
	// A standalone worker may run without a plugin, or with an older one.
	return "exec " + quote(binary) + " hook " + provider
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
	args := make([]string, 0, len(paths)*2)
	for _, p := range paths {
		args = append(args, "-c", fmt.Sprintf(`projects.%s.trust_level="trusted"`, strconv.Quote(p)))
	}
	return args, nil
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
	if strings.TrimSpace(session) == "" || strings.TrimSpace(prompt) == "" {
		return errors.New("native queue requires a session and a prompt")
	}
	cmd := exec.CommandContext(ctx, host, "queue", "--thread", session, "--message", prompt)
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
	if session == "" || strings.HasPrefix(session, "-") || strings.ContainsFunc(session, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return errors.New("invalid Codex thread ID")
	}
	cmd := exec.CommandContext(ctx, codex, "queue", "--thread", session, "--resume", "--message", prompt)
	output, err := cmd.CombinedOutput()
	detail := strings.TrimSpace(string(output))
	if err != nil {
		if detail != "" {
			return fmt.Errorf("queue Codex root prompt: %w (%s)", err, detail)
		}
		return fmt.Errorf("queue Codex root prompt: %w", err)
	}
	lower := strings.ToLower(detail)
	if strings.Contains(lower, "warning") && strings.Contains(lower, "resume") {
		return fmt.Errorf("resume Codex root thread failed (%s)", detail)
	}
	return nil
}

func wakeOpenCodeRoot(ctx context.Context, session, prompt string) error {
	session = strings.TrimSpace(session)
	if !origin.ValidOpenCodeID(session) {
		return errors.New("invalid OpenCode session ID")
	}
	payload, err := json.Marshal(struct {
		Text   string `json:"text"`
		Resume bool   `json:"resume"`
	}{Text: prompt, Resume: true})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "opencode", "api", "session.prompt", "--param", "sessionID="+session, "--data", string(payload))
	if output, err := cmd.CombinedOutput(); err != nil {
		if detail := strings.TrimSpace(string(output)); detail != "" {
			return fmt.Errorf("prompt OpenCode root session: %w (%s)", err, detail)
		}
		return fmt.Errorf("prompt OpenCode root session: %w", err)
	}
	return nil
}
