package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/adapter/native"
)

type pluginCalls struct{ args []string }

func (c *pluginCalls) run(_ context.Context, _ string, host string, args ...string) ([]byte, error) {
	c.args = append(c.args, strings.Join(append([]string{host}, args...), " "))
	switch host {
	case "codex":
		return []byte("{\"marketplaces\":[]}"), nil
	case "claude":
		return []byte("[]"), nil
	default:
		return nil, nil
	}
}

func TestInstallNativePluginForEveryHost(t *testing.T) {
	home := setupHome(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	calls := new(pluginCalls)
	result, err := configure(context.Background(), []string{"all"}, false, calls.run)
	if err != nil || len(result) != 6 {
		t.Fatalf("setup %+v %v", result, err)
	}
	root := filepath.Join(home, "config", "agenta", "plugins")
	common := filepath.Join(root, "plugins", "agenta")
	for _, command := range []string{
		"codex plugin add agenta@agenta", "claude plugin install agenta@agenta",
		"agy plugin install " + common,
		"pi install " + common, "omp plugin install agenta@agenta --force",
	} {
		if !slices.Contains(calls.args, command) {
			t.Errorf("missing %q in %v", command, calls.args)
		}
	}
	for _, f := range []string{
		".agents/plugins/marketplace.json", ".claude-plugin/marketplace.json",
		"plugins/agenta/.codex-plugin/plugin.json", "plugins/agenta/.claude-plugin/plugin.json",
		"plugins/agenta/package.json", "plugins/agenta/.antigravity-plugin/plugin.json",
		"plugins/agenta/hooks.json", "plugins/agenta/skills/agenta/SKILL.md",
		"plugins/agenta/extensions/pi.ts", "plugins/agenta/extensions/omp.ts",
		"plugins/agenta/opencode/root.mjs",
	} {
		raw, err := os.ReadFile(filepath.Join(root, f))
		if err != nil || filepath.Ext(f) == ".json" && !json.Valid(raw) {
			t.Errorf("broken plugin %s: %v %s", f, err, raw)
		}
	}
	// Lifecycle handlers are activated by the managed launch, never by
	// registering a global prompt hook in the user's main session.
	workerHook := filepath.Join(common, "hooks", "worker.sh")
	for _, host := range []string{"codex", "claude"} {
		argv, err := native.Command(host, "/opt/agenta", "Agenta delivery a1.", "read")
		if err != nil || !strings.Contains(strings.Join(argv, " "), workerHook) {
			t.Errorf("%s did not load the installed worker hook: %v %v", host, argv, err)
		}
	}
	for _, token := range []string{"", "credential-test"} {
		command := exec.Command("/bin/sh", workerHook, "codex", "/bin/echo")
		command.Env = []string{"AGENTA_TOKEN=" + token}
		result, err := command.Output()
		want := "{}"
		if token != "" {
			want = "hook codex"
		}
		if err != nil || strings.TrimSpace(string(result)) != want {
			t.Fatalf("worker hook: %q %v, want %q", result, err, want)
		}
	}
	for _, hostDir := range []string{".codex", ".claude", ".pi/agent", ".omp/agent", ".gemini/config"} {
		if _, err := os.Stat(filepath.Join(home, hostDir, "skills/agenta/SKILL.md")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s got a loose skill instead of a native plugin", hostDir)
		}
	}
}

func TestSetupPreviewDoesNotInstall(t *testing.T) {
	home := setupHome(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	fake := new(pluginCalls)
	got, err := configure(context.Background(), []string{"all"}, true, fake.run)
	if err != nil || len(got) != 6 || len(fake.args) != 0 {
		t.Fatal(got, err, fake)
	}
	if _, err := os.Stat(filepath.Join(home, "cfg")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestPluginManifestsExposePiAndOMP(t *testing.T) {
	files, err := pluginFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", packageDir + "/"} {
		var pkg struct {
			Pi  struct{ Extensions, Skills []string }
			Omp struct{ Extensions []string }
		}
		if err := json.Unmarshal(files[prefix+"package.json"], &pkg); err != nil {
			t.Fatal(err)
		}
		for agent, paths := range map[string][]string{"pi": pkg.Pi.Extensions, "omp": pkg.Omp.Extensions} {
			if len(paths) != 1 || filepath.Join(prefix, paths[0]) != packageDir+"/extensions/"+agent+".ts" {
				t.Errorf("incomplete %s package in %s: %v", agent, prefix, paths)
			}
		}
		if len(pkg.Pi.Skills) != 1 || filepath.Join(prefix, pkg.Pi.Skills[0], "agenta/SKILL.md") != packageDir+"/"+skillFile {
			t.Errorf("missing pi skill in %s", prefix)
		}
	}
}
