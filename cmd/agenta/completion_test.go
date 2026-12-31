package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCompletion(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	t.Setenv("AGENTA_HOME", home)
	var help bytes.Buffer
	if err := run(t.Context(), []string{"help"}, nil, &help); err != nil || !strings.Contains(help.String(), "agenta completion ") {
		t.Fatalf("Homebrew cannot discover completion support: %v\n%s", err, help.String())
	}
	for _, args := range [][]string{{}, {"tcsh"}, {"fish", "extra"}} {
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"completion"}, args...), nil, &out)
		if err == nil || !strings.Contains(err.Error(), "agenta completion") || out.Len() != 0 {
			t.Errorf("completion %v: output %q, error %v", args, out.String(), err)
		}
	}
	for _, tc := range []struct{ before, want, omit string }{
		{"", "call plan completion dashboard status wait install uninstall stop paths help version --help --version", "setup __complete start serve worker hook"},
		{"completion", "bash zsh fish", "tcsh"},
		{"call", "help delegate discuss.start discuss.continue discuss.conclude discuss.cancel discuss.list roles.list workers.list plan.prepare plan.create plan.apply plan.confirm result.prepare collect ack receive", "plan discuss event offline dashboard.list"},
		{"call help", "", "delegate"},
		{"help", "plan discuss delegate team receive", ""},
		{"plan", "import show", "create"},
		{"install", "all --dry-run codex claude agy opencode pi omp", ""},
		{"install --dry-run codex", "claude pi", "all --dry-run codex"},
		{"uninstall", "all --dry-run codex claude agy opencode pi omp", ""},
		{"install all", "--dry-run", "all claude"},
		{"wait", "--team --after --until --stream --timeout", ""},
		{"wait --until", "any all_done", "--stream"},
		{"dashboard", "--team --all", "--json"},
		{"status --all", "--json", "--team --all"},
		{"status --team", "", "--all --team --json"},
		{"status --team team-id", "--json", "--team --all"},
		{"status --team=team-id", "--json", "--team --all"},
		{"status --json", "--team --all", "--json"},
		{"dashboard --json", "", "--team --all"},
		{"status --all=false", "--team", ""},
		{"status --json=false", "--json", ""},
	} {
		var out bytes.Buffer
		if err := run(t.Context(), append([]string{"__complete"}, strings.Fields(tc.before)...), nil, &out); err != nil {
			t.Fatal(err)
		}
		got := strings.Fields(out.String())
		for _, word := range strings.Fields(tc.want) {
			if !slices.Contains(got, word) {
				t.Errorf("%q missing %q in %v", tc.before, word, got)
			}
		}
		for _, word := range strings.Fields(tc.omit) {
			if slices.Contains(got, word) {
				t.Errorf("%q unexpected %q in %v", tc.before, word, got)
			}
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("completion touched the data directory: %v", err)
	}
}

func TestCompletionShells(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agenta")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build agenta: %v\n%s", err, out)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", dir)
	for _, shell := range []struct {
		name string
		args []string
	}{
		{"bash", []string{"--noprofile", "--norc", "-c", `
            source ./_agenta || exit 1
            complete -p agenta >/dev/null || exit 1
            COMP_WORDS=(agenta)
            for word in "$@"; do
                if [[ $word == *=* ]]; then
                    COMP_WORDS+=("${word%%=*}" = "${word#*=}")
                else
                    COMP_WORDS+=("$word")
                fi
            done
            COMP_CWORD=$((${#COMP_WORDS[@]} - 1))
            _agenta
            printf '%s\n' "${COMPREPLY[@]}"
        `, "bash"}},
		{"zsh", []string{"-f", "-c", `
            fpath=("$PWD" $fpath)
            autoload -Uz _agenta
            words=(agenta "$@")
            CURRENT=$#words
            compadd() { shift; print -rl -- "$@" }
            _agenta
        `, "zsh"}},
		{"fish", []string{"--no-config", "-c", `
            source ./_agenta; or exit 1
            complete -C "agenta $argv"
        `}},
	} {
		t.Run(shell.name, func(t *testing.T) {
			script, err := exec.CommandContext(t.Context(), binary, "completion", shell.name).Output()
			if err != nil || len(script) == 0 {
				t.Fatalf("generate completion: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "_agenta"), script, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := exec.LookPath(shell.name); err != nil {
				t.Skipf("%s unavailable", shell.name)
			}
			for _, tc := range []struct{ before, want string }{
				{"da", "dashboard"}, {"completion z", "zsh"},
				{"status --team=my-team --j", "--json"},
				{"ins", "install"}, {"install --dry-run co", "codex"}, {"wa", "wait"}, {"call plan.cr", "plan.create"}, {"status --j", "--json"},
			} {
				cmd := exec.CommandContext(t.Context(), shell.name, append(shell.args, strings.Fields(tc.before)...)...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil || !slices.Contains(strings.Fields(string(out)), tc.want) {
					t.Errorf("%q: want %q, got %q, error %v", tc.before, tc.want, out, err)
				}
			}
		})
	}
}
