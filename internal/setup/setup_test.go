package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tailscale/hujson"
)

func setupHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	for _, k := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "PI_CONFIG_DIR", "OMP_PROFILE", "PI_PROFILE", "XDG_CONFIG_HOME", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG"} {
		t.Setenv(k, "")
	}
	return home
}

func writeConfig(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

const testURL = "http://127.0.0.1:2567/mcp"

func issue(previous string) (Credential, error) {
	if previous == "" {
		previous = "client_test"
	}
	return Credential{URL: testURL, Token: previous}, nil
}

func TestSetUpSupportedAgents(t *testing.T) {
	home := setupHome(t)
	openCode := filepath.Join(home, ".config/opencode/opencode.jsonc")
	writeConfig(t, openCode, "{\n  // keep my server\n  \"mcp\": {\"servers\": {\"other\": {\"url\": \"https://example.org\"},}},\n  \"n\": 9007199254740993,\n}\n")
	writeConfig(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"other":{"type":"http","url":"https://example.org"}},"key":42}`)
	issued := 0
	results, err := Configure([]string{"all"}, false, func(previous string) (Credential, error) {
		issued++
		return issue(previous)
	})
	if err != nil || len(results) != 6 || issued != 6 {
		t.Fatalf("setup: %d reports, %d credentials, %v", len(results), issued, err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".gemini/config/hooks.json")); err != nil {
		t.Fatalf("missing worker hooks: %v", err)
	}
	for _, tc := range []struct{ name, path, kind, url string }{
		{"codex", ".codex/config.toml", "", ""},
		{"claude", ".claude.json", "http", "url"},
		{"agy", ".gemini/config/mcp_config.json", "", "serverUrl"},
		{"opencode", ".config/opencode/opencode.jsonc", "remote", "url"},
		{"omp", ".omp/agent/mcp.json", "http", "url"},
		{"pi", ".pi/agent/mcp.json", "", "url"},
	} {
		file := filepath.Join(home, tc.path)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("expected private %s config", tc.name)
		}
		if tc.name == "codex" {
			if !bytes.Contains(data, []byte(testURL)) || !bytes.Contains(data, []byte("Bearer client_test")) {
				t.Error("missing Codex HTTP credentials")
			}
			continue
		}
		if tc.name == "opencode" {
			for _, part := range []string{"// keep my server", "9007199254740993", "https://example.org"} {
				if !bytes.Contains(data, []byte(part)) {
					t.Fatalf("OpenCode lost %s", part)
				}
			}
			data, err = hujson.Standardize(data)
			if err != nil {
				t.Fatal(err)
			}
		}
		var config struct {
			MCPServers map[string]map[string]any
			MCP        struct{ Servers map[string]map[string]any }
		}
		if err = json.Unmarshal(data, &config); err != nil {
			t.Fatal(err)
		}
		entry := config.MCPServers["agenta"]
		if tc.name == "opencode" {
			entry = config.MCP.Servers["agenta"]
		}
		if tc.name == "claude" && config.MCPServers["other"] == nil {
			t.Fatal("lost other server")
		}
		if entry[tc.url] != testURL || tc.kind != "" && entry["type"] != tc.kind {
			t.Fatalf("wrong %s endpoint", tc.name)
		}
		wantHeader := "Bearer client_test"
		if tc.name == "omp" {
			wantHeader = "Bearer ${AGENTA_TOKEN:-client_test}"
		}
		if entry["headers"].(map[string]any)["Authorization"] != wantHeader {
			t.Fatalf("wrong %s authentication", tc.name)
		}
		if tc.name == "agy" && entry["headers"].(map[string]any)["X-Agenta-Host"] != "antigravity" {
			t.Fatal("missing Antigravity host header")
		}
	}
	results, err = Configure([]string{"all"}, false, func(previous string) (Credential, error) {
		if previous != "client_test" {
			t.Fatal("did not recognize configured token")
		}
		return issue(previous)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Changed {
			t.Errorf("unnecessary rewrite of %s", r.Name)
		}
	}

	// Verify Pi, OMP and OpenCode root extensions were installed and reported.
	for _, rel := range []string{
		".pi/agent/extensions/agenta/index.ts",
		".pi/agent/extensions/agenta/native.mjs",
		".omp/agent/extensions/agenta/index.ts",
		".omp/agent/extensions/agenta/native.mjs",
		".config/opencode/plugins/agenta/index.mjs",
		".config/opencode/plugins/agenta/package.json",
		".config/opencode/cli.json",
	} {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Errorf("missing installed root extension asset %s: %v", rel, err)
		}
	}
	cliData, err := os.ReadFile(filepath.Join(home, ".config/opencode/cli.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cliData, []byte(filepath.Join(home, ".config/opencode/plugins/agenta"))) {
		t.Fatalf("expected OpenCode cli.json to register Agenta plugin, got %s", cliData)
	}
}

func TestManagedWorkerHooks(t *testing.T) {
	home := setupHome(t)
	path := filepath.Join(home, ".gemini/config/hooks.json")
	writeConfig(t, path, `{"custom":{"Stop":[]},"n":9007199254740993}`)
	preview, err := Configure([]string{"agy"}, true, nil)
	if err != nil || preview[0].HookPath != path {
		t.Fatalf("preview %v %v", preview, err)
	}
	if body, _ := os.ReadFile(path); bytes.Contains(body, []byte("agenta")) {
		t.Fatal("dry run installed hooks")
	}
	for i := range 2 {
		results, err := Configure([]string{"agy"}, false, issue)
		if err != nil || results[0].Changed != (i == 0) {
			t.Fatalf("setup: %v %v", results, err)
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"custom", "9007199254740993", "agenta-worker", "AGENTA_TOKEN", "AGENTA_BIN", "PreInvocation", "Stop", "hook agy"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Fatalf("missing %s: %s", want, body)
		}
	}
	for range 2 {
		if _, err := RemoveWorkerHooks(false); err != nil {
			t.Fatal(err)
		}
	}
	if body, _ := os.ReadFile(path); bytes.Contains(body, []byte("agenta-worker")) || !bytes.Contains(body, []byte("custom")) {
		t.Fatal(string(body))
	}
	for _, invalid := range []string{"malformed", `{"agenta-worker":{"custom":true}}`} {
		writeConfig(t, path, invalid)
		if _, err := Configure([]string{"agy"}, true, nil); err == nil {
			t.Fatal("would overwrite invalid or foreign hooks")
		}
	}
}

func TestSetupSelectionAndOverrides(t *testing.T) {
	home := setupHome(t)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, "pi-data"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-data"))
	writeConfig(t, filepath.Join(home, "codex-data/config.toml"), "# settings\n")
	if err := os.WriteFile(filepath.Join(home, "pi"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	detected, err := Configure(nil, true, nil)
	if err != nil || len(detected) != 2 {
		t.Fatalf("detection %v %v", detected, err)
	}
	if _, err := Configure([]string{"unknown"}, false, issue); err == nil {
		t.Fatal("unknown agent accepted")
	}
	got, err := Configure([]string{"claude-code", "claude", "pi", "opencode", "codex"}, false, issue)
	if err != nil || len(got) != 4 {
		t.Fatalf("selection %v %v", got, err)
	}
	for _, path := range []string{"codex-data/config.toml", "pi-data/mcp.json", "xdg/opencode/opencode.json", "claude-data/.claude.json"} {
		data, err := os.ReadFile(filepath.Join(home, path))
		if err != nil || !bytes.Contains(data, []byte(testURL)) {
			t.Fatalf("missing endpoint in %s: %v", path, err)
		}
	}
}

func TestSetupRefusesUnsafeOrBrokenFilesBeforeIssuingSecrets(t *testing.T) {
	for _, bad := range []string{`[]`, `{"mcpServers":false}`, `{"mcpServers":{},"mcpServers":{}}`, `{"mcpServers":{"agenta":42}}`, `{"bad":secret-value}`, "", "symlink"} {
		t.Run(bad, func(t *testing.T) {
			home := setupHome(t)
			file := filepath.Join(home, ".claude.json")
			if bad == "symlink" {
				writeConfig(t, file+".target", "{}")
				if err := os.Symlink(file+".target", file); err != nil {
					t.Fatal(err)
				}
			} else {
				writeConfig(t, file, bad)
			}
			_, err := Configure([]string{"codex", "claude"}, false, func(string) (Credential, error) { t.Fatal("unexpected provisioning"); return Credential{}, nil })
			if err == nil || strings.Contains(err.Error(), "secret-value") {
				t.Fatalf("unsafe result: %v", err)
			}
			if _, err = os.Stat(filepath.Join(home, ".codex/config.toml")); !os.IsNotExist(err) {
				t.Fatal("partial changes")
			}
		})
	}
}

func TestSetupDoesNotOverwriteConcurrentEdit(t *testing.T) {
	home := setupHome(t)
	file := filepath.Join(home, ".claude.json")
	writeConfig(t, file, `{"enabled":true}`)
	_, err := Configure([]string{"claude"}, false, func(old string) (Credential, error) {
		writeConfig(t, file, `{"enabled":false}`)
		return issue(old)
	})
	if err == nil {
		t.Fatal("lost concurrent edit")
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != `{"enabled":false}` {
		t.Fatal("changed file")
	}
	_, err = Configure([]string{"claude"}, false, func(string) (Credential, error) { return Credential{}, errors.New("offline") })
	if err == nil {
		t.Fatal("missing provisioning error")
	}
}

func TestSetupPreservesOpenCodeCLIPluginsAndRefusesSymlinks(t *testing.T) {
	home := setupHome(t)
	cliPath := filepath.Join(home, ".config/opencode/cli.json")
	writeConfig(t, cliPath, "{\n  \"plugins\": [\n    \"github:tenfyzhong/agentix#main::path:plugins/agentix-bridge\"\n  ]\n}\n")

	results, err := Configure([]string{"opencode"}, false, issue)
	if err != nil || len(results) != 1 || !results[0].Changed || results[0].ExtensionPath == "" {
		t.Fatalf("opencode setup: %+v, %v", results, err)
	}
	data, err := os.ReadFile(cliPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Plugins []any `json:"plugins"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Plugins) != 2 || doc.Plugins[0] != "github:tenfyzhong/agentix#main::path:plugins/agentix-bridge" {
		t.Fatalf("existing plugin lost or duplicated: %s", data)
	}
	// Idempotent re-run must not duplicate the plugin entry.
	results, err = Configure([]string{"opencode"}, false, issue)
	if err != nil || results[0].Changed {
		t.Fatalf("expected idempotent opencode re-run, got %+v, %v", results, err)
	}

	// Refuse symlinked cli.json before issuing credentials.
	home2 := setupHome(t)
	cli2 := filepath.Join(home2, ".config/opencode/cli.json")
	writeConfig(t, cli2+".target", `{"plugins":[]}`)
	if err := os.Symlink(cli2+".target", cli2); err != nil {
		t.Fatal(err)
	}
	_, err = Configure([]string{"opencode"}, false, func(string) (Credential, error) {
		t.Fatal("unexpected credential provisioning on symlinked cli.json")
		return Credential{}, nil
	})
	if err == nil {
		t.Fatal("expected symlink rejection for cli.json")
	}
}
