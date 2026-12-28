package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupDryRunIgnoresWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(root, "missing"))
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("OPENCODE_CONFIG", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"setup", "--dry-run", "all"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Would install", "codex", "claude", "agy", "opencode", "pi", "omp", "Skill", "extensions/pi.ts", "extensions/omp.ts", "Hook", "message_end", "SessionStart", "PreInvocation"} {
		if !strings.Contains(out.String(), want) || strings.HasPrefix(out.String(), "{") {
			t.Errorf("missing %q in setup preview: %s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(root, "config")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote files")
	}
}

func TestSetupDesktopClients(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"AGENTA_TOKEN", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	var out bytes.Buffer
	if err := run(t.Context(), []string{"setup", "opencode"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "data")); !os.IsNotExist(err) {
		t.Fatal("setup started daemon")
	}
	data, err := os.ReadFile(filepath.Join(home, "config/opencode/skills/agenta/SKILL.md"))
	if err != nil || len(data) > 950 {
		t.Fatalf("missing or long skill: %v %s", err, data)
	}
	for _, want := range []string{"name: agenta", "agenta help delegate", "agenta help plan", "agenta help receive", "agenta help collect", "agenta call receive"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestWorkerCannotSetUpClients(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("AGENTA_TOKEN", "managed-worker")
	var out bytes.Buffer
	err := run(t.Context(), []string{"setup", "all"}, nil, &out)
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
	invoke("setup", "opencode")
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
