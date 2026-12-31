package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func setupHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	for _, key := range []string{"XDG_CONFIG_HOME", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG", "CODEX_HOME"} {
		t.Setenv(key, "")
	}
	return home
}

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupSelectionAndOverrides(t *testing.T) {
	home := setupHome(t)
	writeConfig(t, filepath.Join(home, "pi"), "")
	if err := os.Chmod(filepath.Join(home, "pi"), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := selectClients(nil); err != nil || len(got) != 1 || got[0] != "pi" {
		t.Fatal(got, err)
	}
	if _, err := selectClients([]string{"unknown"}); err == nil {
		t.Fatal("unknown host accepted")
	}
	if got, err := selectClients([]string{"claude-code", "claude", "antigravity", "pi"}); err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	t.Setenv("OPENCODE_CONFIG_DIR", filepath.Join(home, "custom/opencode"))
	got, err := configure(t.Context(), []string{"opencode"}, true, new(pluginCalls).run)
	if err != nil || got[0].Path != filepath.Join(home, "custom/opencode", skillFile) {
		t.Fatal(got, err)
	}
}

func TestSetupRefusesUnmanagedSkillAndConcurrentEdit(t *testing.T) {
	home := setupHome(t)
	target := filepath.Join(home, ".config/opencode", skillFile)
	writeConfig(t, target, "custom")
	calls := new(pluginCalls)
	if _, err := configure(t.Context(), []string{"codex", "opencode"}, false, calls.run); err == nil {
		t.Fatal("overwriting foreign skill")
	}
	if len(calls.args) != 0 {
		t.Fatal("configured a plugin after preflight failed")
	}
	before, info, err := readConfig(target)
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, target, "concurrent")
	if err := (fileEdit{before: before, info: info, after: []byte("new")}).save(target); err == nil {
		t.Fatal("lost concurrent edit")
	}
}

func TestSetupPreservesOpenCodeCLIPluginsAndRefusesSymlinks(t *testing.T) {
	home := setupHome(t)
	base := filepath.Join(home, ".config/opencode")
	path := filepath.Join(base, "cli.json")
	writeConfig(t, path, "{\n  // keep this\n  \"big\": 9007199254740993,\n  \"plugins\": [\"unrelated\", {\"package\":\""+filepath.Join(base, "plugins/agenta")+"\"}],\n}\n")
	calls := new(pluginCalls)
	for i := range 2 {
		result, err := configure(context.Background(), []string{"opencode"}, false, calls.run)
		if err != nil || len(result) != 1 || result[0].Changed != (i == 0) {
			t.Fatal(result, err)
		}
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"// keep this", "9007199254740993", "unrelated", "plugins/agenta"} {
		if !bytes.Contains(actual, []byte(want)) {
			t.Fatalf("lost %s: %s", want, actual)
		}
	}
	if err := os.Rename(path, path+".target"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".target", path); err != nil {
		t.Fatal(err)
	}
	if _, err := configure(t.Context(), []string{"opencode"}, false, calls.run); err == nil {
		t.Fatal("overwriting symlink")
	}
}

func TestAgySetupReplacesOnlyOwnedLegacyGroup(t *testing.T) {
	home := setupHome(t)
	path := filepath.Join(home, ".gemini/config/hooks.json")
	entry := []map[string]string{{"type": "command", "command": workerCommand}}
	writeConfig(t, path, string(jsonAsset(map[string]any{"agenta-worker": map[string]any{"PreInvocation": entry, "Stop": entry}, "other": map[string]any{"Stop": []string{}}})))
	calls := new(pluginCalls)
	if _, err := configure(t.Context(), []string{"agy"}, true, calls.run); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(path); !bytes.Contains(body, []byte("agenta-worker")) {
		t.Fatal("preview removed hooks")
	}
	if _, err := configure(t.Context(), []string{"agy"}, false, calls.run); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(path); bytes.Contains(body, []byte("agenta-worker")) || !bytes.Contains(body, []byte("other")) {
		t.Fatalf("unexpected hooks: %s", body)
	}
}

func TestPiSetupRetiresOldRootExtension(t *testing.T) {
	home := setupHome(t)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	old := filepath.Join(home, ".pi/agent/extensions/agenta/index.ts")
	writeConfig(t, old, legacyRootEntry("pi"))
	if _, err := configure(t.Context(), []string{"pi"}, true, new(pluginCalls).run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err)
	}
	if _, err := configure(t.Context(), []string{"pi"}, false, new(pluginCalls).run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("legacy and new Pi extensions would both load")
	}
	writeConfig(t, old, "custom")
	if _, err := configure(t.Context(), []string{"pi"}, false, new(pluginCalls).run); err == nil {
		t.Fatal("customized extension would be loaded twice")
	}
}
