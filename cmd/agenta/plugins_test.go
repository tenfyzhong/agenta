package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallDryRunIgnoresWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(root, "missing"))
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("OPENCODE_CONFIG", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"install", "--dry-run", "all"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Would install", "codex", "claude", "agy", "opencode", "pi", "omp", "Skill", "extensions/pi.ts", "extensions/omp.ts", "agenta hook codex", "agenta hook claude", "message_end", "SessionStart", "PreInvocation",
		"https://github.com/tenfyzhong/agenta", "codex plugin marketplace add tenfyzhong/agenta --ref main", "claude plugin marketplace add tenfyzhong/agenta@main", "codex plugin add agenta@agenta", "claude plugin install agenta@agenta",
		"agy plugin install https://github.com/tenfyzhong/agenta/tree/main/plugins/agenta", "pi install git:github.com/tenfyzhong/agenta@main", "omp plugin marketplace add tenfyzhong/agenta", "github:tenfyzhong/agenta#main::path:plugins/agenta", "omp plugin install agenta@agenta --force", "opencode/cli.json", "plugins[].package"} {
		if !strings.Contains(out.String(), want) || strings.HasPrefix(out.String(), "{") {
			t.Errorf("missing %q in install preview: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), filepath.Join(root, "config", "agenta", "plugins", "plugins")) {
		t.Fatal("local package in install instructions")
	}
	if _, err := os.Stat(filepath.Join(root, "config")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote files")
	}
}

func TestInstallDesktopClients(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"AGENTA_TOKEN", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	var out bytes.Buffer
	if err := run(t.Context(), []string{"install", "opencode"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "data")); !os.IsNotExist(err) {
		t.Fatal("install started daemon")
	}
	if !strings.Contains(out.String(), filepath.Join(home, "config/opencode/cli.json")) || !strings.Contains(out.String(), "plugins[].package") {
		t.Fatalf("missing OpenCode registration: %s", out.String())
	}
	data, err := os.ReadFile(filepath.Join(home, "config/opencode/skills/agenta/SKILL.md"))
	if err != nil || len(data) > 950 {
		t.Fatalf("missing or long skill: %v %s", err, data)
	}
	for _, want := range []string{"name: agenta", "agenta help delegate", "agenta help plan", "agenta help discuss", "agenta help receive", "agenta help collect", "agenta call receive", "agenta help collaborate", "agenta help review.start"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestWorkerCannotInstallClients(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("AGENTA_TOKEN", "managed-worker")
	var out bytes.Buffer
	err := run(t.Context(), []string{"install", "all"}, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "worker") || out.Len() != 0 {
		t.Fatalf("expected worker rejection, got %v", err)
	}
}

func TestUninstallPluginCLI(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"AGENTA_TOKEN", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("AGENTA_HOME", filepath.Join(home, "state"))
	var out bytes.Buffer
	invoke := func(args ...string) {
		t.Helper()
		out.Reset()
		if err := run(t.Context(), args, nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	invoke("install", "opencode")
	invoke("uninstall", "--dry-run", "opencode")
	path := filepath.Join(home, "opencode/skills/agenta/SKILL.md")
	if _, err := os.Stat(path); err != nil || !strings.Contains(out.String(), "Would remove") {
		t.Fatalf("preview %s %v", out.String(), err)
	}
	invoke("uninstall", "opencode")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("skill left on disk: %v", err)
	}
	invoke("uninstall", "opencode")
	if !strings.Contains(out.String(), "Not installed") {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "state")); !os.IsNotExist(err) {
		t.Fatal("uninstall started daemon")
	}
	t.Setenv("AGENTA_TOKEN", "worker")
	if err := run(t.Context(), []string{"uninstall", "all"}, nil, &out); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Fatal(err)
	}
}

func TestInstallReplacesSetup(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"setup", "--help"}, nil, &out); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("old setup still accepted: %v %s", err, out.String())
	}
}

func TestInstallShowsNativeCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	config := filepath.Join(home, "test config")
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.WriteFile(filepath.Join(home, "pi"), []byte("#!/bin/sh\ncase $1 in list) exit 0;; install) echo \"$2\" > \"$HOME/pkg\";; *) exit 1;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"install"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "pkg"))
	if err != nil || strings.TrimSpace(string(data)) != "git:github.com/tenfyzhong/agenta@main" || !strings.Contains(out.String(), "pi install "+strings.TrimSpace(string(data))) {
		t.Fatalf("expected actual GitHub pi command for %q, got %s (%v)", data, out.String(), err)
	}
}
