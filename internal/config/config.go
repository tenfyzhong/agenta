// Package config reads Agenta's user configuration.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/paths"
)

const DefaultMCPPort = 2200

type Settings struct {
	RexBin  string
	MCPPort int
}

// Load reads config.json from the XDG configuration directory. A missing file
// leaves fields unset.
func Load() (Settings, error) {
	dir, err := paths.ConfigDir()
	if err != nil {
		return Settings{}, fmt.Errorf("locate the Agenta config directory: %w", err)
	}
	path := filepath.Join(dir, "config.json")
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
	if !utf8.Valid(data) {
		return Settings{}, errors.New("expected UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return Settings{}, err
	}
	if opening != json.Delim('{') {
		return Settings{}, errors.New("expected a JSON object")
	}
	var settings Settings
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return Settings{}, err
		}
		switch key {
		case "rex_bin":
			if settings.RexBin != "" {
				return Settings{}, errors.New("duplicate field rex_bin")
			}
			var path string
			if err := decoder.Decode(&path); err != nil {
				return Settings{}, fmt.Errorf("decode rex_bin: %w", err)
			}
			if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
				return Settings{}, errors.New("rex_bin must be a string containing an absolute path without NUL bytes")
			}
			settings.RexBin = path
		case "mcp_port":
			if settings.MCPPort != 0 {
				return Settings{}, errors.New("duplicate field mcp_port")
			}
			var port uint16
			if err := decoder.Decode(&port); err != nil {
				return Settings{}, fmt.Errorf("decode mcp_port: expected an integer from 1 to 65535: %w", err)
			}
			if port == 0 {
				return Settings{}, errors.New("mcp_port must be an integer from 1 to 65535")
			}
			settings.MCPPort = int(port)
		default:
			return Settings{}, fmt.Errorf("unknown field %q", key)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return Settings{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Settings{}, errors.New("expected exactly one JSON object")
	}
	return settings, nil
}
