package main

import (
	"bytes"
	"encoding/json"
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
	var result struct {
		Clients []struct{ Agent, Path string }
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Clients) != 6 {
		t.Fatalf("unexpected preview: %s", out.Bytes())
	}
	for _, host := range result.Clients {
		if filepath.Base(host.Path) != "SKILL.md" || strings.Contains(host.Path, "missing") {
			t.Fatal(host)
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
