package paths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"AGENTA_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, "")
	}
	return home
}

func checkPaths(t *testing.T, data, config string) {
	t.Helper()
	if got, err := DataDir(); err != nil || got != data {
		t.Fatalf("DataDir() = %q, %v, want %q", got, err, data)
	}
	if got, err := ConfigDir(); err != nil || got != config {
		t.Fatalf("ConfigDir() = %q, %v, want %q", got, err, config)
	}
}

func TestIndependentXDGBases(t *testing.T) {
	home := isolate(t)
	data, config := filepath.Join(home, ".local", "share", "agenta"), filepath.Join(home, ".config", "agenta")
	checkPaths(t, data, config)
	t.Setenv("XDG_DATA_HOME", "relative/data")
	t.Setenv("XDG_CONFIG_HOME", "relative/config")
	checkPaths(t, data, config)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "My Data"))
	data = filepath.Join(home, "My Data", "agenta")
	checkPaths(t, data, config)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "My Config"))
	config = filepath.Join(home, "My Config", "agenta")
	checkPaths(t, data, config)
	t.Setenv("AGENTA_HOME", filepath.Join(home, "custom"))
	checkPaths(t, filepath.Join(home, "custom"), config)
	t.Setenv("HOME", "")
	checkPaths(t, filepath.Join(home, "custom"), config)
	t.Setenv("AGENTA_HOME", "")
	checkPaths(t, data, config)
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("resolving paths wrote files: %v, %v", entries, err)
	}
}

func TestExistingBusKeepsItsLocationUntilExplicitlyOverridden(t *testing.T) {
	home := isolate(t)
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(base, "agenta")
	config := filepath.Join(home, ".config", "agenta")
	data := filepath.Join(home, ".local", "share", "agenta")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	checkPaths(t, data, config)
	seed := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bus.sqlite"), []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	seed(legacy)
	checkPaths(t, legacy, config)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	checkPaths(t, filepath.Join(home, "data", "agenta"), config)
	t.Setenv("XDG_DATA_HOME", "")
	seed(data)
	checkPaths(t, data, config)
	if b, err := os.ReadFile(filepath.Join(legacy, "bus.sqlite")); err != nil || string(b) != "existing" {
		t.Fatalf("unexpected change to legacy data: %q, %v", b, err)
	}
}

func TestMissingHomeDoesNotUseWorkingDirectory(t *testing.T) {
	t.Chdir(isolate(t))
	t.Setenv("HOME", "")
	if _, err := DataDir(); err == nil {
		t.Fatal("expected missing data directory error")
	}
	if _, err := ConfigDir(); err == nil {
		t.Fatal("expected missing config directory error")
	}
	t.Setenv("AGENTA_HOME", "local")
	got, err := DataDir()
	want, absErr := filepath.Abs("local")
	if err != nil || absErr != nil || got != want {
		t.Fatalf("explicit relative home = %q, %v, want %q", got, err, want)
	}
	if _, err := os.Stat(got); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("path lookup created a directory: %v", err)
	}
}
