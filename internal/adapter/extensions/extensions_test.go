package extensions

import (
	"bufio"
	"io"
	"net/http"
	"net/url"

	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInteractiveCommands(t *testing.T) {
	home := filepath.Join(t.TempDir(), "state with spaces")
	t.Setenv("AGENTA_HOME", home)
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	prompt := "Build source index (phase 1)\nAgenta delivery example42. Read the task."

	for _, provider := range []string{"pi", "omp", "opencode"} {
		t.Run(provider, func(t *testing.T) {
			binary := "/example/bin/" + provider
			argv, err := Command(provider, binary, prompt, "write")
			if err != nil {
				t.Fatal(err)
			}
			if len(argv) < 3 || argv[len(argv)-1] != prompt {
				t.Fatalf("expected the prompt passed as one argument, got %q", argv)
			}
			if provider == "opencode" {
				if argv[0] != binary || argv[1] != "--standalone" {
					t.Fatalf("expected standalone OpenCode, got %q", argv)
				}
				cli, _, err := OpenCodeConfig("write")
				if err != nil || !json.Valid([]byte(cli)) {
					t.Fatalf("expected JSON for OpenCode CLI plugins, got %q: %v", cli, err)
				}
			} else {
				flag := "-e"
				if provider == "omp" {
					flag = "--trusted-extension"
				}
				if argv[0] != binary || argv[1] != flag {
					t.Fatalf("expected native CLI extension flag, got %q", argv)
				}
				if info, err := os.Stat(argv[2]); err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("expected a private script, info %v, error %v", info, err)
				}
			}
		})
	}
}

func TestOpenCodePreservesSettingsAndInstallsWorkerBridge(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "{}")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{\"custom\":42}")
	cli, server, err := OpenCodeConfig("write")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Custom  int
		Plugins []map[string]string
	}
	if err := json.Unmarshal([]byte(server), &config); err != nil || config.Custom != 42 ||
		len(config.Plugins) != 1 {
		t.Fatalf("unexpected worker configuration: %s (%v)", server, err)
	}
	plugin := config.Plugins[0]["package"]
	if !strings.Contains(cli, plugin) {
		t.Fatalf("managed CLI and server plugin paths differ: %s %s", cli, server)
	}
	if _, err := os.Stat(filepath.Join(plugin, "server.mjs")); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledOpenCodeLoadsWorkerBridge(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") != "1" {
		t.Skip("set AGENTA_TEST_NATIVE=1 to exercise the installed CLI")
	}
	path, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("OpenCode unavailable")
	}
	dir := t.TempDir()
	t.Setenv("AGENTA_HOME", filepath.Join(dir, "agenta"))
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	_, config, err := OpenCodeConfig("read")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "serve", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"AGENTA_TOKEN=credential-fixture",
		"OPENCODE_SERVER_PASSWORD=agenta-fixture",
		"OPENCODE_CONFIG_CONTENT=" + config,
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	const listenPrefix = "server listening on http://127.0.0.1:"
	if err != nil || !strings.HasPrefix(line, listenPrefix) {
		t.Fatalf("OpenCode did not announce its isolated listener: %q %v", line, err)
	}
	base := strings.TrimPrefix(strings.TrimSpace(line), "server listening on ")
	query := "?" + url.Values{"location[directory]": []string{dir}}.Encode()
	get := func(endpoint string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+endpoint+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("opencode", "agenta-fixture")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("OpenCode %s: %s %v", endpoint, raw, err)
		}
		return raw
	}
	// Resolving skills initializes the location's plugin services.
	get("/api/skill")
	var state []byte
	for range 25 {
		state = get("/api/plugin")
		var plugins struct {
			Data []struct {
				ID    string
				State struct{ Status string }
			}
		}
		if err := json.Unmarshal(state, &plugins); err != nil {
			t.Fatal(err)
		}
		for _, plugin := range plugins.Data {
			if plugin.ID == "agenta-worker-cli" && plugin.State.Status == "active" {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("OpenCode did not activate its worker bridge: %s", state)
}

func TestExtensionAssetsUseDataDirectory(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		name := "xdg data"
		if explicit {
			name = "agenta home"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			data := filepath.Join(root, "xdg-data")
			config := filepath.Join(root, "xdg-config")
			t.Setenv("HOME", filepath.Join(root, "home"))
			t.Setenv("XDG_DATA_HOME", data)
			t.Setenv("XDG_CONFIG_HOME", config)
			t.Setenv("AGENTA_HOME", "")

			want := filepath.Join(data, "agenta")
			if explicit {
				want = filepath.Join(root, "custom-data")
				t.Setenv("AGENTA_HOME", want)
			}
			dir, err := installAssets()
			if err != nil {
				t.Fatal(err)
			}
			bundle := filepath.Dir(dir)
			if filepath.Base(dir) != "workers" || filepath.Dir(bundle) != filepath.Join(want, "extensions") {
				t.Errorf("extension asset location %q, want %s/extensions/<digest>/workers", dir, want)
			}
			if _, err := os.Stat(filepath.Join(bundle, "native.mjs")); err != nil {
				t.Fatalf("missing shared module next to workers: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "pi.ts")); err != nil {
				t.Fatalf("extension assets were not installed: %v", err)
			}
			if _, err := os.Stat(config); !os.IsNotExist(err) {
				t.Errorf("asset installation touched XDG_CONFIG_HOME: %v", err)
			}
			if explicit {
				if _, err := os.Stat(data); !os.IsNotExist(err) {
					t.Errorf("explicit AGENTA_HOME installation touched XDG_DATA_HOME: %v", err)
				}
			}
		})
	}
}

func TestReadModeRestrictsNativeTools(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	for _, provider := range []string{"pi", "omp", "opencode"} {
		argv, err := Command(provider, provider, "Agenta delivery task1. Read.", "read")
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Join(argv, " ")
		for _, flag := range []string{"--auto", "--auto-approve", "yolo"} {
			if strings.Contains(args, flag) {
				t.Errorf("%s passed an approval override in %q", provider, args)
			}
		}
		if provider == "opencode" {
			_, config, err := OpenCodeConfig("read")
			if err != nil || !strings.Contains(config, `"effect":"deny"`) {
				t.Errorf("missing OpenCode read profile in %q: %v", config, err)
			}
		}
		if provider != "opencode" && !strings.Contains(args, "--tools") {
			t.Errorf("missing %s tool allowlist in %q", provider, args)
		}
	}
}

func TestCommandRejectsInvalidInput(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	for _, test := range []struct{ provider, binary, prompt string }{
		{"unknown", "/bin/example", "Agenta delivery 42."},
		{"pi", "", "Agenta delivery 42."},
		{"omp", "/bin/example", ""},
		{"omp", "/bin/example", "Build source index\nExtra line\nAgenta delivery 42."},
		{"pi", "/bin/example", "Café index\nAgenta delivery 42."},
		{"opencode", "/bin/example", "--dangerous"},
	} {
		if argv, err := Command(test.provider, test.binary, test.prompt, "write"); err == nil {
			t.Errorf("Command(%q, %q, %q) succeeded with %q", test.provider, test.binary, test.prompt, argv)
		}
	}
}
