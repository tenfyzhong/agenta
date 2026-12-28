package setup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveOnlyOwnedResources(t *testing.T) {
	t.Setenv("AGENTA_PLUGIN_SOURCE", "checkout")
	home := setupHome(t)
	root := filepath.Join(home, ".config/agenta/plugins")
	cli := filepath.Join(home, ".config/opencode/cli.json")
	writeConfig(t, cli, "{\n// private settings\n\"plugins\":[{\"package\":\"other\"}],\"other\":true}")
	if _, err := configure(t.Context(), []string{"opencode"}, false, new(pluginCalls).run); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Join(root, "mine.txt"), "my data")
	shared := filepath.Join(root, packageDir, skillFile)
	local := filepath.Join(home, ".config/opencode", skillFile)
	if _, err := Uninstall(t.Context(), []string{"opencode"}, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared, cli} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	data, _ := os.ReadFile(cli)
	if strings.Contains(string(data), "agenta") || !strings.Contains(string(data), "other") || !strings.Contains(string(data), "private settings") {
		t.Fatal(string(data))
	}
	writeConfig(t, local, "my skill")
	writeConfig(t, shared, "local edits")
	if _, err := Uninstall(t.Context(), nil, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{local, shared, filepath.Join(root, "mine.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, packageDir, "package.json")); !os.IsNotExist(err) {
		t.Fatal("managed manifest remains")
	}
}

func TestUninstallChecksOwnershipBeforeMutations(t *testing.T) {
	t.Setenv("AGENTA_PLUGIN_SOURCE", "checkout")
	home := setupHome(t)
	root := filepath.Join(home, ".config/agenta/plugins")
	if _, err := configure(t.Context(), []string{"opencode"}, false, new(pluginCalls).run); err != nil {
		t.Fatal(err)
	}
	run := func(_ context.Context, dir, host string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "plugin marketplace list --json" {
			t.Fatalf("unexpected operation: %v", args)
		}
		return []byte(`{"marketplaces":[{"name":"agenta","marketplaceSource":{"source":"/foreign"}}]}`), nil
	}
	if _, err := uninstall(t.Context(), []string{"codex", "opencode"}, false, run); err == nil {
		t.Fatal("foreign marketplace accepted")
	}
	for _, file := range []string{filepath.Join(root, packageDir, skillFile), filepath.Join(home, ".config/opencode", skillFile)} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeRemovalCommandsAndPreview(t *testing.T) {
	t.Setenv("AGENTA_PLUGIN_SOURCE", "checkout")
	home := setupHome(t)
	root := filepath.Join(home, ".config/agenta/plugins")
	pkg := filepath.Join(root, packageDir)
	agy := filepath.Join(home, ".gemini/config/plugins/agenta")
	writeConfig(t, filepath.Join(agy, ".antigravity-plugin/plugin.json"), `{"name":"agenta","repository":"https://github.com/tenfyzhong/agenta"}`)
	if _, err := configure(t.Context(), []string{"opencode"}, false, new(pluginCalls).run); err != nil {
		t.Fatal(err)
	}
	var calls []string
	run := func(_ context.Context, dir, host string, args ...string) ([]byte, error) {
		cmd := host + " " + strings.Join(args, " ")
		switch cmd {
		case "codex plugin marketplace list --json":
			return []byte(`{"marketplaces":[{"name":"agenta","marketplaceSource":{"source":"` + root + `"}}]}`), nil
		case "codex plugin list --marketplace agenta --json":
			return []byte(`{"installed":[{"pluginId":"agenta@agenta"}]}`), nil
		case "claude plugin marketplace list --json":
			return []byte(`[{"name":"agenta","path":"` + root + `"}]`), nil
		case "claude plugin list --json":
			return []byte(`[{"id":"agenta@agenta","scope":"user"}]`), nil
		case "omp plugin marketplace list":
			return []byte("  agenta   " + root), nil
		case "omp plugin list --json":
			return []byte(`{"marketplace":[{"id":"agenta@agenta","scope":"user"}]}`), nil
		case "agy plugin list --json":
			return []byte(`[{"name":"agenta","path":"` + agy + `"}]`), nil
		case "pi list":
			return []byte("  " + pkg + "\n  " + pkg + "-other"), nil
		default:
			calls = append(calls, cmd)
			return nil, nil
		}
	}
	for _, dry := range []bool{true, false} {
		removed, err := uninstall(t.Context(), []string{"all"}, dry, run)
		if err != nil || len(removed.Clients) != 6 || removed.SharedFiles == 0 {
			t.Fatalf("%+v %v", removed, err)
		}
		if dry && len(calls) > 0 {
			t.Fatalf("mutated in dry run: %v", calls)
		}
	}
	want := []string{"codex plugin remove agenta@agenta", "codex plugin marketplace remove agenta", "claude plugin uninstall agenta@agenta --scope user --keep-data", "claude plugin marketplace remove agenta --scope user", "agy plugin uninstall agenta", "pi remove " + pkg, "omp plugin uninstall agenta@agenta --scope user", "omp plugin marketplace remove agenta"}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatal(calls)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("shared root was left behind: %v", err)
	}
}
