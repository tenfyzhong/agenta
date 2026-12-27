package extensions

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testMCPURL = "http://127.0.0.1:47331/mcp"

func TestInstalledOpenCodeReadsInlineMCPConfig(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") == "" {
		t.Skip("set AGENTA_TEST_NATIVE to exercise the installed OpenCode CLI")
	}
	opencode, err := exec.LookPath("opencode")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("AGENTA_HOME", filepath.Join(dir, "agenta-data"))
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	argv, err := Command("opencode", opencode, "Agenta delivery test. Read.", "read")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	cli, server, err := OpenCodeConfig("read")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, argv[0], "debug", "config", argv[1])
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"OPENCODE_DISABLE_MODELS_FETCH=true", "OPENCODE_DISABLE_AUTOUPDATE=true",
		"AGENTA_TOKEN=test-only-worker-token",
		"OPENCODE_CLI_CONFIG_CONTENT=" + cli, "OPENCODE_CONFIG_CONTENT=" + server,
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("OpenCode MCP discovery: %v\n%s", err, output)
	}
	if !json.Valid(output) || !strings.Contains(string(output), testMCPURL) || !strings.Contains(string(output), `"agenta"`) ||
		!strings.Contains(string(output), `"type": "remote"`) || !strings.Contains(string(output), `"Authorization":`) {
		t.Fatalf("OpenCode did not resolve the inline Agenta MCP configuration\n%s", output)
	}
}

func TestInteractiveCommands(t *testing.T) {
	home := filepath.Join(t.TempDir(), "state with spaces")
	t.Setenv("AGENTA_HOME", home)
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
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

func TestOpenCodeUsesHTTPMCP(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
	t.Setenv("AGENTA_TOKEN", "test-only-worker-token")
	t.Setenv("OPENCODE_CLI_CONFIG_CONTENT", "")
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"mcp":{"servers":{"existing":{"type":"remote","url":"http://127.0.0.1:1/mcp"},"agenta":{"type":"remote","url":"http://127.0.0.1:2/mcp"}}}}`)
	argv, err := Command("opencode", "/bin/opencode", "Agenta delivery b1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(argv, " "), "test-only-worker-token") {
		t.Fatal("worker token included in command arguments")
	}
	_, raw, err := OpenCodeConfig("read")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "test-only-worker-token") {
		t.Fatal("worker token included in config")
	}
	var config struct {
		MCP struct {
			Servers map[string]struct {
				Type     string            `json:"type"`
				URL      string            `json:"url"`
				Headers  map[string]string `json:"headers"`
				OAuth    *bool             `json:"oauth"`
				CodeMode *bool             `json:"codemode"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatal(err)
	}
	server := config.MCP.Servers["agenta"]
	if server.Type != "remote" || server.URL != testMCPURL || server.Headers["Authorization"] != "Bearer {env:AGENTA_TOKEN}" ||
		server.OAuth == nil || *server.OAuth || server.CodeMode == nil || *server.CodeMode {
		t.Errorf("expected an HTTP OpenCode config with a worker credential reference, got %#v", server)
	}
	if got := config.MCP.Servers["existing"]; got.Type != "remote" || got.URL != "http://127.0.0.1:1/mcp" {
		t.Errorf("OpenCode changed the existing MCP server: %+v", got)
	}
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
			if base := filepath.Dir(dir); base != filepath.Join(want, "extensions") {
				t.Errorf("extension asset location %q, want a child of %q", dir, filepath.Join(want, "extensions"))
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
	t.Setenv("AGENTA_MCP_URL", testMCPURL)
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

func TestPiWriteWorkerExcludesParentAgentaTools(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	argv, err := Command("pi", "pi", "Agenta delivery task1. Read.", "write")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--exclude-tools mcp__agenta__*") || strings.Contains(joined, "--no-mcp") {
		t.Fatal("managed Pi must keep unrelated MCP tools while using the Agenta extension")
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
