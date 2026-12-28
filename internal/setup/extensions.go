package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/tailscale/hujson"
	"github.com/tenfyzhong/agenta/internal/adapter/extensions"
)

type extensionPlan struct {
	dir     string
	files   map[string]fileEdit
	cliPath string
	cliEdit fileEdit
}

func prepareExtension(name, mcpPath string) (*extensionPlan, error) {
	assets, err := extensions.RootFiles(name)
	if err != nil {
		return nil, err
	}
	if len(assets) == 0 {
		return nil, nil
	}
	base := filepath.Dir(mcpPath)
	plan := &extensionPlan{files: make(map[string]fileEdit, len(assets))}
	switch name {
	case "pi", "omp":
		plan.dir = filepath.Join(base, "extensions", "agenta")
	case "opencode":
		plan.dir = filepath.Join(base, "plugins", "agenta")
		plan.cliPath = filepath.Join(base, "cli.json")
	default:
		return nil, nil
	}
	for _, rel := range slices.Sorted(maps.Keys(assets)) {
		path := filepath.Join(plan.dir, rel)
		before, info, err := readConfig(path)
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", path, err)
		}
		plan.files[path] = fileEdit{before: before, after: assets[rel], info: info}
	}
	if plan.cliPath != "" {
		before, info, err := readConfig(plan.cliPath)
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", plan.cliPath, err)
		}
		after, err := patchOpenCodeCLI(before, plan.dir)
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", plan.cliPath, err)
		}
		plan.cliEdit = fileEdit{before: before, after: after, info: info}
	}
	return plan, nil
}

func (p *extensionPlan) changed() bool {
	if p == nil {
		return false
	}
	for _, edit := range p.files {
		if edit.changed() {
			return true
		}
	}
	return p.cliPath != "" && p.cliEdit.changed()
}

func (p *extensionPlan) save() error {
	if p == nil {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(p.files)) {
		edit := p.files[path]
		if edit.changed() {
			if err := edit.save(path); err != nil {
				return err
			}
		}
	}
	if p.cliPath != "" && p.cliEdit.changed() {
		if err := p.cliEdit.save(p.cliPath); err != nil {
			return err
		}
	}
	return nil
}

func patchOpenCodeCLI(data []byte, pluginDir string) ([]byte, error) {
	if data == nil {
		data = []byte("{}")
	}
	root, err := hujson.Parse(bytes.Clone(data))
	if err != nil || !utf8.Valid(data) {
		return nil, errors.New("invalid OpenCode CLI JSON")
	}
	standardized := root.Clone()
	standardized.Standardize()
	var doc map[string]any
	if err := json.Unmarshal(standardized.Pack(), &doc); err != nil || doc == nil {
		return nil, errors.New("OpenCode CLI config must contain a JSON object")
	}
	var plugins []any
	if raw, exists := doc["plugins"]; exists && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return nil, errors.New("plugins must be an array in OpenCode CLI config")
		}
		plugins = list
	}
	for _, entry := range plugins {
		if obj, ok := entry.(map[string]any); ok {
			if pkg, _ := obj["package"].(string); pkg == pluginDir {
				return data, nil
			}
		}
	}
	plugins = append(plugins, map[string]any{"package": pluginDir})
	doc["plugins"] = plugins
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
