package origin

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

const openCodeFixture = `
	CREATE TABLE session_v2 (id TEXT PRIMARY KEY, title TEXT, directory TEXT, parent_id TEXT);
	CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, data TEXT);
	CREATE TABLE session_part (message_id TEXT, session_id TEXT, type TEXT, data TEXT);
`

const openCodeTaskID, openCodeQueueID = "t111111111111111111111111", "q222222222222222222222222"

func openCodeDatabase(t *testing.T) *sql.DB {
	t.Helper()
	home, xdg := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", xdg)
	t.Setenv("OPENCODE_DB", "")
	return createDatabase(t, filepath.Join(xdg, "opencode", "opencode.db"), openCodeFixture)
}

func openCodeMatches(t *testing.T, q Query) []Identity {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(q.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	q.Workspace = canonical
	var got []Identity
	if err := lookupOpenCode(t.Context(), q, func(found Identity) { got = append(got, found) }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOpenCodeNativeTitleLookup(t *testing.T) {
	db := openCodeDatabase(t)
	workspace, other := t.TempDir(), t.TempDir()
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,NULL)", "ses_known", "Dashboard Review", workspace)
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,NULL)", "ses_unnamed", nil, workspace)
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,NULL)", "ses_other", "Another workspace", other)
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,?)", "ses_child", "Child Worker", workspace, "ses_known")
	for _, tc := range []struct {
		id, title string
		want      bool
	}{
		{"ses_known", "Dashboard Review", true},
		{"ses_unnamed", "", true},
		{"ses_child", "Child Worker", true},
		{"ses_other", "", false},
		{"ses_absent", "", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			got := openCodeMatches(t, Query{Agent: "OpenCode", Session: tc.id, Workspace: workspace})
			var want []Identity
			if tc.want {
				want = []Identity{{Agent: "OpenCode", Session: tc.id, Title: tc.title}}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("matches = %+v, want %+v", got, want)
			}
		})
	}
	insert(t, db, "UPDATE session_v2 SET title=? WHERE id=?", "Renamed", "ses_known")
	if got := openCodeMatches(t, Query{Agent: "OpenCode", Session: "ses_known", Workspace: workspace}); len(got) != 1 || got[0].Title != "Renamed" {
		t.Fatalf("renamed session = %+v", got)
	}
}

func TestOpenCodeReceiptLookup(t *testing.T) {
	db := openCodeDatabase(t)
	workspace, other := t.TempDir(), t.TempDir()
	receipt := `{"status":"queued","task":"` + openCodeTaskID + `","queue":"` + openCodeQueueID + `"}`
	wrong := `{"status":"queued","task":"` + openCodeTaskID + `","queue":"q000000000000000000000000"}`

	write := func(id, title, dir, kind, tool, method, state, result string, parent any) {
		t.Helper()
		insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,?)", id, title, dir, parent)
		part, err := json.Marshal(map[string]any{
			"type": "tool", "name": tool,
			"state": map[string]any{
				"status": state, "input": map[string]any{"method": method},
				"content": []map[string]string{{"type": "text", "text": result}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		insert(t, db, "INSERT INTO session_message VALUES(?,?,?,?)", "message_"+id, id, kind, `{"content":[`+string(part)+`]}`)
	}
	const tool = "mcp__agenta__agenta"
	write("ses_correct", "", workspace, "assistant", tool, "delegate", "completed", receipt, nil)
	write("ses_queue", "", workspace, "assistant", tool, "delegate", "completed", wrong, nil)
	write("ses_tool", "", workspace, "assistant", "mcp__unrelated__agenta", "delegate", "completed", receipt, nil)
	write("ses_method", "", workspace, "assistant", tool, "status", "completed", receipt, nil)
	write("ses_error", "", workspace, "assistant", tool, "delegate", "error", receipt, nil)
	write("ses_other", "", other, "assistant", tool, "delegate", "completed", receipt, nil)
	write("ses_user", "", workspace, "user", tool, "delegate", "completed", receipt, nil)
	write("ses_child", "", workspace, "assistant", tool, "delegate", "completed", receipt, "ses_correct")

	q := Query{Agent: "OpenCode", Task: openCodeTaskID, Queue: openCodeQueueID, Workspace: workspace}
	if got := openCodeMatches(t, q); !slices.Equal(got, []Identity{{Agent: "OpenCode", Session: "ses_correct"}}) {
		t.Fatalf("receipt matched %+v", got)
	}
	write("ses_second", "Duplicate", workspace, "assistant", tool, "delegate", "completed", receipt, nil)
	got := openCodeMatches(t, q)
	if want := []Identity{{Agent: "OpenCode", Session: "ses_correct"}, {Agent: "OpenCode", Session: "ses_second", Title: "Duplicate"}}; !slices.Equal(got, want) {
		t.Fatalf("duplicate results = %+v, want %+v", got, want)
	}
}

func TestOpenCodeSplitToolPart(t *testing.T) {
	db := openCodeDatabase(t)
	workspace := t.TempDir()
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,NULL)", "ses_part", "Split messages", workspace)
	insert(t, db, "INSERT INTO session_message VALUES(?,?,?,?)", "message", "ses_part", "assistant", "{}")
	result := `{"type":"tool","name":"mcp__agenta__agenta","state":{"status":"completed",
		"input":{"method":"delegate"},"content":[{"type":"text","text":
		"{\"status\":\"queued\",\"task\":\"` + openCodeTaskID + `\",\"queue\":\"` + openCodeQueueID + `\"}"}]}}`
	for _, kind := range []string{"text", "tool"} {
		insert(t, db, "INSERT INTO session_part VALUES(?,?,?,?)", "message", "ses_part", kind, result)
	}
	if got := openCodeMatches(t, Query{Agent: "OpenCode", Task: openCodeTaskID, Queue: openCodeQueueID, Workspace: workspace}); !slices.Equal(got, []Identity{{Agent: "OpenCode", Session: "ses_part", Title: "Split messages"}}) {
		t.Fatalf("split receipt matched %+v", got)
	}
}

func TestOpenCodeCustomDatabase(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "custom.db")
	t.Setenv("OPENCODE_DB", path)
	q := Query{Agent: "OpenCode", Session: "ses_custom", Workspace: workspace}
	if got := openCodeMatches(t, q); len(got) != 0 || regularFile(path) {
		t.Fatalf("unexpected matches or file from missing storage: %+v", got)
	}
	db := createDatabase(t, path, "CREATE TABLE session (id TEXT PRIMARY KEY)")
	if got := openCodeMatches(t, q); len(got) != 0 {
		t.Fatalf("matches from legacy schema: %+v", got)
	}
	insert(t, db, openCodeFixture)
	insert(t, db, "INSERT INTO session_v2 VALUES(?,?,?,NULL)", "ses_custom", "Custom database", workspace)
	if got := openCodeMatches(t, q); !slices.Equal(got, []Identity{{Agent: "OpenCode", Session: "ses_custom", Title: "Custom database"}}) {
		t.Fatalf("matches from custom database: %+v", got)
	}
}
