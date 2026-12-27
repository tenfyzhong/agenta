package origin

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

const (
	antigravityID = "11111111-2222-4333-8444-555555555555"
	codexID       = "01234567-89ab-7cde-8012-3456789abcde"
	unnamedID     = "01234567-89ab-7cde-8012-3456789abcdf"
)

func createDatabase(t *testing.T, path, schema string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	insert(t, db, schema)
	return db
}

func insert(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestTitleUsesExactAntigravityConversationAndWorkspace(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("CODEX_HOME", "")
	workspace := filepath.Join(t.TempDir(), "Workspace with Δ %")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	const schema = "CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, preview TEXT, workspace_uris TEXT)"
	path := filepath.Join(testHome, ".gemini", "antigravity", "conversation_summaries.db")
	db := createDatabase(t, path, schema)
	insert(t, db, "PRAGMA journal_mode=WAL")
	workspaces, err := json.Marshal([]string{(&url.URL{Scheme: "file", Path: workspace}).String()})
	if err != nil {
		t.Fatal(err)
	}
	insert(t, db, "INSERT INTO conversation_summaries VALUES(?, ?, ?, ?)", antigravityID, "  Query performance review 🚀  ", "private prompt", workspaces)
	insert(t, db, "INSERT INTO conversation_summaries VALUES(?, ?, ?, ?)", codexID, "A different conversation", "other prompt", workspaces)
	insert(t, db, "INSERT INTO conversation_summaries VALUES(?, ?, ?, ?)", unnamedID, " ", "private prompt", workspaces)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, id, workspace, want string }{
		{"exact title", antigravityID, workspace, "Query performance review 🚀"},
		{"another conversation", codexID, workspace, "A different conversation"},
		{"another workspace", antigravityID, testHome, ""},
		{"relative workspace", antigravityID, filepath.Base(workspace), ""},
		{"unnamed conversation", unnamedID, workspace, ""},
		{"invalid ID", "../" + antigravityID, workspace, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Title(t.Context(), "", tc.id, tc.workspace); got != tc.want {
				t.Fatalf("Title() = %q, want %q", got, tc.want)
			}
		})
	}
	for _, shadow := range []string{path + "-wal", path + "-shm", path + "-journal"} {
		if _, err := os.Lstat(shadow); !os.IsNotExist(err) {
			t.Fatalf("The title lookup changed the database directory: %s, %v", shadow, err)
		}
	}
}

func TestTitleReadsOnlyTheCodexThreadName(t *testing.T) {
	testHome, codexHome, workspace := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("CODEX_HOME", codexHome)
	const schema = "CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, preview TEXT)"
	db := createDatabase(t, filepath.Join(codexHome, "state_5.sqlite"), schema)
	insert(t, db, "PRAGMA journal_mode=WAL")
	insert(t, db, "INSERT INTO threads VALUES(?, ?, ?, ?, ?)", codexID, workspace, "Fix directory indexes", "Generated summary", "Private prompt")
	insert(t, db, "INSERT INTO threads VALUES(?, ?, NULL, ?, ?)", unnamedID, workspace, "Generated summary", "Private prompt")
	if got := Title(t.Context(), "", codexID, workspace); got != "Fix directory indexes" {
		t.Fatalf("Codex title = %q", got)
	}
	if got := Title(t.Context(), "", codexID, testHome); got != "" {
		t.Fatalf("matched a Codex title in the wrong workspace: %q", got)
	}
	if got := Title(t.Context(), "", unnamedID, workspace); got != "" {
		t.Fatalf("read an informal Codex title: %q", got)
	}
}

func TestTitleRejectsConflictingHosts(t *testing.T) {
	testHome, workspace := t.TempDir(), t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("CODEX_HOME", "")
	const schema = "CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT)"
	cli := createDatabase(t, filepath.Join(testHome, ".gemini", "antigravity-cli", "conversation_summaries.db"), schema)
	app := createDatabase(t, filepath.Join(testHome, ".gemini", "antigravity", "conversation_summaries.db"), schema)
	workspaces, err := json.Marshal([]string{(&url.URL{Scheme: "file", Path: workspace}).String()})
	if err != nil {
		t.Fatal(err)
	}
	insert(t, cli, "INSERT INTO conversation_summaries VALUES(?, ?, ?)", antigravityID, "CLI title", workspaces)
	if got := Title(t.Context(), "", antigravityID, workspace); got != "CLI title" {
		t.Fatalf("Antigravity CLI title = %q", got)
	}
	insert(t, app, "INSERT INTO conversation_summaries VALUES(?, ?, ?)", antigravityID, "Desktop title", workspaces)
	if got := Title(t.Context(), "", antigravityID, workspace); got != "" {
		t.Fatalf("matched ambiguous conversation title: %q", got)
	}
}

func TestTitleDoesNotCreateMissingHostDatabases(t *testing.T) {
	testHome, workspace := t.TempDir(), t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("CODEX_HOME", "")
	if got := Title(t.Context(), "", antigravityID, workspace); got != "" {
		t.Fatalf("title from missing storage = %q", got)
	}
	entries, err := os.ReadDir(testHome)
	if err != nil || len(entries) != 0 {
		t.Fatalf("title lookup changed the home directory: %v, %v", entries, err)
	}
}
