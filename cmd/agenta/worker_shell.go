package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Match Agentix's selection order. A long-lived Rex server can have a
// stale SHELL even after the user changes their account's login shell.
func loginShell() (string, error) {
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
		return "", errors.New("worker login shell must have an absolute path")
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

// The provider name comes from the adapters' fixed list. All user data stays
// in positional arguments. A bare command lets the shell load its functions.
// Read the worker token only after startup files run, never from the command
// line. Turn off command tracing before handling credentials or inline
// config. Reject relative executable paths just as Go's LookPath would.
const fishLaunch = `
set -g fish_trace ''
cd -- "$argv[1]"; or exit 1
set -eg AGENTA_SESSION AGENTA_REQUEST_ID AGENTA_WORKSPACE CODEX_THREAD_ID CLAUDE_CODE_SESSION_ID ANTIGRAVITY_CONVERSATION_ID ANTIGRAVITY_PROJECT_ID ANTIGRAVITY_LS_ADDRESS ANTIGRAVITY_CSRF_TOKEN
set -gx AGENTA_HOME "$argv[2]"
set -gx AGENTA_BIN "$argv[3]"
@settings@
command /bin/cat <&@fd@ | read -gx AGENTA_TOKEN; or exit 1
if not functions -q @provider@
    string match -q '/*' -- (command -s @provider@); or exit 127
end
if test -t 0
    status job-control full 2>/dev/null
end
@provider@ $argv[5..] @fd@<&-
`

const posixLaunch = `
set +x
cd -- "$1" || exit 1
unset AGENTA_SESSION AGENTA_REQUEST_ID AGENTA_WORKSPACE CODEX_THREAD_ID CLAUDE_CODE_SESSION_ID ANTIGRAVITY_CONVERSATION_ID ANTIGRAVITY_PROJECT_ID ANTIGRAVITY_LS_ADDRESS ANTIGRAVITY_CSRF_TOKEN
export AGENTA_HOME="$2" AGENTA_BIN="$3"
@settings@
shift 4
IFS= read -r AGENTA_TOKEN <&@fd@ || exit 1
exec @fd@<&-
export AGENTA_TOKEN
case "$(command -v @provider@)" in
    /*|@provider@|alias\ *) ;;
    *) exit 127 ;;
esac
if [ -t 0 ]; then
    set -m 2>/dev/null || true
fi
@provider@ "$@"
`

const fishOpenCode = `
set -l config (command "$AGENTA_BIN" worker --opencode-config "$argv[4]"); or exit 1
test (count $config) -eq 2; or exit 1
set -gx OPENCODE_CLI_CONFIG_CONTENT "$config[1]"
set -gx OPENCODE_CONFIG_CONTENT "$config[2]"
`

const posixOpenCode = `
config=$("$AGENTA_BIN" worker --opencode-config "$4") || exit 1
export OPENCODE_CLI_CONFIG_CONTENT="${config%%'
'*}"
export OPENCODE_CONFIG_CONTENT="${config#*'
'}"
unset config
`

func runInShell(provider *providerCommand, t ticketData, binary, home string) error {
	shell, err := loginShell()
	if err != nil {
		return err
	}
	name := provider.Args[0]
	script, arg0, fd := posixLaunch, "agenta", 3
	switch filepath.Base(shell) {
	case "fish":
		script, arg0 = fishLaunch, "--"
	case "bash", "sh":
		// macOS Bash 3.2 (also /bin/sh) closes descriptors 3 through 19
		// on login. Other sh implementations may require a single digit.
		if runtime.GOOS == "darwin" || filepath.Base(shell) == "bash" {
			fd = 20
		}
	case "zsh", "dash", "ksh":
	default:
		return fmt.Errorf("unsupported worker shell %q", shell)
	}
	settings := ""
	if name == "opencode" {
		settings = posixOpenCode
		if filepath.Base(shell) == "fish" {
			settings = fishOpenCode
		}
	}
	script = strings.NewReplacer("@provider@", name, "@fd@", strconv.Itoa(fd), "@settings@", settings).Replace(script)
	args := []string{"-ilc", script, arg0, t.Dir, home, binary, t.Mode}
	args = append(args, provider.Args[1:]...)
	cmd := exec.Command(shell, args...)
	cmd.Dir = t.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "SHELL", "AGENTA_TOKEN", "AGENTA_SESSION", "AGENTA_REQUEST_ID", "AGENTA_WORKSPACE",
			"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_PROJECT_ID", "ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN",
			"AGENTA_EXPECTED_MODEL", "AGENTA_EXPECTED_EFFORT":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "SHELL="+shell)
	if name == "pi" {
		// Pi can resolve a model pattern or adjust the requested thinking
		// level. Its extension checks both before submitting an assignment.
		cmd.Env = append(cmd.Env, "AGENTA_EXPECTED_MODEL="+t.Model, "AGENTA_EXPECTED_EFFORT="+t.Effort)
	}
	if len(t.Token) == 0 || len(t.Token) > 256 || strings.ContainsAny(t.Token, "\r\n\x00") {
		return errors.New("invalid worker token")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	_, err = fmt.Fprintln(writer, t.Token)
	if err := errors.Join(err, writer.Close()); err != nil {
		return err
	}
	// ExtraFiles starts at descriptor 3. Leave unused slots closed.
	cmd.ExtraFiles = make([]*os.File, fd-3+1)
	cmd.ExtraFiles[fd-3] = reader
	return cmd.Run()
}
