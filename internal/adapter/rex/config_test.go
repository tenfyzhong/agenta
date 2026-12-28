package rex

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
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
		{name: "Dashboard setting and Rex executable share the XDG config", useXDG: true, config: "combined", want: "config"},
		{name: "Dashboard setting alone falls back to PATH", useXDG: true, config: "dashboard", want: "path"},
		{name: "home config overrides PATH", config: "valid", want: "config"},
		{name: "missing config falls back to PATH", useXDG: true, want: "path"},
		{name: "empty file falls back to PATH", useXDG: true, config: "empty", want: "path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pathBin := rexExecutableFixture(t, tc.useXDG)
			envBin := filepath.Join(dir, "env Rex")
			configBin := filepath.Join(dir, "configured Rex")
			if tc.env {
				t.Setenv("AGENTA_REX_BIN", envBin)
			}
			switch tc.config {
			case "valid", "combined", "dashboard":
				settings := map[string]any{}
				if tc.config != "dashboard" {
					settings["rex_bin"] = configBin
				}
				if tc.config != "valid" {
					settings["dashboard"] = true
				}
				config, err := toml.Marshal(settings)
				if err != nil {
					t.Fatal(err)
				}
				writeRexExecutableConfig(t, dir, string(config))
			case "invalid":
				writeRexExecutableConfig(t, dir, "rex_bin =")
			case "empty":
				writeRexExecutableConfig(t, dir, "")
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
		{name: "invalid TOML", config: "rex_bin ="},
		{name: "trailing text", config: `rex_bin = "/bin/rex" extra`},
		{name: "unknown table", config: "[other]\nrex_bin = '/bin/rex'", field: "other"},
		{name: "unknown field", config: "typo = true", field: "typo"},
		{name: "incorrect case", config: "REX_BIN = '/bin/rex'", field: "REX_BIN"},
		{name: "duplicate field", config: "rex_bin = '/first'\nrex_bin = '/second'", field: "rex_bin"},
		{name: "NUL in path", config: `rex_bin = "/bin/\u0000rex"`, field: "rex_bin"},
		{name: "numeric path", config: "rex_bin = 42", field: "rex_bin"},
		{name: "empty path", config: "rex_bin = ''", field: "rex_bin"},
		{name: "relative path", config: "rex_bin = 'bin/rex'", field: "rex_bin"},
		{name: "invalid UTF-8", config: "rex_bin = '\xff'", field: "UTF-8"},
		{name: "duplicate dashboard setting", config: "dashboard = true\ndashboard = false", field: "dashboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := rexExecutableFixture(t, true)
			writeRexExecutableConfig(t, dir, tc.config)
			got, err := rexExecutable()
			if got != "" || err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "config.toml")) ||
				(tc.field != "" && !strings.Contains(err.Error(), tc.field)) {
				t.Fatalf("rexExecutable() = %q, %v, want an error identifying the config", got, err)
			}
		})
	}
}

func TestRexExecutableReportsConfigReadFailure(t *testing.T) {
	dir, _ := rexExecutableFixture(t, true)
	path := filepath.Join(dir, "config.toml")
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
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
