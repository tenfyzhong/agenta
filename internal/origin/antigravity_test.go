package origin

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
)

func TestLookupAntigravity(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	worktree := t.TempDir()
	worktree, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}
	parentURI := (&url.URL{Scheme: "file", Path: workspace}).String()
	workspaces, err := json.Marshal([]string{parentURI})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	db := createDatabase(t, filepath.Join(root, "conversation_summaries.db"), `CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)`)
	insert(t, db, "INSERT INTO conversation_summaries VALUES (?, ?, ?)", antigravityID, "Native title", workspaces)
	log := filepath.Join(root, "brain", antigravityID, ".system_generated", "logs", "transcript_full.jsonl")
	call := map[string]any{"ServerName": "agenta", "ToolName": "agenta", "Arguments": map[string]any{"method": "delegate", "workspace": worktree}}
	planner := map[string]any{
		"step_index": 10, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"tool_calls": []any{
			map[string]any{"name": "run_command", "args": map[string]any{}},
			map[string]any{"name": "call_mcp_tool", "args": call},
		},
	}
	queued := fmt.Sprintf(`{"status":"queued","task":"%s","queue":"%s"}`, lookupTask, lookupQueue)
	receipt := func(step int, output string) map[string]any {
		return map[string]any{
			"step_index": step, "source": "MODEL", "type": "GENERIC", "status": "DONE",
			"content": "Created At: 2026-12-27T01:06:25+08:00\nCompleted At: 2026-12-27T01:06:28+08:00\n" + output,
		}
	}
	q := Query{Agent: "Antigravity", Workspace: worktree, Task: lookupTask, Queue: lookupQueue}
	check := func(t *testing.T, q Query, want ...Identity) {
		t.Helper()
		var got []Identity
		if err := lookupAntigravity(t.Context(), q, func(m Identity) { got = append(got, m) }); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("lookup = %+v, want %+v", got, want)
		}
	}
	matched := Identity{Agent: "Antigravity", Session: antigravityID, Title: "Native title"}
	t.Run("an exact call can identify a conversation from another worktree", func(t *testing.T) {
		writeOriginLog(t, log, planner, receipt(11, "Command output"), receipt(12, queued))
		check(t, q, matched)
		q.Session = antigravityID
		check(t, q, matched)
		q.Session = ""
	})
	t.Run("a copied receipt in another tool's output is ignored", func(t *testing.T) {
		writeOriginLog(t, log, planner, receipt(11, queued), receipt(12, "Agenta error"))
		check(t, q)
	})
	t.Run("a receipt with a missing intermediate tool result is ignored", func(t *testing.T) {
		writeOriginLog(t, log, planner, receipt(12, queued))
		check(t, q)
	})
	t.Run("parallel tool errors and typed results preserve the delegation slot", func(t *testing.T) {
		failed := receipt(11, "Command failed")
		failed["status"] = "ERROR"
		writeOriginLog(t, log, planner, failed, receipt(12, queued))
		check(t, q, matched)

		command := receipt(11, "")
		command["type"] = "RUN_COMMAND"
		command["content"] = map[string]string{"output": "Command output"}
		writeOriginLog(t, log, planner, command, receipt(12, queued))
		check(t, q, matched)
	})
	t.Run("the delegation itself requires a completed generic tool result", func(t *testing.T) {
		for _, edit := range []struct {
			key, value string
		}{
			{"status", "ERROR"},
			{"status", "RUNNING"},
			{"type", "RUN_COMMAND"},
			{"source", "USER_EXPLICIT"},
		} {
			result := receipt(12, queued)
			result[edit.key] = edit.value
			writeOriginLog(t, log, planner, receipt(11, "Command output"), result)
			check(t, q)
		}
	})
	t.Run("the next planner response ends pending slots", func(t *testing.T) {
		next := receipt(11, "")
		next["type"] = "PLANNER_RESPONSE"
		writeOriginLog(t, log, planner, next, receipt(12, queued))
		check(t, q)
	})
	t.Run("non-model entries cannot stand in for tool result slots", func(t *testing.T) {
		intervening := receipt(11, "User input")
		intervening["source"], intervening["type"] = "USER_EXPLICIT", "USER_INPUT"
		writeOriginLog(t, log, planner, intervening, receipt(12, queued))
		check(t, q)
	})
	t.Run("a prefixed Agenta tool can be called directly", func(t *testing.T) {
		direct := receipt(10, "")
		direct["type"] = "PLANNER_RESPONSE"
		direct["tool_calls"] = []any{
			map[string]any{"name": "mcp_agenta_agenta", "args": call["Arguments"]},
		}
		writeOriginLog(t, log, direct, receipt(11, queued))
		check(t, q, matched)
	})
	t.Run("a different workspace is ignored", func(t *testing.T) {
		writeOriginLog(t, log, planner, receipt(11, "Command output"), receipt(12, queued))
		wrong := q
		wrong.Workspace = home
		check(t, wrong)
	})
	t.Run("another MCP server is ignored", func(t *testing.T) {
		call["ServerName"] = "different-server"
		writeOriginLog(t, log, planner, receipt(11, "Command output"), receipt(12, queued))
		check(t, q)
	})
}
