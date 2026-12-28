// Package paths resolves Agenta directories without creating them.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PluginPackage is relative to the local marketplace root.
const PluginPackage = "plugins/agenta"

// ConfigDir returns the user configuration directory on both macOS and Linux.
func ConfigDir() (string, error) {
	return xdgDir("XDG_CONFIG_HOME", ".config")
}

func xdgDir(key, fallback string) (string, error) {
	base := os.Getenv(key)
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", fmt.Errorf("set %s or HOME to an absolute path", key)
		}
		base = filepath.Join(home, fallback)
	}
	return filepath.Join(base, "agenta"), nil
}

// DataDir keeps AGENTA_HOME as an exact directory override. XDG variables
// specify parent directories, so the application name is appended to them.
func DataDir() (string, error) {
	if home := os.Getenv("AGENTA_HOME"); home != "" {
		return filepath.Abs(home)
	}
	dir, err := xdgDir("XDG_DATA_HOME", filepath.Join(".local", "share"))
	if err != nil || filepath.IsAbs(os.Getenv("XDG_DATA_HOME")) {
		return dir, err
	}

	// Keep an existing bus reachable without moving an open database, worker
	// tickets or sockets. A database at the new location always wins.
	if exists, err := hasDatabase(dir); err != nil || exists {
		return dir, err
	}
	base, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(base) {
		return dir, nil
	}
	legacy := filepath.Join(base, "agenta")
	if exists, err := hasDatabase(legacy); err != nil || exists {
		return legacy, err
	}
	return dir, nil
}

func hasDatabase(dir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, "bus.sqlite"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
