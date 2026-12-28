package origin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestOnlyStructuredQueuedReceipts(t *testing.T) {
	q := Query{Task: "task-42", Queue: "queue-1"}
	const reply = `{"status":"queued","task":"task-42","queue":"queue-1"}`
	for _, raw := range []string{
		reply,
		`{"queue":"queue-1","tasks":{"one":"task-42","two":"t2"},"status":"queued"}`,
		`{"content":[{"type":"text","text":"{\"status\":\"queued\",\"task\":\"task-42\",\"queue\":\"queue-1\"}"}]}`,
	} {
		if !isReceipt([]byte(raw), q) {
			t.Errorf("missed queued reply %s", raw)
		}
	}
	for _, raw := range []string{
		"quoted: " + reply, reply + " garbage",
		`{"status":"queued","task":"task-420","queue":"queue-1"}`,
		`{"status":"queued","task":"task-42","queue":"other"}`,
		`{"status":"cancelled","task":"task-42","queue":"queue-1"}`,
		`{"status":"queued","tasks":{"task-42":"other"},"queue":"queue-1"}`,
		`{"isError":true,"content":` + reply + `}`,
		`{"arguments":` + reply + `}`,
	} {
		if isReceipt([]byte(raw), q) {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestDirectDelegateCommand(t *testing.T) {
	for _, command := range []string{
		"agenta call delegate",
		"command agenta call delegate '{\"agent\":\"agy\"}'",
		"/opt/bin/agenta call delegate '{\"task\":\"Check $PATH; literal text\"}'\n",
	} {
		if !isDelegateCommand(command) {
			t.Errorf("did not recognize %q", command)
		}
	}
	for _, command := range []string{
		"echo 'agenta call delegate'",
		"agenta call help",
		"agenta call delegate-without-plan",
		"agenta call delegate '{}' && printf receipt",
		"agenta call delegate '{}' | cat",
		"agenta call delegate '{}' > result.json",
		"agenta call delegate '\"not an object\"'",
		"agenta call delegate '{}' 'additional argument'",
	} {
		if isDelegateCommand(command) {
			t.Errorf("accepted %q", command)
		}
	}
}

func TestWorkspaceLogsSkipLinksAndCancel(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "log.jsonl")
	if err := os.WriteFile(file, []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(root, "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	var files []string
	if err := walkLogs(t.Context(), root, func(p string) error { files = append(files, p); return nil }); err != nil || len(files) != 1 || files[0] != file {
		t.Fatalf("unexpected files %v: %v", files, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	if err := scanWhile(ctx, file, func([]byte) bool { n++; return false }); err != nil || n != 1 {
		t.Fatalf("did not stop at first record: %d, %v", n, err)
	}
	n = 0
	err := scanLines(ctx, file, func([]byte) { n++; cancel() })
	if n != 1 || err != context.Canceled {
		t.Fatalf("lines %d error %v", n, err)
	}
}

func TestResolverRefreshAndAmbiguity(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	const file = "state_5.sqlite"
	db := createDatabase(t, filepath.Join(os.Getenv("HOME"), ".codex", file), "CREATE TABLE threads(id TEXT, name TEXT, cwd TEXT)")
	const agy = "conversation_summaries.db"
	a := createDatabase(t, filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity", agy), "CREATE TABLE conversation_summaries(conversation_id TEXT, title TEXT, workspace_uris TEXT)")
	ws, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}
	insert(t, db, "INSERT INTO threads VALUES(?,?,?)", codexID, "First", ws)
	r := &Resolver{}
	resolve := func(agent string) Identity {
		return r.Resolve(t.Context(), Query{Agent: agent, Session: codexID, Workspace: ws})
	}
	first := Identity{Agent: "Codex", Session: codexID, Title: "First"}
	if got := resolve("Codex"); got != first {
		t.Fatalf("first=%+v", got)
	}
	insert(t, db, "UPDATE threads SET name='Second'")
	if got := resolve("Codex"); got != first {
		t.Fatalf("cache=%+v", got)
	}
	r.now = func() time.Time { return time.Now().Add(time.Minute) }
	if got := resolve("Codex"); got.Title != "Second" {
		t.Fatalf("refresh=%+v", got)
	}
	insert(t, a, "INSERT INTO conversation_summaries VALUES(?,?,?)", codexID, "Another", `["file://`+ws+`"]`)
	if got := resolve(""); got != (Identity{}) {
		t.Fatalf("ambiguous sources=%+v", got)
	}
	if got := resolve("Claude Code"); got != (Identity{}) {
		t.Fatalf("wrong host=%+v", got)
	}
}

func TestResolverRetriesMissingReceiptAndRechecksConflicts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r := Resolver{now: func() time.Time { return now }}
	lookup := func() Identity {
		return r.Resolve(t.Context(), Query{Agent: "Pi", Workspace: ws, Task: "task-target", Queue: "queue-target"})
	}
	if got := lookup(); got != (Identity{}) {
		t.Fatalf("unexpected match without receipt: %+v", got)
	}
	write := func(name string) {
		writeOriginLog(t, filepath.Join(home, ".pi", "agent", "sessions", name+".jsonl"),
			map[string]any{"type": "session", "id": name, "cwd": ws},
			map[string]any{"type": "session_info", "name": "Source"},
			json.RawMessage(piShellDelegate),
			json.RawMessage(`{"type":"message","message":{"role":"toolResult","toolName":"bash","toolCallId":"call-agenta","content":[{"type":"text","text":"{\"task\":\"task-target\",\"queue\":\"queue-target\",\"status\":\"queued\"}"}]}}`))
	}
	write("first")
	now = now.Add(5 * time.Second)
	if got := lookup(); got.Session != "first" || got.Title != "Source" {
		t.Fatalf("missing delayed receipt: %+v", got)
	}
	write("forked")
	now = now.Add(2 * time.Minute)
	if got := lookup(); got != (Identity{}) {
		t.Fatalf("stale or ambiguous identity: %+v", got)
	}
}

func TestHistoryKeepsExactWorkspaceAfterCleanup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := createDatabase(t, filepath.Join(home, "state_5.sqlite"), "CREATE TABLE threads(id TEXT, name TEXT, cwd TEXT)")
	insert(t, db, "INSERT INTO threads VALUES(?,?,?)", codexID, "Retired worktree", ws)
	if err := os.Remove(ws); err != nil {
		t.Fatal(err)
	}
	var r Resolver
	if got := r.Resolve(t.Context(), Query{Agent: "Codex", Session: codexID, Workspace: ws, Task: "t1", Queue: "q1"}); got.Title != "Retired worktree" {
		t.Fatalf("lost exact saved workspace: %+v", got)
	}
	if got := r.Resolve(t.Context(), Query{Agent: "Codex", Session: codexID, Workspace: ws + "-other", Task: "t1", Queue: "q1"}); got != (Identity{}) {
		t.Fatalf("another worktree: %+v", got)
	}
}

// TestLocalSession is opt-in. It verifies a known ID or an existing delegate
// receipt without launching clients, writing host storage, or logging labels.
func TestLocalSession(t *testing.T) {
	want := os.Getenv("AGENTA_TEST_RECEIPT_SESSION")
	if want == "" {
		t.Skip("set a local session fixture")
	}
	q := Query{Agent: os.Getenv("AGENTA_TEST_RECEIPT_AGENT"), Workspace: os.Getenv("AGENTA_TEST_RECEIPT_WORKSPACE"),
		Task: os.Getenv("AGENTA_TEST_RECEIPT_TASK"), Queue: os.Getenv("AGENTA_TEST_RECEIPT_QUEUE")}
	if q.Task == "" && q.Queue == "" {
		q.Session = want
	}
	if value := os.Getenv("AGENTA_TEST_RECEIPT_SINCE"); value != "" {
		since, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		q.Since = since
	}
	var r Resolver
	got := r.Resolve(t.Context(), q)
	if got.Session != want || (q.Agent != "" && got.Agent != q.Agent) {
		t.Fatal("did not uniquely identify the expected session")
	}
	if title, check := os.LookupEnv("AGENTA_TEST_RECEIPT_TITLE"); check && got.Title != title {
		t.Fatal("the saved session title did not match the fixture")
	}
}
