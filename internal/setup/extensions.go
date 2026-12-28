package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/tailscale/hujson"
	"github.com/tenfyzhong/agenta"
)

func planOpenCode(files map[string]fileEdit, base, pkg string) error {
	skillPath := filepath.Join(base, skillFile)
	before, info, err := readConfig(skillPath)
	if err != nil {
		return err
	}
	if info != nil && !bytes.Contains(before, []byte("<!-- Managed by agenta setup -->")) {
		return fmt.Errorf("refusing to replace unmanaged skill at %s", skillPath)
	}
	files[skillPath] = fileEdit{before: before, after: managedSkill(), info: info}
	path := filepath.Join(base, "cli.json")
	before, info, err = readConfig(path)
	if err != nil {
		return err
	}
	after, err := patchOpenCodeCLI(before, pkg, filepath.Join(base, "plugins", "agenta"), true)
	if err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	files[path] = fileEdit{before: before, after: after, info: info}
	return nil
}

func patchOpenCodeCLI(data []byte, pluginDir, oldDir string, install bool) ([]byte, error) {
	if data == nil {
		data = []byte("{}")
	}
	root, err := hujson.Parse(bytes.Clone(data))
	if err != nil || !utf8.Valid(data) {
		return nil, errors.New("invalid OpenCode CLI JSON")
	}
	standardized := root.Clone()
	standardized.Standardize()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(standardized.Pack(), &doc); err != nil || doc == nil {
		return nil, errors.New("OpenCode CLI config must contain a JSON object")
	}
	var plugins []json.RawMessage
	if raw := doc["plugins"]; len(raw) > 0 && json.Unmarshal(raw, &plugins) != nil {
		return nil, errors.New("plugins must be an array in OpenCode CLI config")
	}
	entry := map[string]string{"package": pluginDir}
	op := map[string]any{"op": "add", "path": "/plugins/-", "value": entry}
	if plugins == nil {
		op["path"] = "/plugins"
		op["value"] = []map[string]string{entry}
	}
	found := false
	var duplicateOps []map[string]any
	for i, raw := range plugins {
		var record struct{ Package string }
		if json.Unmarshal(raw, &record) != nil {
			continue
		}
		path := "/plugins/" + strconv.Itoa(i)
		switch record.Package {
		case pluginDir, filepath.Join(pluginDir, "opencode"), oldDir:
			if install && record.Package == pluginDir && !found {
				found = true
				continue
			}
			if !install && record.Package == oldDir {
				continue
			}
			duplicateOps = append([]map[string]any{{"op": "remove", "path": path}}, duplicateOps...)
		}
	}
	if !found && install {
		duplicateOps = append(duplicateOps, op)
	}
	if len(duplicateOps) == 0 {
		return data, nil
	}
	body, err := json.Marshal(duplicateOps)
	if err != nil {
		return nil, err
	}
	if err = root.Patch(body); err != nil {
		return nil, err
	}
	root.Format()
	return root.Pack(), nil
}

func managedSkill() []byte {
	return append(bytes.Clone(agenta.Skill), []byte("\n<!-- Managed by agenta setup -->\n")...)
}
