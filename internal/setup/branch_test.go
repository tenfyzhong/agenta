package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPublishedPluginBranch(t *testing.T) {
	home := setupHome(t)
	t.Setenv("AGENTA_PLUGIN_SOURCE", "branch")
	writeConfig(t, filepath.Join(home, ".codex/config.toml"), "[marketplaces.agenta]\nref = 'main'\n")
	const branch = "fix/plugin-source"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	oldLocal := filepath.Join(home, ".config/agenta/plugins/plugins/agenta")
	cli := filepath.Join(home, ".config/opencode/cli.json")
	writeConfig(t, cli, `{"plugins":[{"package":"github:tenfyzhong/agenta#main::path:plugins/agenta"},{"package":"github:other/agenta#main::path:plugins/agenta"}]}`)
	var actions []string
	run := func(_ context.Context, _ string, host string, args ...string) ([]byte, error) {
		cmd := host + " " + strings.Join(args, " ")
		switch cmd {
		case "git branch --show-current":
			return []byte(branch + "\n"), nil
		case "git ls-remote --exit-code --heads https://github.com/tenfyzhong/agenta.git refs/heads/" + branch:
			return []byte(sha + "\trefs/heads/" + branch + "\n"), nil
		case "git show " + sha + ":plugins/agenta/skills/agenta/SKILL.md":
			return []byte("remote skill"), nil
		case "codex plugin marketplace list --json":
			return []byte(`{"marketplaces":[{"name":"agenta","marketplaceSource":{"source":"https://github.com/tenfyzhong/agenta.git"}}]}`), nil
		case "claude plugin marketplace list --json":
			return []byte(`[{"name":"agenta","source":"github","repo":"tenfyzhong/agenta","ref":"main"}]`), nil
		case "claude plugin list --json":
			return []byte(`[{"id":"agenta@agenta","scope":"user"}]`), nil
		case "omp plugin marketplace list":
			return []byte("agenta  tenfyzhong/agenta"), nil
		case "pi list":
			return []byte("git:github.com/tenfyzhong/agenta@main\n  " + oldLocal), nil
		}
		actions = append(actions, cmd)
		return nil, nil
	}
	if _, err := configure(t.Context(), []string{"all"}, false, run); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(home, ".config/agenta/omp-marketplace")
	want := []string{
		"codex plugin marketplace remove agenta",
		"codex plugin marketplace add tenfyzhong/agenta --ref " + branch,
		"codex plugin add agenta@agenta",
		"claude plugin uninstall agenta@agenta --scope user --keep-data",
		"claude plugin marketplace remove agenta --scope user",
		"claude plugin marketplace add tenfyzhong/agenta@" + branch,
		"claude plugin install agenta@agenta",
		"agy plugin install https://github.com/tenfyzhong/agenta/tree/" + branch + "/plugins/agenta",
		"pi install git:github.com/tenfyzhong/agenta@" + branch,
		"pi remove " + oldLocal,
		"omp plugin marketplace remove agenta",
		"omp plugin marketplace add " + catalog,
		"omp plugin install agenta@agenta --force",
	}
	if !slices.Equal(actions, want) {
		t.Fatalf("got %q, want %q", actions, want)
	}
	data, err := os.ReadFile(filepath.Join(catalog, ".omp-plugin/marketplace.json"))
	var doc struct {
		Plugins []struct {
			Source struct{ Source, URL, Ref, Path string }
		}
	}
	if err != nil || json.Unmarshal(data, &doc) != nil || len(doc.Plugins) != 1 {
		t.Fatalf("OMP catalog: %v %s", err, data)
	}
	if src := doc.Plugins[0].Source; src.Source != "git-subdir" || src.Ref != branch || src.URL != GitHubURL+".git" || src.Path != packageDir {
		t.Fatalf("OMP source: %+v", src)
	}
	data, err = os.ReadFile(cli)
	if err != nil || !strings.Contains(string(data), "github:tenfyzhong/agenta#"+branch+"::path:plugins/agenta") || !strings.Contains(string(data), "other/agenta#main") || strings.Contains(string(data), "tenfyzhong/agenta#main") {
		t.Fatalf("OpenCode config: %s %v", data, err)
	}
	if _, err := uninstall(t.Context(), []string{"opencode"}, false, run); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cli)
	if err != nil || strings.Contains(string(data), "tenfyzhong/agenta") || !strings.Contains(string(data), "other/agenta#main") {
		t.Fatalf("OpenCode uninstall: %s %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cli), skillFile)); !os.IsNotExist(err) {
		t.Fatal("remote skill left behind")
	}
}

func TestPluginSwitchFailurePreservesPreviousInstall(t *testing.T) {
	home := setupHome(t)
	t.Setenv("AGENTA_PLUGIN_SOURCE", "")
	local := filepath.Join(home, ".config/agenta/plugins/plugins/agenta")
	failed := errors.New("fetch failed")
	for _, fail := range []string{"plugin marketplace remove agenta --scope user", "plugin marketplace add tenfyzhong/agenta@main", "install git:github.com/tenfyzhong/agenta@main"} {
		t.Run(fail, func(t *testing.T) {
			var actions []string
			run := func(_ context.Context, _ string, host string, args ...string) ([]byte, error) {
				cmd := strings.Join(args, " ")
				switch cmd {
				case "plugin marketplace list --json":
					return []byte(`[{"name":"agenta","source":"github","repo":"tenfyzhong/agenta","ref":"fix/previous"}]`), nil
				case "plugin list --json":
					return []byte(`[{"id":"agenta@agenta","scope":"user"}]`), nil
				case "list":
					return []byte(local), nil
				}
				actions = append(actions, cmd)
				if cmd == fail {
					return nil, failed
				}
				return nil, nil
			}
			host := "claude"
			want := []string{"plugin uninstall agenta@agenta --scope user --keep-data", "plugin marketplace remove agenta --scope user"}
			if strings.HasPrefix(fail, "install ") {
				host, want = "pi", []string{fail}
			} else {
				if strings.Contains(fail, "marketplace add") {
					want = append(want, fail, "plugin marketplace add tenfyzhong/agenta@fix/previous")
				}
				want = append(want, "plugin install agenta@agenta")
			}
			_, err := configure(t.Context(), []string{host}, false, run)
			if !errors.Is(err, failed) || !slices.Equal(actions, want) {
				t.Fatalf("got %q, %v, want %q", actions, err, want)
			}
		})
	}
}

func TestPluginBranchUninstall(t *testing.T) {
	home := setupHome(t)
	catalog := filepath.Join(home, ".config/agenta/omp-marketplace")
	path := filepath.Join(catalog, ".omp-plugin/marketplace.json")
	writeConfig(t, path, string(ompCatalog("feat/a")))
	var actions []string
	run := func(_ context.Context, _ string, host string, args ...string) ([]byte, error) {
		cmd := host + " " + strings.Join(args, " ")
		switch cmd {
		case "omp plugin marketplace list":
			return []byte("agenta  " + catalog), nil
		case "omp plugin list --json":
			return []byte("{}"), nil
		case "pi list":
			return []byte("git:github.com/tenfyzhong/agenta@feat/a\ngit:github.com/tenfyzhong/agenta-other@feat/a"), nil
		}
		actions = append(actions, cmd)
		return nil, nil
	}
	_, err := uninstall(t.Context(), []string{"pi", "omp"}, false, run)
	if err != nil || !slices.Equal(actions, []string{"pi remove git:github.com/tenfyzhong/agenta@feat/a", "omp plugin marketplace remove agenta"}) {
		t.Fatalf("uninstall: %q %v", actions, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("catalog left behind")
	}
}

func TestPluginMarketplaceOwnership(t *testing.T) {
	home := setupHome(t)
	t.Setenv("AGENTA_PLUGIN_SOURCE", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom-codex"))
	writeConfig(t, filepath.Join(home, "custom-codex/config.toml"), "[marketplaces.agenta]\nref = 'fix/old'\n")
	root := filepath.Join(home, ".config/agenta/plugins")
	for _, location := range []string{GitHubURL + ".git", root, "/foreign", "https://github.com/other/agenta.git"} {
		var actions []string
		run := func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
			cmd := strings.Join(args, " ")
			if cmd == "plugin marketplace list --json" {
				return []byte(`{"marketplaces":[{"name":"agenta","marketplaceSource":{"source":"` + location + `"}}]}`), nil
			}
			actions = append(actions, cmd)
			return nil, nil
		}
		_, err := configure(t.Context(), []string{"codex"}, false, run)
		if location == root || location == GitHubURL+".git" {
			if err != nil || !slices.Equal(actions, []string{"plugin marketplace remove agenta", "plugin marketplace add tenfyzhong/agenta --ref main", "plugin add agenta@agenta"}) {
				t.Errorf("switch from %s: %q %v", location, actions, err)
			}
		} else if err == nil || len(actions) > 0 {
			t.Errorf("accepted foreign source %s: %q %v", location, actions, err)
		}
	}
}
