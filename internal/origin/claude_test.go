package origin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const claudeFixtureID = "01000000-0000-4000-8000-000000000000"

func claudeWorkspace(t *testing.T) string {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func claudeFixtureTranscript(t *testing.T, path string, lines ...map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, line := range lines {
		if err := enc.Encode(line); err != nil {
			t.Fatal(err)
		}
	}
}

func claudeFixtureCall(id, cwd, tool, method, workspace string) map[string]any {
	return map[string]any{
		"type": "assistant", "cwd": cwd, "sessionId": id, "isSidechain": false,
		"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{
				"type": "tool_use", "id": "toolu_123", "name": tool,
				"input": map[string]any{"method": method, "workspace": workspace},
			},
		}},
	}
}

func claudeFixtureResult(id, cwd, toolUseID string) map[string]any {
	return map[string]any{
		"type": "user", "cwd": cwd, "sessionId": id, "isSidechain": false,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{
				"type": "tool_result", "tool_use_id": toolUseID,
				"content": `{"status":"queued","task":"t123","queue":"q123","agent":"a123"}`,
			},
		}},
	}
}

func claudeFixtureTitle(id, title string) map[string]any {
	return map[string]any{"type": "custom-title", "sessionId": id, "customTitle": title}
}

func collectClaude(t *testing.T, q Query) []Identity {
	t.Helper()
	var got []Identity
	if err := lookupClaude(t.Context(), q, func(m Identity) { got = append(got, m) }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestClaudeReadsNativeTitleByID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ws := claudeWorkspace(t)
	otherWS := claudeWorkspace(t)
	id := claudeFixtureID
	otherID := "01000000-0000-4000-8000-000000000001"
	project := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-project")
	claudeFixtureTranscript(t, filepath.Join(project, id+".jsonl"),
		map[string]any{"type": "user", "sessionId": id, "cwd": ws},
		map[string]any{"type": "custom-title", "sessionId": id, "customTitle": "Old name"},
		map[string]any{"type": "custom-title", "sessionId": id, "customTitle": "Renamed session"},
		map[string]any{"type": "ai-title", "sessionId": id, "aiTitle": "Generated title"},
	)
	claudeFixtureTranscript(t, filepath.Join(project, otherID+".jsonl"),
		map[string]any{"type": "user", "sessionId": otherID, "cwd": ws},
		map[string]any{"type": "ai-title", "sessionId": otherID, "aiTitle": "Generated title"},
		map[string]any{"type": "custom-title", "sessionId": id, "customTitle": "Another session's title"},
	)
	tests := []struct {
		session   string
		workspace string
		want      []Identity
	}{
		{id, ws, []Identity{{Agent: "Claude Code", Session: id, Title: "Renamed session"}}},
		{otherID, ws, []Identity{{Agent: "Claude Code", Session: otherID, Title: "Generated title"}}},
		{id, otherWS, nil},
	}
	for _, tt := range tests {
		if got := collectClaude(t, Query{Session: tt.session, Workspace: tt.workspace}); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("session %s, workspace %s: got %#v, want %#v", tt.session, tt.workspace, got, tt.want)
		}
	}
}

func TestClaudeRequiresBoundDelegateReceipt(t *testing.T) {
	id := claudeFixtureID
	otherID := "01000000-0000-4000-8000-000000000002"
	ws := claudeWorkspace(t)
	otherWS := claudeWorkspace(t)
	tests := []struct {
		name, tool, method, workspace, useID string
		edit                                 func(call, result map[string]any)
		subagent, want                       bool
	}{
		{name: "matching receipt", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", want: true},
		{name: "origin cwd", tool: "mcp__agenta__agenta", method: "delegate", useID: "toolu_123", want: true},
		{name: "different tool", tool: "mcp__unrelated__agenta", method: "delegate", workspace: ws, useID: "toolu_123"},
		{name: "different method", tool: "mcp__agenta__agenta", method: "status", workspace: ws, useID: "toolu_123"},
		{name: "different workspace", tool: "mcp__agenta__agenta", method: "delegate", workspace: otherWS, useID: "toolu_123"},
		{name: "different call ID", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_456"},
		{name: "different session ID", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", edit: func(_, result map[string]any) { result["sessionId"] = otherID }},
		{name: "sidechain", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", edit: func(call, _ map[string]any) { call["isSidechain"] = true }},
		{name: "subagent log", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", subagent: true},
		{name: "receipt copied into user text", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", edit: func(_, result map[string]any) {
			result["message"] = map[string]any{"role": "user", "content": `{"status":"queued","task":"t123","queue":"q123","agent":"a123"}`}
		}},
		{name: "tool error", tool: "mcp__agenta__agenta", method: "delegate", workspace: ws, useID: "toolu_123", edit: func(_, result map[string]any) {
			result["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["is_error"] = true
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			project := filepath.Join(config, "projects", "-project")
			if tt.subagent {
				project = filepath.Join(project, id, "subagents")
			}
			call, result := claudeFixtureCall(id, ws, tt.tool, tt.method, tt.workspace), claudeFixtureResult(id, ws, tt.useID)
			if tt.edit != nil {
				tt.edit(call, result)
			}
			claudeFixtureTranscript(t, filepath.Join(project, id+".jsonl"), call, result)
			var want []Identity
			if tt.want {
				want = []Identity{{Agent: "Claude Code", Session: id}}
			}
			if got := collectClaude(t, Query{Workspace: ws, Task: "t123", Queue: "q123"}); !reflect.DeepEqual(got, want) {
				t.Errorf("got %#v, want %#v", got, want)
			}
		})
	}
}

func TestClaudeSkipsReceiptsOlderThanTeam(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	ws := claudeWorkspace(t)
	path := filepath.Join(home, "projects", "a", claudeFixtureID+".jsonl")
	claudeFixtureTranscript(t, path, claudeFixtureCall(claudeFixtureID, ws, "mcp__agenta__agenta", "delegate", ws), claudeFixtureResult(claudeFixtureID, ws, "toolu_123"))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := collectClaude(t, Query{Workspace: ws, Task: "t123", Queue: "q123", Since: fi.ModTime().Unix() + 60}); len(got) != 0 {
		t.Fatalf("unexpected historical matches %v", got)
	}
}
