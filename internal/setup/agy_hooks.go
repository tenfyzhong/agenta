package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tailscale/hujson"
)

const agyOriginGroup = "agenta-origin"

func prepareAGYHooks(path string) (fileEdit, error) {
	var f fileEdit
	var err error
	f.before, f.info, err = readConfig(path)
	if err != nil {
		return f, err
	}
	executable, err := os.Executable()
	if err == nil {
		f.after, err = patchAGYHooks(f.before, executable)
	}
	return f, err
}

func patchAGYHooks(data []byte, executable string) ([]byte, error) {
	if !filepath.IsAbs(executable) || !utf8.ValidString(executable) || strings.ContainsFunc(executable, unicode.IsControl) {
		return nil, errors.New("the Agenta executable must have an absolute path without control characters")
	}
	if data == nil {
		data = []byte("{}")
	}
	root, err := hujson.Parse(bytes.Clone(data))
	if err != nil || !utf8.Valid(data) || !root.IsStandard() {
		return nil, errors.New("invalid Antigravity hooks JSON")
	}
	object, ok := root.Value.(*hujson.Object)
	if !ok {
		return nil, errors.New("Antigravity hooks must be a JSON object")
	}
	command := "exec '" + strings.ReplaceAll(executable, "'", `'\''`) + "' hook agy-origin"
	raw, err := json.Marshal(map[string]any{
		"PreToolUse": []any{map[string]any{
			"matcher": "^(call_mcp_tool|agenta|mcp_agenta_agenta)$",
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 3}},
		}},
	})
	if err != nil {
		return nil, err
	}

	found := false
	for _, member := range object.Members {
		if member.Name.Value.(hujson.Literal).String() != agyOriginGroup {
			continue
		}
		current := member.Value.Clone()
		current.Minimize()
		if found || !bytes.Equal(current.Pack(), raw) {
			return nil, errors.New("conflicting agenta-origin hook group")
		}
		found = true
	}
	if found {
		return data, nil
	}

	value, err := hujson.Parse(raw)
	if err != nil {
		return nil, err
	}
	object.Members = append(object.Members, hujson.ObjectMember{
		Name: hujson.Value{Value: hujson.String(agyOriginGroup)}, Value: value,
	})
	var out bytes.Buffer
	if err := json.Indent(&out, root.Pack(), "", "  "); err != nil {
		return nil, err
	}
	return append(bytes.TrimRight(out.Bytes(), " \n\t\r"), '\n'), nil
}
