package setup

import (
	"encoding/json"
	"fmt"
	"reflect"
)

const workerGroup = "agenta-worker"

// Antigravity can run a plugin hook for any session. Only forward events from
// managed workers, using the instance of the CLI that created the worker.
const workerCommand = `case "$AGENTA_TOKEN" in credential*) case "$AGENTA_BIN" in /*) if [ -x "$AGENTA_BIN" ]; then exec "$AGENTA_BIN" hook agy; fi ;; esac ;; esac; printf '{}\n'`

// oldAgyHooks removes only the exact hook group previously installed by
// Agenta. Keeping it would run every worker hook twice.
func oldAgyHooks(path string) (fileEdit, error) {
	before, info, err := readConfig(path)
	edit := fileEdit{before: before, info: info, after: before}
	if err != nil || info == nil {
		return edit, err
	}
	var groups map[string]json.RawMessage
	if json.Unmarshal(before, &groups) != nil || groups == nil {
		return edit, fmt.Errorf("expected a JSON object in %s", path)
	}
	raw, ok := groups[workerGroup]
	if !ok {
		return edit, nil
	}
	entry := []map[string]string{{"type": "command", "command": workerCommand}}
	expected := map[string][]map[string]string{"PreInvocation": entry, "Stop": entry}
	var actual map[string][]map[string]string
	if json.Unmarshal(raw, &actual) != nil || !reflect.DeepEqual(actual, expected) {
		return edit, fmt.Errorf("remove or rename the customized %s group in %s before installing Agenta", workerGroup, path)
	}
	delete(groups, workerGroup)
	edit.after = jsonAsset(groups)
	return edit, nil
}
