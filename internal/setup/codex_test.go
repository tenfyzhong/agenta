package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

const (
	codexTestURL   = "http://127.0.0.1:2200/mcp"
	codexTestToken = "client_test_credential"
)

func TestPatchCodexPreservesOtherConfiguration(t *testing.T) {
	for _, example := range []struct {
		name, data, preserved string
	}{
		{"empty", "", ""},
		{"table", "# Root comment\nmodel = 'gpt-6'\n\n[mcp_servers.agenta] # Agenta setup\nurl = 'http://127.0.0.1:3333/mcp'\n\n# Keep this comment\n[mcp_servers.notes]\nurl  = 'https://example.com/mcp'\n", "# Keep this comment\n[mcp_servers.notes]\nurl  = 'https://example.com/mcp'\n"},
		{"nested", "[mcp_servers.'agenta'.http_headers]\nAuthorization = 'Bearer client_previous'\n\n[features] # Keep\nmemory = true", "[features] # Keep\nmemory = true"},
		{"root dotted", "mcp_servers.agenta.url = 'http://127.0.0.1:3333/mcp'\nmcp_servers.notes.url = 'https://example.com/mcp'", "mcp_servers.notes.url = 'https://example.com/mcp'"},
		{"scoped dotted", "[mcp_servers]\nagenta.url = 'http://127.0.0.1:3333/mcp'\nnotes.url = 'https://example.com/mcp'\n", "notes.url = 'https://example.com/mcp'\n"},
		{"inline entry", "[mcp_servers]\nagenta = { url = 'http://127.0.0.1:3333/mcp' }\n\"agenta.more\".url = 'https://example.com/mcp'\n", "\"agenta.more\".url = 'https://example.com/mcp'\n"},
		{"inline parent", "mcp_servers = { agenta = { url = 'http://127.0.0.1:3333/mcp' }, notes.url = 'https://example.com/mcp' }\n[features]\nmemory = true\n", "notes.url = 'https://example.com/mcp' }\n[features]\nmemory = true\n"},
		{"inline add", "mcp_servers = { notes.url = 'https://example.com/mcp' } # Other\n", " notes.url = 'https://example.com/mcp' } # Other\n"},
		{"inline empty", "mcp_servers = {}\n", ""},
		{"quoted", "[mcp_servers.\"\\u0061genta\"]\nurl = 'http://127.0.0.1:3333/mcp'\n[banner]\ntext = '''\n[mcp_servers.agenta]\n'''\n", "[banner]\ntext = '''\n[mcp_servers.agenta]\n'''\n"},
		{"line endings", "# Root\r\n[mcp_servers.agenta]\r\nurl = 'http://127.0.0.1:3333/mcp' # Keep this reason\r\n", "# Keep this reason\r\n"},
	} {
		t.Run(example.name, func(t *testing.T) {
			source := []byte(example.data)
			got, err := patchCodex(source, codexTestURL, codexTestToken)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(got, []byte(example.preserved)) {
				t.Fatal("unrelated formatting changed")
			}
			want := codexReplacedDocument(t, source)
			if doc := codexDocument(t, got); !reflect.DeepEqual(doc, want) {
				t.Fatal("unrelated settings or Agenta entry changed unexpectedly")
			}
			again, err := patchCodex(got, codexTestURL, codexTestToken)
			if err != nil || !bytes.Equal(again, got) {
				t.Fatalf("setup must be idempotent: %v", err)
			}
			token, err := codexToken(got)
			if err != nil || token != codexTestToken {
				t.Fatalf("configured bearer token was not recognized: %v", err)
			}
		})
	}
}

func codexReplacedDocument(t *testing.T, data []byte) map[string]any {
	t.Helper()
	doc := codexDocument(t, data)
	servers, ok := doc["mcp_servers"].(map[string]any)
	if !ok {
		servers = map[string]any{}
		doc["mcp_servers"] = servers
	}
	servers["agenta"] = map[string]any{
		"url":          codexTestURL,
		"http_headers": map[string]any{"Authorization": "Bearer " + codexTestToken},
	}
	return doc
}

func codexDocument(t *testing.T, data []byte) map[string]any {
	t.Helper()
	doc := map[string]any{}
	if err := toml.Unmarshal(data, &doc); err != nil {
		t.Fatal("invalid test TOML")
	}
	return doc
}

func TestPatchCodexRefusesInvalidOrAmbiguousSettings(t *testing.T) {
	for _, source := range []string{
		"mcp_servers = 'client_should_not_leak'",
		"[mcp_servers]\nagenta = 'client_should_not_leak'",
		"[[mcp_servers.agenta]]\nfoo = 'client_should_not_leak'",
		"mcp_servers = { agenta.foo = 'client_should_not_leak' }",
		"url = 'client_should_not_leak'\nurl = 'client_should_not_leak'",
		"bad = client_should_not_leak",
	} {
		got, err := patchCodex([]byte(source), codexTestURL, codexTestToken)
		if err == nil || got != nil || strings.Contains(err.Error(), "client_should_not_leak") {
			t.Fatal("unsafe configuration was accepted or disclosed")
		}
	}
}

func TestCodexTokenOnlyReadsAgentaCredentialsFromLoopback(t *testing.T) {
	for _, source := range []string{
		"",
		"[mcp_servers.agenta]\nurl = 'https://example.com/mcp'\nhttp_headers.Authorization = 'Bearer client_test_credential'\n",
		"[mcp_servers.agenta]\nurl = 'http://127.0.0.1:2200/mcp'\nhttp_headers.Authorization = 'Bearer third_party'\n",
		"[mcp_servers.agenta]\nurl = 'http://127.0.0.1:2200/mcp?other=1'\nhttp_headers.Authorization = 'Bearer client_test_credential'\n",
	} {
		token, err := codexToken([]byte(source))
		if err != nil || token != "" {
			t.Fatalf("unexpected credential detection: %v", err)
		}
	}
}

func TestInstalledCodexRecognizesSetup(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") != "1" {
		t.Skip("set AGENTA_TEST_NATIVE=1 to test the installed Codex CLI")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	config, err := patchCodex(nil, codexTestURL, codexTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bin, "mcp", "get", "agenta", "--json")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CODEX_HOME="+dir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Codex could not read the prepared config: %v", err)
	}
	var definition struct {
		Transport struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"transport"`
	}
	if err := json.Unmarshal(output, &definition); err != nil ||
		definition.Transport.Type != "streamable_http" || definition.Transport.URL != codexTestURL {
		t.Fatal("Codex did not load the configured endpoint")
	}
}
