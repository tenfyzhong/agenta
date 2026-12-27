package origin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const (
	lookupTask  = "t111111111111111111111111"
	lookupQueue = "q111111111111111111111111"
)

func writeOriginLog(t *testing.T, file string, records ...any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	for _, record := range records {
		if err := enc.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLookupCodex(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	path := filepath.Join(home, ".codex", "state_5.sqlite")
	db := createDatabase(t, path, `CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, rollout_path TEXT)`)
	log := filepath.Join(filepath.Dir(path), "sessions", "rollout.jsonl")
	insert(t, db, "INSERT INTO threads VALUES (?, ?, ?, ?, ?)", codexID, workspace, "Saved title", "Private prompt", log)
	insert(t, db, "INSERT INTO threads VALUES (?, ?, NULL, ?, ?)", unnamedID, workspace, "Do not display", log)
	workingDir, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	insert(t, db, "UPDATE threads SET cwd = ?", workingDir)
	payload := map[string]any{"status": "queued", "queue": lookupQueue, "task": lookupTask}
	call := map[string]any{"type": "function_call", "call_id": "call_1", "name": "mcp__agenta__agenta",
		"arguments": `{"method":"delegate"}`}
	result := map[string]any{"type": "function_call_output", "call_id": "call_1", "output": payload}
	record := func(payload map[string]any) map[string]any {
		return map[string]any{"type": "response_item", "payload": payload}
	}
	header := map[string]any{"type": "session_meta", "payload": map[string]any{"id": codexID, "cwd": workspace}}
	q := Query{Agent: "Codex", Workspace: workingDir, Task: lookupTask, Queue: lookupQueue}
	check := func(q Query, want ...Identity) {
		t.Helper()
		var got []Identity
		if err := lookupCodex(t.Context(), q, func(m Identity) { got = append(got, m) }); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("lookup = %+v, want %+v", got, want)
		}
	}
	t.Run("known ID reads only saved name", func(t *testing.T) {
		known := q
		known.Session = codexID
		check(known, Identity{Agent: "Codex", Session: codexID, Title: "Saved title"})
		known.Session = unnamedID
		check(known, Identity{Agent: "Codex", Session: unnamedID})
		known.Workspace = home
		check(known)
	})
	t.Run("queued delegate matches exact workspace and header ID", func(t *testing.T) {
		writeOriginLog(t, log, header, record(call), record(result))
		check(q, Identity{Agent: "Codex", Session: codexID, Title: "Saved title"})
	})
	t.Run("namespaced Agenta calls accept standard text output", func(t *testing.T) {
		namespaced := map[string]any{"type": "function_call", "call_id": "call_1", "namespace": "mcp__agenta", "name": "agenta",
			"arguments": `{"method":"delegate"}`}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		parts := []map[string]any{{"type": "text", "text": string(body)}}
		output := map[string]any{"type": "function_call_output", "call_id": "call_1", "output": parts}
		writeOriginLog(t, log, header, record(namespaced), record(output))
		check(q, Identity{Agent: "Codex", Session: codexID, Title: "Saved title"})
	})
	t.Run("a transcript older than task creation is ignored", func(t *testing.T) {
		writeOriginLog(t, log, header, record(call), record(result))
		future := q
		future.Since = time.Now().Add(time.Minute).Unix()
		check(future)
	})
	t.Run("another tool cannot identify the session", func(t *testing.T) {
		call["name"] = "mcp__unrelated__agenta"
		writeOriginLog(t, log, header, record(call), record(result))
		check(q)
	})
	t.Run("another queue cannot identify the session", func(t *testing.T) {
		call["name"] = "mcp__agenta__agenta"
		payload["queue"] = "q999999999999999999999999"
		writeOriginLog(t, log, header, record(call), record(result))
		check(q)
	})
	t.Run("another call identifier cannot identify the session", func(t *testing.T) {
		payload["queue"] = lookupQueue
		result["call_id"] = "call_2"
		writeOriginLog(t, log, header, record(call), record(result))
		check(q)
	})
}
