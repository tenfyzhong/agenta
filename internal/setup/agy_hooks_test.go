package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSetupAntigravityOriginHook(t *testing.T) {
	home := setupHome(t)
	hooks := filepath.Join(home, ".gemini/config/hooks.json")
	const existing = `{"agenta":{"Stop":[{"type":"command","command":"worker lifecycle"}]},"another":{"PreToolUse":[{"matcher":"grep","hooks":[{"type":"command","command":"user hook"}]}]},"version":9007199254740993}`
	writeConfig(t, hooks, existing)
	checkReport := func(report []Result, changed bool) {
		t.Helper()
		if len(report) != 1 || report[0].Name != "agy" || report[0].Changed != changed {
			t.Fatalf("unexpected report: %+v", report)
		}
		data, err := json.Marshal(report[0])
		if err != nil || !bytes.Contains(data, []byte(`"hook_path":`)) || !bytes.Contains(data, []byte(hooks)) {
			t.Fatalf("missing hooks path in report: %s, %v", data, err)
		}
	}
	dry, err := Configure([]string{"antigravity"}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkReport(dry, false)
	if data, err := os.ReadFile(hooks); err != nil || string(data) != existing {
		t.Fatalf("dry-run changed existing hooks: %v", err)
	}
	if _, err := os.Stat(dry[0].Path); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote the MCP config: %v", err)
	}
	issued := 0
	configure := func(names []string, changed bool) {
		t.Helper()
		report, err := Configure(names, false, func(previous string) (Credential, error) {
			issued++
			return issue(previous)
		})
		if err != nil {
			t.Fatal(err)
		}
		checkReport(report, changed)
	}
	configure([]string{"agy"}, true)
	data, err := os.ReadFile(hooks)
	if err != nil {
		t.Fatal(err)
	}
	var content map[string]json.RawMessage
	if err := json.Unmarshal(data, &content); err != nil {
		t.Fatal(err)
	}
	var original map[string]json.RawMessage
	if err := json.Unmarshal([]byte(existing), &original); err != nil {
		t.Fatal(err)
	}
	for key, old := range original {
		var got bytes.Buffer
		if err := json.Compact(&got, content[key]); err != nil || !bytes.Equal(got.Bytes(), old) {
			t.Errorf("changed existing hooks field %s", key)
		}
	}
	var origin struct {
		PreToolUse []struct {
			Matcher string
			Hooks   []struct {
				Type, Command string
				Timeout       int
			}
		}
	}
	if err := json.Unmarshal(content["agenta-origin"], &origin); err != nil {
		t.Fatal(err)
	}
	if len(origin.PreToolUse) != 1 || len(origin.PreToolUse[0].Hooks) != 1 {
		t.Fatal("expected one hook in the origin group")
	}
	rule := origin.PreToolUse[0]
	for name, want := range map[string]bool{"call_mcp_tool": true, "agenta": true, "mcp_agenta_agenta": true, "grep": false, "mcp_other_agenta": false, "agenta_extra": false} {
		if got, err := regexp.MatchString(rule.Matcher, name); err != nil || got != want {
			t.Errorf("matcher check for %q = %v, %v", name, got, err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hook := rule.Hooks[0]
	wantCommand := "exec '" + strings.ReplaceAll(executable, "'", `'\''`) + "' hook agy-origin"
	if hook.Type != "command" || hook.Timeout != 3 || hook.Command != wantCommand {
		t.Errorf("unexpected hook: %+v", hook)
	}
	if info, err := os.Stat(hooks); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("expected a private hooks file")
	}
	if !bytes.Contains(data, []byte("\n  \"agenta-origin\":")) || bytes.Contains(data, []byte("client_test")) {
		t.Fatal("expected two-space hook JSON without a client credential")
	}
	mcp, err := os.ReadFile(dry[0].Path)
	if err != nil || !bytes.Contains(mcp, []byte(`"X-Agenta-Host": "antigravity"`)) {
		t.Fatalf("missing Antigravity host header: %v", err)
	}
	mcpInfo, err := os.Stat(dry[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	configure(nil, false)
	if err := os.Chmod(hooks, 0644); err != nil {
		t.Fatal(err)
	}
	configure(nil, true)
	if info, err := os.Stat(dry[0].Path); err != nil || !os.SameFile(info, mcpInfo) {
		t.Fatal("rewrote the MCP config for a hooks-only change")
	}
	if issued != 3 {
		t.Fatalf("issued %d credentials for three setups", issued)
	}
}

func TestAntigravityOriginHookQuotesExecutable(t *testing.T) {
	executable := filepath.Join(t.TempDir(), `agent's $(echo unexpected)\hook`)
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := patchAGYHooks(nil, executable)
	if err != nil {
		t.Fatal(err)
	}
	var groups map[string]struct {
		PreToolUse []struct {
			Hooks []struct{ Command string }
		}
	}
	if err := json.Unmarshal(data, &groups); err != nil {
		t.Fatal(err)
	}
	rules := groups["agenta-origin"].PreToolUse
	if len(rules) != 1 || len(rules[0].Hooks) != 1 {
		t.Fatal("missing origin hook")
	}
	output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", rules[0].Hooks[0].Command).CombinedOutput()
	if err != nil || string(output) != "hook\nagy-origin\n" {
		t.Fatalf("hook received incorrect arguments: %q, %v", output, err)
	}
}

func TestSetupRejectsUnsafeAntigravityOriginHooks(t *testing.T) {
	for _, bad := range []string{
		`[]`, `{"agenta-origin":{"Stop":[]}}`, `{"agenta-origin":{},"agenta-origin":{}}`, "symlink",
	} {
		t.Run(bad, func(t *testing.T) {
			home := setupHome(t)
			hooks := filepath.Join(home, ".gemini/config/hooks.json")
			expected := bad
			if bad == "symlink" {
				expected = "{}"
				writeConfig(t, hooks+".target", expected)
				if err := os.Symlink(hooks+".target", hooks); err != nil {
					t.Fatal(err)
				}
			} else {
				writeConfig(t, hooks, bad)
			}
			_, err := Configure([]string{"agy"}, false, func(string) (Credential, error) {
				t.Fatal("issued a credential for a conflicting hooks file")
				return Credential{}, nil
			})
			if err == nil {
				t.Fatal("accepted a conflicting hooks file")
			}
			if data, err := os.ReadFile(hooks); err != nil || string(data) != expected {
				t.Fatalf("changed an unsafe hooks file: %v", err)
			}
		})
	}
}

func TestSetupPreservesConcurrentAntigravityHookEdit(t *testing.T) {
	hooks := filepath.Join(setupHome(t), ".gemini/config/hooks.json")
	writeConfig(t, hooks, "{}")
	const edited = `{"my-workflow":{"Stop":[]}}`
	_, err := Configure([]string{"agy"}, false, func(previous string) (Credential, error) {
		writeConfig(t, hooks, edited)
		return issue(previous)
	})
	if err == nil {
		t.Fatal("expected a concurrent hooks edit to stop setup")
	}
	if data, err := os.ReadFile(hooks); err != nil || string(data) != edited {
		t.Fatalf("lost the concurrent hooks edit: %v", err)
	}
}
