package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	agyMCPDenyRule = "mcp(agenta/*)"
	maxAgySettings = 2 << 20
)

func trustedWorkspacePaths(workspace string) ([]string, error) {
	if !filepath.IsAbs(workspace) || !utf8.ValidString(workspace) || strings.ContainsFunc(workspace, unicode.IsControl) {
		return nil, errors.New("worker workspace must be an absolute path without control characters")
	}
	clean := filepath.Clean(workspace)
	paths := []string{clean}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		resolved = filepath.Clean(resolved)
		if resolved != clean {
			paths = append(paths, resolved)
		}
	}
	return paths, nil
}

// WorkerSettings creates an Antigravity CLI settings overlay for one launch.
// It preserves existing permissions and trustedWorkspaces, denies the desktop
// Agenta MCP tool so the worker uses its own identity, and trusts workspace
// for this session without mutating the user's settings file.
// The caller must remove it after the worker exits.
func WorkerSettings(home, workspace string) (string, error) {
	trustPaths, err := trustedWorkspacePaths(workspace)
	if err != nil {
		return "", err
	}
	permissions, trusted, err := agyUserSettings()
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
	for _, p := range trustPaths {
		if !slices.Contains(trusted, p) {
			trusted = append(trusted, p)
		}
	}
	file, err := os.CreateTemp(home, ".agy-settings-*.json")
	if err != nil {
		return "", fmt.Errorf("create Antigravity worker settings: %w", err)
	}
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	encodeErr := enc.Encode(map[string]any{
		"permissions":       permissions,
		"trustedWorkspaces": trusted,
	})
	if err := errors.Join(encodeErr, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", fmt.Errorf("write Antigravity worker settings: %w", err)
	}
	return file.Name(), nil
}

func agyUserSettings() (map[string]json.RawMessage, []string, error) {
	dir, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(dir) {
		return nil, nil, errors.New("resolve Antigravity CLI user settings directory")
	}
	path := filepath.Join(dir, ".gemini", "antigravity-cli", "settings.json")
	permissions := make(map[string]json.RawMessage)
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return permissions, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open Antigravity CLI settings: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat Antigravity CLI settings: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxAgySettings {
		return nil, nil, errors.New("expected a regular Antigravity CLI settings file up to 2 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAgySettings+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read Antigravity CLI settings: %w", err)
	}
	if len(data) > maxAgySettings {
		return nil, nil, errors.New("the Antigravity CLI settings exceed 2 MiB")
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(data, &settings) != nil || settings == nil {
		return nil, nil, errors.New("expected a JSON object for Antigravity CLI settings")
	}
	if raw, exists := settings["permissions"]; exists {
		if json.Unmarshal(raw, &permissions) != nil || permissions == nil {
			return nil, nil, errors.New("expected a JSON object for Antigravity CLI permissions")
		}
	}
	var trusted []string
	if raw, exists := settings["trustedWorkspaces"]; exists {
		invalidTrusted := errors.New("trustedWorkspaces must be an array of strings in Antigravity settings")
		var items []*string
		if json.Unmarshal(raw, &items) != nil || items == nil {
			return nil, nil, invalidTrusted
		}
		trusted = make([]string, 0, len(items))
		for _, item := range items {
			if item == nil {
				return nil, nil, invalidTrusted
			}
			trusted = append(trusted, *item)
		}
	}
	return permissions, trusted, nil
}
