package rex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRexExecutableConfigPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		useXDG bool
		config string
		env    bool
		want   string
	}{
		{name: "environment overrides invalid config", useXDG: true, config: "invalid", env: true, want: "env"},
		{name: "XDG config overrides PATH", useXDG: true, config: "valid", want: "config"},
		{name: "MCP port and Rex executable share the XDG config", useXDG: true, config: "combined", want: "config"},
		{name: "MCP port alone falls back to PATH", useXDG: true, config: "mcp", want: "path"},
		{name: "home config overrides PATH", config: "valid", want: "config"},
		{name: "missing config falls back to PATH", useXDG: true, want: "path"},
		{name: "empty object falls back to PATH", useXDG: true, config: "empty", want: "path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pathBin := rexExecutableFixture(t, tc.useXDG)
			envBin := filepath.Join(dir, "env Rex")
			configBin := filepath.Join(dir, "configured Rex")
			if tc.env {
				t.Setenv("AGENTA_REX_BIN", envBin)
			}
			switch tc.config {
			case "valid", "combined", "mcp":
				settings := map[string]any{}
				if tc.config != "mcp" {
					settings["rex_bin"] = configBin
				}
				if tc.config != "valid" {
					settings["mcp_port"] = 2201
				}
				config, err := json.Marshal(settings)
				if err != nil {
					t.Fatal(err)
				}
				writeRexExecutableConfig(t, dir, string(config))
			case "invalid":
				writeRexExecutableConfig(t, dir, "{")
			case "empty":
				writeRexExecutableConfig(t, dir, "{}")
			}
			want := map[string]string{"env": envBin, "config": configBin, "path": pathBin}[tc.want]
			if got, err := rexExecutable(); err != nil || got != want {
				t.Fatalf("rexExecutable() = %q, %v, want %q", got, err, want)
			}
			if tc.config == "" {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("missing config directory should remain absent, stat returned %v", err)
				}
			}
		})
	}
}

func TestRexExecutableRejectsInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		field  string
	}{
		{name: "invalid JSON", config: `{"rex_bin":`},
		{name: "trailing JSON", config: `{} {}`},
		{name: "array", config: `[]`},
		{name: "null object", config: `null`},
		{name: "unknown field", config: `{"typo":true}`, field: "typo"},
		{name: "duplicate field", field: "duplicate field rex_bin"},
		{name: "null path", config: `{"rex_bin":null}`, field: "rex_bin"},
		{name: "numeric path", config: `{"rex_bin":42}`, field: "rex_bin"},
		{name: "empty path", config: `{"rex_bin":""}`, field: "rex_bin"},
		{name: "relative path", config: `{"rex_bin":"bin/rex"}`, field: "rex_bin"},
		{name: "invalid UTF-8", config: "{\"rex_bin\":\"\xff\"}", field: "UTF-8"},
		{name: "duplicate port", config: `{"mcp_port":2201,"mcp_port":2202}`, field: "duplicate field mcp_port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pathBin := rexExecutableFixture(t, true)
			config := tc.config
			if tc.name == "duplicate field" {
				path, err := json.Marshal(pathBin)
				if err != nil {
					t.Fatal(err)
				}
				config = `{"rex_bin":` + string(path) + `,"rex_bin":` + string(path) + `}`
			}
			writeRexExecutableConfig(t, dir, config)
			got, err := rexExecutable()
			if got != "" || err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "config.json")) ||
				(tc.field != "" && !strings.Contains(err.Error(), tc.field)) {
				t.Fatalf("rexExecutable() = %q, %v, want an error identifying the config", got, err)
			}
		})
	}
}

func TestRexExecutableReportsConfigReadFailure(t *testing.T) {
	dir, _ := rexExecutableFixture(t, true)
	path := filepath.Join(dir, "config.json")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := rexExecutable(); got != "" || err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("rexExecutable() = %q, %v, want a config read error", got, err)
	}
}

func rexExecutableFixture(t *testing.T, useXDG bool) (configDir, pathBin string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("AGENTA_REX_BIN", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	configDir = filepath.Join(home, ".config", "agenta")
	if useXDG {
		xdg := filepath.Join(root, "xdg")
		t.Setenv("XDG_CONFIG_HOME", xdg)
		configDir = filepath.Join(xdg, "agenta")
	}
	pathDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(pathDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	pathBin = filepath.Join(pathDir, "rex")
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
		t.Setenv("USERPROFILE", home)
		pathBin += ".exe"
	}
	if err := os.WriteFile(pathBin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	return configDir, pathBin
}

func writeRexExecutableConfig(t *testing.T, dir, contents string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
