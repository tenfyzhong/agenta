package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestLoadOnlyReadsTOML(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	dir := filepath.Join(root, "agenta")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := []byte(`{"rex_bin":"/old/rex"}`)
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
	data := "rex_bin = '/Applications/Rex Terminal/rex'\ndashboard = false\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	want := Settings{RexBin: "/Applications/Rex Terminal/rex", DisableDashboard: true}
	if got, err := Load(); err != nil || got != want {
		t.Fatalf("Load() = %+v, %v, want %+v", got, err, want)
	}
}

func TestDaemonTimeout(t *testing.T) {
	for _, bad := range []string{"daemon=1", "[daemon]\nidle_timeout=1", "[daemon]\nidle_timeout='0s'", "[daemon]\nidle_timeout='-10s'", "[daemon]\nidle_timeout='bad'", "[daemon]\nidle=5"} {
		if _, err := decode([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	s, err := decode([]byte("[daemon]\nidle_timeout='2m'"))
	if err != nil || s.IdleTimeout != 2*time.Minute {
		t.Fatalf("%v %v", s, err)
	}
}
