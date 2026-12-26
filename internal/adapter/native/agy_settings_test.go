package native

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWorkerSettingsOnlyAddsAgentaDenyRule(t *testing.T) {
	for _, tc := range []struct {
		name, existing, want string
	}{
		{"absent", "", `{"permissions":{"deny":["mcp(agenta/*)"]}}`},
		{"no permissions", `{"agentMode":"plan"}`, `{"permissions":{"deny":["mcp(agenta/*)"]}}`},
		{
			"preserve existing permissions",
			`{"agentMode":"plan","permissions":{"allow":["command(git)"],"deny":["command(rm)"],"ask":["mcp(*)"],"other":{"value":true}}}`,
			`{"permissions":{"allow":["command(git)"],"deny":["command(rm)","mcp(agenta/*)"],"ask":["mcp(*)"],"other":{"value":true}}}`,
		},
		{
			"existing deny rule",
			`{"permissions":{"deny":["command(rm)","mcp(agenta/*)"]}}`,
			`{"permissions":{"deny":["command(rm)","mcp(agenta/*)"]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userSettings := agyTestSettings(t, tc.existing)
			dataDir := t.TempDir()
			path, err := WorkerSettings(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if filepath.Dir(path) != dataDir {
				t.Fatalf("overlay path escaped the Agenta data directory: %q", path)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0600 {
				t.Fatalf("overlay permissions = %o, want 600", info.Mode().Perm())
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if json.Unmarshal(content, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("unexpected overlay: %s", content)
			}
			current, err := os.ReadFile(userSettings)
			if tc.existing == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("missing user settings should remain absent: %v", err)
				}
			} else if err != nil || !bytes.Equal(current, []byte(tc.existing)) {
				t.Fatal("user settings changed")
			}
		})
	}
}

func TestWorkerSettingsRejectsUnusablePermissions(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"malformed JSON", `{"permissions": "private-value"`},
		{"settings not an object", `["private-value"]`},
		{"null settings", `null`},
		{"permissions not an object", `{"permissions":"private-value"}`},
		{"null permissions", `{"permissions":null}`},
		{"deny not a list", `{"permissions":{"deny":"private-value"}}`},
		{"null deny list", `{"permissions":{"deny":null}}`},
		{"null deny rule", `{"permissions":{"deny":[null]}}`},
		{"invalid deny rule", `{"permissions":{"deny":[{"private-value": true}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agyTestSettings(t, tc.content)
			dataDir := t.TempDir()
			path, err := WorkerSettings(dataDir)
			if err == nil || path != "" || strings.Contains(err.Error(), "private-value") {
				t.Fatalf("want a redacted error and no overlay, got path=%q error=%v", path, err)
			}
			entries, err := os.ReadDir(dataDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unexpected files after invalid settings: %v (%v)", entries, err)
			}
		})
	}
}

func TestInstalledAgyAcceptsWorkerSettings(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") == "" {
		t.Skip("set AGENTA_TEST_NATIVE to exercise the installed Antigravity CLI")
	}
	binary, err := exec.LookPath("agy")
	if err != nil {
		t.Fatal(err)
	}
	agyTestSettings(t, `{"permissions":{"deny":["command(rm)"],"ask":["mcp(*)"]}}`)
	dataDir := t.TempDir()
	settings, err := WorkerSettings(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--settings", settings, "--version")
	cmd.Dir = dataDir
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Antigravity CLI version check with worker settings: %v\n%s", err, output)
	}
}

func agyTestSettings(t *testing.T, content string) string {
	t.Helper()
	userDir := t.TempDir()
	t.Setenv("HOME", userDir)
	filename := filepath.Join(userDir, ".gemini", "antigravity-cli", "settings.json")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filename
}
