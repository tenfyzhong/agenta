package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardOptOut(t *testing.T) {
	for value, disabled := range map[string]bool{"": false, "dashboard = true": false, "dashboard = false": true} {
		got, err := decode([]byte(value))
		if err != nil || got.DisableDashboard != disabled {
			t.Errorf("%q = %+v, %v", value, got, err)
		}
	}
	if _, err := decode([]byte("dashboard = 1")); err == nil {
		t.Fatal("non-boolean accepted")
	}
}

func TestMCPPortPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		env     string
		want    int
	}{
		{name: "missing config", want: 2200},
		{name: "comments only", content: "# Use the defaults\n", want: 2200},
		{name: "configured port", content: "mcp_port = 3210 # local service\n", want: 3210},
		{name: "environment overrides file", content: "mcp_port = 3210", env: "3211", want: 3211},
		{name: "environment overrides invalid file", content: "mcp_port =", env: "3211", want: 3211},
		{name: "environment allows ephemeral port", env: "0", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", root)
			t.Setenv("AGENTA_MCP_PORT", tc.env)
			dir := filepath.Join(root, "agenta")
			if tc.content != "" {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := MCPPort(); err != nil || got != tc.want {
				t.Fatalf("MCPPort() = %d, %v, want %d", got, err, tc.want)
			}
			if tc.content == "" {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("missing config directory should remain absent, stat returned %v", err)
				}
			}
		})
	}
}

func TestLoadOnlyReadsTOML(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	dir := filepath.Join(root, "agenta")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := []byte(`{"mcp_port":1234,"rex_bin":"/old/rex"}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(); err != nil || got != (Settings{}) {
		t.Fatalf("unexpected settings without config.toml: %+v, %v", got, err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected a TOML syntax error identifying %s, got %v", path, err)
	}
	data := "rex_bin = '/Applications/Rex Terminal/rex'\nmcp_port = 3200\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	want := Settings{RexBin: "/Applications/Rex Terminal/rex", MCPPort: 3200}
	if got, err := Load(); err != nil || got != want {
		t.Fatalf("Load() = %+v, %v, want %+v", got, err, want)
	}
}

func TestMCPPortRejectsInvalidEnvironment(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, value := range []string{"65536", "-1", "0.0.0.0:8080", "localhost:http"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("AGENTA_MCP_PORT", value)
			if _, err := MCPPort(); err == nil || !strings.Contains(err.Error(), "AGENTA_MCP_PORT") {
				t.Fatalf("MCPPort() error = %v, want an error identifying AGENTA_MCP_PORT", err)
			}
		})
	}
}
