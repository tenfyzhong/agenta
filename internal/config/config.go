// Package config reads Agenta's user configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
	"github.com/tenfyzhong/agenta/internal/paths"
)

const DefaultIdleTimeout = 30 * time.Minute

type Settings struct {
	RexBin           string
	IdleTimeout      time.Duration
	DisableDashboard bool
}

// Load reads config.toml from the XDG configuration directory. A missing file
// leaves fields unset.
func Load() (Settings, error) {
	dir, err := paths.ConfigDir()
	if err != nil {
		return Settings{}, fmt.Errorf("locate the Agenta config directory: %w", err)
	}
	path := filepath.Join(dir, catalogFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("read Agenta config %q: %w", path, err)
	}
	settings, err := decode(data)
	if err != nil {
		return Settings{}, fmt.Errorf("parse Agenta config %q: %w", path, err)
	}
	return settings, nil
}

func decode(data []byte) (Settings, error) {
	fields, err := parseFields(data)
	if err != nil {
		return Settings{}, err
	}
	return decodeSettings(fields)
}

func parseFields(data []byte) (map[string]any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("expected UTF-8")
	}
	// Preserve case-sensitive TOML keys and distinguish absent values from
	// explicit zeroes, which are invalid for both settings.
	var fields map[string]any
	if err := toml.Unmarshal(data, &fields); err != nil {
		var syntax *toml.DecodeError
		if errors.As(err, &syntax) {
			line, column := syntax.Position()
			return nil, fmt.Errorf("line %d, column %d: %w", line, column, err)
		}
		return nil, err
	}
	return fields, nil
}

func decodeSettings(fields map[string]any) (Settings, error) {
	var settings Settings
	for key, value := range fields {
		switch key {
		case "dashboard":
			enabled, ok := value.(bool)
			if !ok {
				return Settings{}, errors.New("dashboard must be a boolean")
			}
			settings.DisableDashboard = !enabled
		case "rex_bin":
			path, ok := value.(string)
			if !ok || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
				return Settings{}, errors.New("rex_bin must be a string containing an absolute path without NUL bytes")
			}
			settings.RexBin = path
		case "daemon":
			table, ok := value.(map[string]any)
			if !ok {
				return Settings{}, errors.New("daemon must be a table")
			}
			for k, v := range table {
				if k != "idle_timeout" {
					return Settings{}, fmt.Errorf("unknown field daemon.%s", k)
				}
				raw, _ := v.(string)
				timeout, err := time.ParseDuration(raw)
				if err != nil || timeout <= 0 {
					return Settings{}, errors.New("daemon.idle_timeout must be a positive duration such as 60s")
				}
				settings.IdleTimeout = timeout
			}
		case "workers", "roles":
			if _, ok := value.(map[string]any); !ok {
				return Settings{}, fmt.Errorf("%s must be a table", key)
			}
		default:
			return Settings{}, fmt.Errorf("unknown field %q", key)
		}
	}
	return settings, nil
}
