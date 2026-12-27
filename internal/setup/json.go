package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tailscale/hujson"
)

// objectField edits one path without decoding unrelated client settings as
// generic maps. Repeated keys on that path are ambiguous and cannot be patched.
func objectField(parent *hujson.Value, key string) (*hujson.Value, error) {
	obj, ok := parent.Value.(*hujson.Object)
	if !ok {
		return nil, errors.New("MCP configuration must contain JSON objects")
	}
	var result *hujson.Value
	for i := range obj.Members {
		m := &obj.Members[i]
		if m.Name.Value.(hujson.Literal).String() == key {
			if result != nil {
				return nil, fmt.Errorf("duplicate %q key", key)
			}
			result = &m.Value
		}
	}
	if result == nil {
		obj.Members = append(obj.Members, hujson.ObjectMember{
			Name: hujson.Value{Value: hujson.String(key)}, Value: hujson.Value{Value: &hujson.Object{}},
		})
		result = &obj.Members[len(obj.Members)-1].Value
	}
	if _, ok := result.Value.(*hujson.Object); !ok {
		return nil, fmt.Errorf("%s must be an object", key)
	}
	return result, nil
}

func patchJSON(name string, data []byte, c Credential) ([]byte, string, error) {
	if data == nil {
		data = []byte("{}")
	}
	// HuJSON can reuse the input buffer during formatting. Keep the original
	// untouched for the concurrent edit check before replacing the file.
	root, err := hujson.Parse(bytes.Clone(data))
	if err != nil || !utf8.Valid(data) || name != "opencode" && !root.IsStandard() {
		return nil, "", errors.New("invalid MCP client JSON")
	}
	path := []string{"mcpServers", "agenta"}
	headers := map[string]string{"Authorization": "Bearer " + c.Token}
	entry := map[string]any{"url": c.URL, "headers": headers}
	switch name {
	case "omp":
		// OMP expands environment defaults in HTTP headers. Managed sessions
		// must use their own identity, even when the parent entry is visible.
		headers["Authorization"] = "Bearer ${AGENTA_TOKEN:-" + c.Token + "}"
		entry["type"] = "http"
	case "claude":
		entry["type"] = "http"
	case "agy":
		delete(entry, "url")
		entry["serverUrl"] = c.URL
		entry["disabled"] = false
		headers["X-Agenta-Host"] = "antigravity"
	case "pi":
		entry["exposure"] = "direct"
	case "opencode":
		path = []string{"mcp", "servers", "agenta"}
		entry["type"] = "remote"
		entry["oauth"] = false
		entry["codemode"] = false
	default:
		return nil, "", errors.New("unknown JSON MCP client")
	}
	field := &root
	for _, key := range path {
		field, err = objectField(field, key)
		if err != nil {
			return nil, "", err
		}
	}
	var old struct {
		URL, ServerURL string
		Headers        map[string]string
	}
	current := field.Clone()
	current.Standardize()
	var previous string
	if json.Unmarshal(current.Pack(), &old) == nil {
		if name == "agy" {
			old.URL = old.ServerURL
		}
		bearer, ok := strings.CutPrefix(old.Headers["Authorization"], "Bearer ")
		if fallback, wrapped := strings.CutPrefix(bearer, "${AGENTA_TOKEN:-"); name == "omp" && wrapped {
			bearer, ok = strings.CutSuffix(fallback, "}")
		}
		if ok && localEndpoint(old.URL) && strings.HasPrefix(bearer, "client_") {
			previous = bearer
		}
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return nil, "", err
	}
	value, err := hujson.Parse(raw)
	if err != nil {
		return nil, "", err
	}
	field.Value = value.Value
	if !root.IsStandard() {
		root.Format()
		return bytes.ReplaceAll(root.Pack(), []byte("\t"), []byte("  ")), previous, nil
	}
	var out bytes.Buffer
	if err := json.Indent(&out, root.Pack(), "", "  "); err != nil {
		return nil, "", errors.New("failed to format MCP client JSON")
	}
	return append(bytes.TrimRight(out.Bytes(), " \n\t\r"), '\n'), previous, nil
}
