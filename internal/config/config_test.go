package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPPortPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		env     string
		want    int
	}{
		{name: "missing config", want: 2200},
		{name: "empty config object", content: `{}`, want: 2200},
		{name: "configured port", content: `{"mcp_port":3210}`, want: 3210},
		{name: "environment overrides file", content: `{"mcp_port":3210}`, env: "3211", want: 3211},
		{name: "environment overrides invalid file", content: `{`, env: "3211", want: 3211},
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
				if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tc.content), 0o600); err != nil {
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
