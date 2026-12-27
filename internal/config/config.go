// Package config reads Agenta's user configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
	"github.com/tenfyzhong/agenta/internal/paths"
)

const DefaultMCPPort = 2200

type Settings struct {
	RexBin           string
	MCPPort          int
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

// MCPPort resolves the environment override, configured port and default in
// that order. An environment override of zero requests a temporary port.
func MCPPort() (int, error) {
	if value := os.Getenv("AGENTA_MCP_PORT"); value != "" {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil {
			return 0, errors.New("AGENTA_MCP_PORT must be a number from 0 to 65535")
		}
		return int(port), nil
	}
	settings, err := Load()
	if err != nil {
		return 0, err
	}
	if settings.MCPPort != 0 {
		return settings.MCPPort, nil
	}
	return DefaultMCPPort, nil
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
		case "mcp_port":
			port, ok := value.(int64)
			if !ok || port < 1 || port > 65535 {
				return Settings{}, errors.New("mcp_port must be an integer from 1 to 65535")
			}
			settings.MCPPort = int(port)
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
