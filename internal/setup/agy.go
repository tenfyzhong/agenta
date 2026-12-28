package setup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
)

const workerGroup = "agenta-worker"

// Antigravity reads hooks globally, including for unrelated sessions.
const workerCommand = `case "$AGENTA_TOKEN" in credential*) case "$AGENTA_BIN" in /*) if [ -x "$AGENTA_BIN" ]; then exec "$AGENTA_BIN" hook agy; fi ;; esac ;; esac; printf '{}\n'`

func workerHooks(path string, remove bool) (fileEdit, error) {
	before, info, err := readConfig(path)
	edit := fileEdit{before: before, info: info}
	if err != nil {
		return edit, err
	}
	groups := map[string]json.RawMessage{}
	if info != nil && (json.Unmarshal(before, &groups) != nil || groups == nil) {
		return edit, errors.New("expected a JSON object in " + path)
	}
	entry := []map[string]string{{"type": "command", "command": workerCommand}}
	managed := map[string]any{"PreInvocation": entry, "Stop": entry}
	encoded, err := json.Marshal(managed)
	if err != nil {
		return edit, err
	}
	if raw, ok := groups[workerGroup]; ok {
		var actual, expected any
		if json.Unmarshal(raw, &actual) != nil || json.Unmarshal(encoded, &expected) != nil || !reflect.DeepEqual(actual, expected) {
			return edit, errors.New("refusing to replace customized agenta-worker hooks in " + path)
		}
		if !remove {
			edit.after = before
			return edit, nil
		}
		delete(groups, workerGroup)
	} else if remove {
		edit.after = before
		return edit, nil
	} else {
		groups[workerGroup] = encoded
	}
	edit.after, err = json.MarshalIndent(groups, "", "  ")
	edit.after = append(edit.after, '\n')
	return edit, err
}

// RemoveWorkerHooks keeps other groups and MCP settings intact.
func RemoveWorkerHooks(dry bool) (Result, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Result{}, err
	}
	path := filepath.Join(filepath.Dir(clientPath(home, "agy")), "hooks.json")
	edit, err := workerHooks(path, true)
	if err != nil {
		return Result{}, err
	}
	result := Result{Name: "agy", HookPath: path, Path: path}
	if !dry && string(edit.before) != string(edit.after) {
		if err := edit.save(path); err != nil {
			return Result{}, err
		}
		result.Changed = true
	}
	return result, nil
}
