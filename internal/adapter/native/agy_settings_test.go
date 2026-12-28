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

func TestWorkerSettingsAddsAgentaDenyRuleAndTrustedWorkspace(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "worktree")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	wantTrusted := []string{workspace}
	if resolved != workspace {
		wantTrusted = append(wantTrusted, resolved)
	}
	trustedJSON := func(paths ...string) string {
		b, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct {
		name, existing, want string
	}{
		{"absent", "", `{"permissions":{"deny":["mcp(agenta/*)"]},"trustedWorkspaces":` + trustedJSON(wantTrusted...) + `}`},
		{"no permissions", `{"agentMode":"plan"}`, `{"permissions":{"deny":["mcp(agenta/*)"]},"trustedWorkspaces":` + trustedJSON(wantTrusted...) + `}`},
		{
			"preserve existing permissions and trusted workspaces",
			`{"agentMode":"plan","permissions":{"allow":["command(git)"],"deny":["command(rm)"],"ask":["mcp(*)"],"other":{"value":true}},"trustedWorkspaces":["/existing/repo"]}`,
			`{"permissions":{"allow":["command(git)"],"deny":["command(rm)","mcp(agenta/*)"],"ask":["mcp(*)"],"other":{"value":true}},"trustedWorkspaces":` + trustedJSON(append([]string{"/existing/repo"}, wantTrusted...)...) + `}`,
		},
		{
			"existing deny rule and trusted workspace",
			`{"permissions":{"deny":["command(rm)","mcp(agenta/*)"]},"trustedWorkspaces":` + trustedJSON(wantTrusted...) + `}`,
			`{"permissions":{"deny":["command(rm)","mcp(agenta/*)"]},"trustedWorkspaces":` + trustedJSON(wantTrusted...) + `}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userSettings := agyTestSettings(t, tc.existing)
			dataDir := t.TempDir()
			path, err := WorkerSettings(dataDir, workspace)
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
				t.Fatalf("unexpected overlay:\ngot:  %s\nwant: %s", content, tc.want)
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

func TestWorkerSettingsRejectsUnusableSettingsAndWorkspace(t *testing.T) {
	workspace := t.TempDir()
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
		{"trustedWorkspaces not a list", `{"trustedWorkspaces":"private-value"}`},
		{"null trustedWorkspaces", `{"trustedWorkspaces":null}`},
		{"null trusted workspace entry", `{"trustedWorkspaces":[null]}`},
		{"invalid trusted workspace entry", `{"trustedWorkspaces":[{"private-value": true}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agyTestSettings(t, tc.content)
			dataDir := t.TempDir()
			path, err := WorkerSettings(dataDir, workspace)
			if err == nil || path != "" || strings.Contains(err.Error(), "private-value") {
				t.Fatalf("want a redacted error and no overlay, got path=%q error=%v", path, err)
			}
			entries, err := os.ReadDir(dataDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unexpected files after invalid settings: %v (%v)", entries, err)
			}
		})
	}
	for _, bad := range []string{"", "relative/path", "/bad\npath"} {
		t.Run("workspace/"+bad, func(t *testing.T) {
			agyTestSettings(t, "")
			dataDir := t.TempDir()
			if path, err := WorkerSettings(dataDir, bad); err == nil || path != "" {
				t.Fatalf("accepted invalid workspace %q: path=%q err=%v", bad, path, err)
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
	agyTestSettings(t, `{"permissions":{"deny":["command(rm)"],"ask":["mcp(*)"]},"trustedWorkspaces":["/existing/repo"]}`)
	dataDir := t.TempDir()
	settings, err := WorkerSettings(dataDir, dataDir)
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
