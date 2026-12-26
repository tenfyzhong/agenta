package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	agyMCPDenyRule = "mcp(agenta/*)"
	maxAgySettings = 2 << 20
)

// WorkerSettings creates an Antigravity CLI settings overlay for one launch.
// The caller must remove it after the worker exits.
func WorkerSettings(home string) (string, error) {
	permissions, err := agyPermissions()
	if err != nil {
		return "", err
	}
	var deny []*string
	hasRule := false
	if raw, exists := permissions["deny"]; exists {
		invalidDeny := errors.New("permissions.deny must be an array of strings in Antigravity settings")
		if json.Unmarshal(raw, &deny) != nil || deny == nil {
			return "", invalidDeny
		}
		for _, rule := range deny {
			if rule == nil {
				return "", invalidDeny
			}
			if *rule == agyMCPDenyRule {
				hasRule = true
			}
		}
	}
	if !hasRule {
		rule := agyMCPDenyRule
		deny = append(deny, &rule)
		b, err := json.Marshal(deny)
		if err != nil {
			return "", errors.New("encode Antigravity deny rules")
		}
		permissions["deny"] = b
	}
	file, err := os.CreateTemp(home, ".agy-settings-*.json")
	if err != nil {
		return "", fmt.Errorf("create Antigravity worker settings: %w", err)
	}
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	encodeErr := enc.Encode(map[string]map[string]json.RawMessage{"permissions": permissions})
	if err := errors.Join(encodeErr, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", fmt.Errorf("write Antigravity worker settings: %w", err)
	}
	return file.Name(), nil
}

func agyPermissions() (map[string]json.RawMessage, error) {
	dir, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(dir) {
		return nil, errors.New("resolve Antigravity CLI user settings directory")
	}
	path := filepath.Join(dir, ".gemini", "antigravity-cli", "settings.json")
	permissions := make(map[string]json.RawMessage)
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return permissions, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open Antigravity CLI settings: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat Antigravity CLI settings: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxAgySettings {
		return nil, errors.New("expected a regular Antigravity CLI settings file up to 2 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAgySettings+1))
	if err != nil {
		return nil, fmt.Errorf("read Antigravity CLI settings: %w", err)
	}
	if len(data) > maxAgySettings {
		return nil, errors.New("the Antigravity CLI settings exceed 2 MiB")
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(data, &settings) != nil || settings == nil {
		return nil, errors.New("expected a JSON object for Antigravity CLI settings")
	}
	if raw, exists := settings["permissions"]; exists {
		if json.Unmarshal(raw, &permissions) != nil || permissions == nil {
			return nil, errors.New("expected a JSON object for Antigravity CLI permissions")
		}
	}
	return permissions, nil
}
