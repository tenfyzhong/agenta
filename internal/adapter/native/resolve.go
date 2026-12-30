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

const (
	loginShellLookupTimeout = 2 * time.Second
	loginShellWaitDelay     = 250 * time.Millisecond
	pathStartSentinel       = "__AGENTA_PATH_START__"
	pathEndSentinel         = "__AGENTA_PATH_END__"
)

// CanWakeRoot reports whether server-side root push wake is ready for agent
// and session in the current daemon environment.
func CanWakeRoot(ctx context.Context, agent, session string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case codex:
		if !validCodexSession(session) {
			return false
		}
		_, _, err := resolveExecutable(ctx, codex)
		return err == nil
	case "opencode", "open code":
		if !validOpenCodeSession(session) {
			return false
		}
		_, _, err := resolveExecutable(ctx, "opencode")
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
	binary, _, err := resolveExecutable(ctx, name)
	return binary, err
}

func resolveExecutable(ctx context.Context, name string) (binary, pathEnv string, err error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return "", "", fmt.Errorf("invalid executable name %q", name)
	}
	currentPath := os.Getenv("PATH")
	if path := findExecutableInPath(currentPath, name); path != "" {
		return path, "", nil
	}
	if path := findExecutableInHomeBins(name); path != "" {
		shellPath := loginShellPath(ctx, false)
		merged := mergeAbsolutePaths(filepath.Dir(path), shellPath, currentPath)
		return path, merged, nil
	}
	for _, interactive := range []bool{false, true} {
		shellPath := loginShellPath(ctx, interactive)
		if shellPath == "" {
			continue
		}
		if path := findExecutableInPath(shellPath, name); path != "" {
			merged := mergeAbsolutePaths(filepath.Dir(path), shellPath, currentPath)
			return path, merged, nil
		}
	}
	return "", "", fmt.Errorf("executable %q not found in PATH", name)
}

func commandWithPath(ctx context.Context, binary, pathEnv string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	if pathEnv == "" {
		return cmd
	}
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PATH=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "PATH="+pathEnv)
	cmd.Env = env
	return cmd
}

func mergeAbsolutePaths(lists ...string) string {
	seen := make(map[string]struct{})
	var dirs []string
	for _, list := range lists {
		for _, dir := range filepath.SplitList(list) {
			if dir == "" || !filepath.IsAbs(dir) {
				continue
			}
			clean := filepath.Clean(dir)
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			dirs = append(dirs, clean)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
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

func loginShellPath(ctx context.Context, interactive bool) string {
	lookupCtx, cancel := context.WithTimeout(ctx, loginShellLookupTimeout)
	defer cancel()
	shell, err := LoginShell(lookupCtx)
	if err != nil {
		return ""
	}
	flag := "-lc"
	if interactive {
		flag = "-ilc"
	}
	var script string
	switch filepath.Base(shell) {
	case "fish":
		script = fmt.Sprintf("printf '\\n%s\\n%%s\\n%s\\n' (string join ':' -- $PATH)", pathStartSentinel, pathEndSentinel)
	case "bash", "zsh", "sh", "dash", "ksh":
		script = fmt.Sprintf("printf '\\n%s\\n%%s\\n%s\\n' \"$PATH\"", pathStartSentinel, pathEndSentinel)
	default:
		return ""
	}
	cmd := exec.CommandContext(lookupCtx, shell, flag, script)
	cmd.WaitDelay = loginShellWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return extractPathBetweenSentinels(string(out))
}

func extractPathBetweenSentinels(output string) string {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for i := 0; i+2 < len(lines); i++ {
		if lines[i] == pathStartSentinel && lines[i+2] == pathEndSentinel {
			return strings.TrimSpace(lines[i+1])
		}
	}
	return ""
}

// LoginShell returns the user's configured login shell as an absolute path.
// Matches Agentix's selection order so a long-lived parent server with a stale
// SHELL still follows the account's current login shell.
func LoginShell(ctx context.Context) (string, error) {
	shell := os.Getenv("AGENTA_LOGIN_SHELL")
	if shell == "" {
		shell = AccountLoginShell(ctx)
	}
	if shell == "" {
		shell = os.Getenv("SHELL")
	}
	if shell == "" {
		shell = "/bin/sh"
	}
	if !filepath.IsAbs(shell) {
		return "", errors.New("worker login shell must have an absolute path")
	}
	return shell, nil
}

// AccountLoginShell queries the OS account database for the current user's login shell.
func AccountLoginShell(ctx context.Context) string {
	account, err := user.Current()
	if err != nil {
		return ""
	}
	if runtime.GOOS == "darwin" {
		data, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+account.Username, "UserShell").Output()
		if err != nil {
			return ""
		}
		_, shell, _ := strings.Cut(string(data), "UserShell:")
		return strings.TrimSpace(shell)
	}
	data, err := exec.CommandContext(ctx, "/usr/bin/getent", "passwd", account.Uid).Output()
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(string(data)), ":")
	if len(parts) != 7 {
		return ""
	}
	return parts[6]
}
