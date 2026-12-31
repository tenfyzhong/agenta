package setup

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tailscale/hujson"
	"github.com/tenfyzhong/agenta"
)

func planOpenCode(files map[string]fileEdit, path, skillPath, pkg, localPkg string, skill []byte) error {
	before, info, err := readConfig(skillPath)
	if err != nil {
		return err
	}
	if info != nil && !bytes.Contains(before, []byte("<!-- Managed by Agenta -->")) {
		return fmt.Errorf("refusing to replace unmanaged skill at %s", skillPath)
	}
	files[skillPath] = fileEdit{before: before, after: managedSkill(skill), info: info}
	before, info, err = readConfig(path)
	if err != nil {
		return err
	}
	after, err := patchOpenCodeCLI(before, pkg, localPkg, filepath.Join(filepath.Dir(path), "plugins", "agenta"))
	if err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	files[path] = fileEdit{before: before, after: after, info: info}
	return nil
}

func patchOpenCodeCLI(data []byte, pluginDir, localPkg, oldDir string) ([]byte, error) {
	install := pluginDir != ""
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
		ref, remote := strings.CutPrefix(record.Package, openCodePrefix)
		ref, subdir := strings.CutSuffix(ref, openCodeSuffix)
		switch {
		case remote && subdir && ref != "" && !strings.Contains(ref, "::"),
			record.Package == localPkg, record.Package == filepath.Join(localPkg, "opencode"), record.Package == oldDir:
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

const skillMarker = "\n<!-- Managed by Agenta -->\n"

func managedSkill(skill []byte) []byte {
	if bytes.Equal(skill, agenta.Skill) {
		return append(bytes.Clone(skill), skillMarker...)
	}
	return stampedSkill(skill)
}

// A remote branch may have a different skill from the uninstalling binary.
func stampedSkill(skill []byte) []byte {
	return fmt.Appendf(bytes.Clone(skill), "%s<!-- sha256:%x -->\n", skillMarker, sha256.Sum256(skill))
}

func ownedSkill(data []byte) bool {
	body, _, found := bytes.Cut(data, []byte(skillMarker))
	return found && (bytes.Equal(data, stampedSkill(body)) || bytes.Equal(data, managedSkill(agenta.Skill)))
}
