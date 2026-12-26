package setup

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

func codexToken(data []byte) (string, error) {
	agent, err := readCodexAgenta(data)
	if err != nil {
		return "", err
	}
	address, _ := agent["url"].(string)
	if !localEndpoint(address) {
		return "", nil
	}
	headers, _ := agent["http_headers"].(map[string]any)
	var token string
	for key, value := range headers {
		if strings.EqualFold(key, "Authorization") {
			header, _ := value.(string)
			if bearer, ok := strings.CutPrefix(header, "Bearer client_"); ok && bearer != "" {
				if token != "" {
					return "", errors.New("multiple Codex Agenta authorization headers")
				}
				token = "client_" + bearer
			}
		}
	}
	return token, nil
}

func readCodexAgenta(data []byte) (map[string]any, error) {
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		// The parser error can include the credential on the invalid line.
		return nil, errors.New("invalid Codex TOML")
	}
	rawServers, exists := doc["mcp_servers"]
	if !exists {
		return nil, nil
	}
	servers, ok := rawServers.(map[string]any)
	if !ok {
		return nil, errors.New("mcp_servers must be a table in Codex settings")
	}
	rawAgent, exists := servers["agenta"]
	if !exists {
		return nil, nil
	}
	entry, ok := rawAgent.(map[string]any)
	if !ok {
		return nil, errors.New("mcp_servers.agenta must be a table in Codex settings")
	}
	return entry, nil
}

func localEndpoint(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		return false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0 && address == "http://"+u.Host+"/mcp"
}

// patchCodex replaces the reserved Agenta server entry. It copies the original
// bytes for other entries so handwritten TOML formatting and comments survive.
func patchCodex(data []byte, address, token string) ([]byte, error) {
	if _, err := readCodexAgenta(data); err != nil {
		return nil, err
	}
	lines := fmt.Sprintf("url = %s\nhttp_headers = { Authorization = %s }", strconv.Quote(address), strconv.Quote("Bearer "+token))
	var parser unstable.Parser
	parser.Reset(data)
	var table []string
	var output bytes.Buffer
	cursor := 0
	for parser.NextExpression() {
		node := parser.Expression()
		keys, first, last := codexKeys(node)
		switch node.Kind {
		case unstable.Table, unstable.ArrayTable:
			table = keys
			if isCodexAgenta(table) {
				closed := bytes.IndexByte(data[last:], ']')
				if closed < 0 {
					return nil, errors.New("invalid Codex table header")
				}
				start, end := codexLineSpan(data, first, last+closed+1)
				output.Write(data[cursor:start])
				cursor = end
			}
		case unstable.KeyValue:
			path := append(append([]string(nil), table...), keys...)
			if len(path) == 1 && path[0] == "mcp_servers" {
				// An inline table owns its keys and cannot be extended by a
				// separate [mcp_servers.agenta] declaration.
				entry := fmt.Sprintf("{ url = %s, http_headers = { Authorization = %s } }", strconv.Quote(address), strconv.Quote("Bearer "+token))
				return patchInlineCodex(data, node.Value(), entry)
			}
			if isCodexAgenta(path) {
				start, end := codexLineSpan(data, first, int(node.Raw.Offset+node.Raw.Length))
				output.Write(data[cursor:start])
				cursor = end
			}
		}
	}
	if parser.Error() != nil {
		return nil, errors.New("invalid Codex TOML")
	}
	output.Write(data[cursor:])
	newline := "\n"
	if first := bytes.IndexByte(data, '\n'); first > 0 && data[first-1] == '\r' {
		newline = "\r\n"
	}
	if b := output.Bytes(); len(b) > 0 && b[len(b)-1] != '\n' {
		output.WriteString(newline)
	}
	output.WriteString("[mcp_servers.agenta]" + newline + strings.ReplaceAll(lines, "\n", newline) + newline)
	return output.Bytes(), nil
}

func codexKeys(node *unstable.Node) ([]string, int, int) {
	var keys []string
	first, last := 0, 0
	for iter := node.Key(); iter.Next(); {
		key := iter.Node()
		if len(keys) == 0 {
			first = int(key.Raw.Offset)
		}
		keys = append(keys, string(key.Data))
		last = int(key.Raw.Offset + key.Raw.Length)
	}
	return keys, first, last
}

func isCodexAgenta(path []string) bool {
	return len(path) >= 2 && path[0] == "mcp_servers" && path[1] == "agenta"
}

// codexLineSpan deletes a complete declaration, leaving a trailing comment
// as a standalone line when present.
func codexLineSpan(data []byte, first, end int) (int, int) {
	start := bytes.LastIndexByte(data[:first], '\n') + 1
	next := bytes.IndexByte(data[end:], '\n')
	if next < 0 {
		next = len(data) - end
	} else {
		next++
	}
	if comment := bytes.IndexByte(data[end:end+next], '#'); comment >= 0 {
		return start, end + comment
	}
	return start, end + next
}

func patchInlineCodex(data []byte, table *unstable.Node, inlineEntry string) ([]byte, error) {
	if table.Kind != unstable.InlineTable {
		return nil, errors.New("mcp_servers must be a table in Codex settings")
	}
	hasEntries := false
	for iter := table.Children(); iter.Next(); {
		item := iter.Node()
		if item.Kind != unstable.KeyValue {
			continue
		}
		hasEntries = true
		keys, _, _ := codexKeys(item)
		if keys[0] == "agenta" {
			if len(keys) != 1 {
				return nil, errors.New("an inline Codex mcp_servers table must use a single agenta member")
			}
			return replaceCodexSpan(data, int(item.Raw.Offset), int(item.Raw.Offset+item.Raw.Length), "agenta = "+inlineEntry), nil
		}
	}
	at := int(table.Raw.Offset) + 1
	entry := " agenta = " + inlineEntry
	if hasEntries {
		entry += ","
	}
	return replaceCodexSpan(data, at, at, entry), nil
}

func replaceCodexSpan(data []byte, start, end int, replacement string) []byte {
	var output bytes.Buffer
	output.Write(data[:start])
	output.WriteString(replacement)
	output.Write(data[end:])
	return output.Bytes()
}
