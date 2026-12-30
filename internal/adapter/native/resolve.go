package native

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/tenfyzhong/agenta/internal/origin"
)

const loginShellLookupTimeout = 2 * time.Second

// CanWakeRoot reports whether server-side root push wake is ready for agent
// and session in the current daemon environment.
func CanWakeRoot(ctx context.Context, agent, session string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case codex:
		if !validCodexSession(session) {
			return false
		}
		_, err := ResolveExecutable(ctx, codex)
		return err == nil
	case "opencode", "open code":
		if !validOpenCodeSession(session) {
			return false
		}
		_, err := ResolveExecutable(ctx, "opencode")
		return err == nil
	default:
		return false
	}
}

// ResolveExecutable locates name as an absolute executable path without
// trusting relative PATH entries. When the daemon starts from a GUI or
// stripped environment, it falls back to standard user bin directories and the
// user's login shell PATH.
func ResolveExecutable(ctx context.Context, name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("invalid executable name %q", name)
	}
	if path := findExecutableInPath(os.Getenv("PATH"), name); path != "" {
		return path, nil
	}
	if path := findExecutableInHomeBins(name); path != "" {
		return path, nil
	}
	if shellPath := loginShellPath(ctx); shellPath != "" {
		if path := findExecutableInPath(shellPath, name); path != "" {
			return path, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", name)
}

func validCodexSession(session string) bool {
	session = strings.TrimSpace(session)
	return session != "" && !strings.HasPrefix(session, "-") && !strings.ContainsFunc(session, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func validOpenCodeSession(session string) bool {
	return origin.ValidOpenCodeID(strings.TrimSpace(session))
}

func findExecutableInPath(pathEnv, name string) string {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

func findExecutableInHomeBins(name string) string {
	home := os.Getenv("HOME")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return ""
		}
	}
	if !filepath.IsAbs(home) {
		return ""
	}
	for _, rel := range []string{
		filepath.Join(".local", "bin"),
		filepath.Join(".opencode", "bin"),
		".bin",
	} {
		candidate := filepath.Join(home, rel, name)
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func loginShellPath(ctx context.Context) string {
	shell, err := userLoginShell()
	if err != nil {
		return ""
	}
	var args []string
	switch filepath.Base(shell) {
	case "fish":
		args = []string{"-lc", "string join ':' -- $PATH"}
	case "bash", "zsh", "sh", "dash", "ksh":
		args = []string{"-lc", `printf '%s\n' "$PATH"`}
	default:
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, loginShellLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(lookupCtx, shell, args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

func userLoginShell() (string, error) {
	shell := os.Getenv("AGENTA_LOGIN_SHELL")
	if shell == "" {
		shell = accountLoginShell()
	}
	if shell == "" {
		shell = os.Getenv("SHELL")
	}
	if shell == "" {
		shell = "/bin/sh"
	}
	if !filepath.IsAbs(shell) {
		return "", errors.New("login shell must have an absolute path")
	}
	return shell, nil
}

func accountLoginShell() string {
	account, err := user.Current()
	if err != nil {
		return ""
	}
	if runtime.GOOS == "darwin" {
		data, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+account.Username, "UserShell").Output()
		if err != nil {
			return ""
		}
		_, shell, _ := strings.Cut(string(data), "UserShell:")
		return strings.TrimSpace(shell)
	}
	data, err := exec.Command("/usr/bin/getent", "passwd", account.Uid).Output()
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(string(data)), ":")
	if len(parts) != 7 {
		return ""
	}
	return parts[6]
}
