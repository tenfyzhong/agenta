package origin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPiSessionLookup(t *testing.T) {
	home, workspace := piFamilyLookupEnvironment(t)
	agentDir := filepath.Join(home, "pi-custom")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	root := filepath.Join(agentDir, "sessions", "--project--")
	result := `{"type":"message","message":{"role":"toolResult","toolName":"mcp__agenta__agenta","content":[{"type":"text","text":"{\"status\":\"queued\",\"task\":\"task-selected\",\"queue\":\"queue-selected\"}"}]}}`
	writePiFamilyLog(t, root, "session.jsonl", piFamilyHeader(t, "pi-session", workspace),
		`{"type":"session_info","name":"Previous title"}`, result, `{"type":"session_info","name":"Saved Pi title"}`)
	writePiFamilyLog(t, root, "unrelated.jsonl", piFamilyHeader(t, "other-session", workspace),
		strings.Replace(result, "mcp__agenta__agenta", "mcp__other__agenta", 1),
		strings.Replace(result, `"role":"toolResult"`, `"role":"user"`, 1),
		strings.Replace(result, `"role":"toolResult"`, `"role":"toolResult","isError":true`, 1),
		strings.Replace(result, "queue-selected", "different-queue", 1))
	writePiFamilyLog(t, root, "other-workspace.jsonl", piFamilyHeader(t, "other-workspace", t.TempDir()), result)
	fork := strings.TrimSuffix(piFamilyHeader(t, "forked-session", workspace), "}") + `,"timestamp":"2026-01-01T01:00:00Z","parentSession":"session.jsonl"}`
	priorResult := strings.Replace(result, `"type":"message"`, `"type":"message","timestamp":"2026-01-01T00:00:00Z"`, 1)
	writePiFamilyLog(t, root, "forked.jsonl", fork, priorResult)

	q := Query{Agent: "Pi", Workspace: workspace, Task: "task-selected", Queue: "queue-selected"}
	requirePiFamilyMatch(t, lookupPi, q, Identity{Agent: "Pi", Session: "pi-session", Title: "Saved Pi title"})

	q.Since = time.Now().Unix()
	writePiFamilyLog(t, root, "older.jsonl", piFamilyHeader(t, "older-session", workspace), result)
	old := time.Unix(q.Since-60, 0)
	if err := os.Chtimes(filepath.Join(root, "older.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	requirePiFamilyMatch(t, lookupPi, q, Identity{Agent: "Pi", Session: "pi-session", Title: "Saved Pi title"})

	q.Session = "other-session"
	requirePiFamilyMatch(t, lookupPi, q, Identity{Agent: "Pi", Session: "other-session"})
}

func TestOMPSessionLookup(t *testing.T) {
	home, workspace := piFamilyLookupEnvironment(t)
	base := filepath.Join(home, ".omp")
	root := filepath.Join(base, "profiles", "mine", "agent", "sessions", "--project--")
	t.Setenv("OMP_PROFILE", "mine")
	result := `{"type":"message","message":{"role":"toolResult","toolName":"bash","isError":true,"details":{"toolCommands":[{"tool":"mcp__agenta_agenta","mode":"execute","exitCode":0,"inner":{"serverName":"agenta","mcpToolName":"agenta","structuredContent":{"status":"queued","task":"task-selected","queue":"queue-selected"}}}]}}}`
	writePiFamilyLog(t, root, "selected.jsonl",
		`{"type":"title","v":1,"title":"Original OMP title","updatedAt":"2026-01-01T00:00:00Z"}`,
		piFamilyHeader(t, "omp-session", workspace), result,
		`{"type":"title_change","title":"Latest OMP title","timestamp":"2026-01-01T01:00:00Z"}`)
	writePiFamilyLog(t, root, "unrelated.jsonl", piFamilyHeader(t, "wrong-session", workspace),
		strings.Replace(result, `"exitCode":0`, `"exitCode":1`, 1),
		strings.Replace(result, `"mode":"execute"`, `"mode":"help"`, 1),
		strings.Replace(result, `"serverName":"agenta"`, `"serverName":"other"`, 1),
		`{"type":"message","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"{\"status\":\"queued\",\"task\":\"task-selected\",\"queue\":\"queue-selected\"}"}]}}`)
	writePiFamilyLog(t, filepath.Join(root, "selected"), "worker.jsonl", piFamilyHeader(t, "worker-session", workspace), result)

	q := Query{Agent: "OMP", Workspace: workspace, Task: "task-selected", Queue: "queue-selected"}
	requirePiFamilyMatch(t, lookupOMP, q, Identity{Agent: "OMP", Session: "omp-session", Title: "Latest OMP title"})
	t.Setenv("OMP_PROFILE", "")
	requirePiFamilyMatch(t, lookupOMP, q, Identity{Agent: "OMP", Session: "omp-session", Title: "Latest OMP title"})
	q.Session = "omp-session"
	requirePiFamilyMatch(t, lookupOMP, q, Identity{Agent: "OMP", Session: "omp-session", Title: "Latest OMP title"})
}

func TestOMPDirectSessionLookup(t *testing.T) {
	home, workspace := piFamilyLookupEnvironment(t)
	t.Setenv("PI_CONFIG_DIR", filepath.Join(home, "omp-custom"))
	root := filepath.Join(home, "omp-custom", "agent", "sessions")
	direct := `{"type":"message","message":{"role":"toolResult","toolName":"mcp__agenta_agenta","details":{"serverName":"agenta","mcpToolName":"agenta","rawContent":[{"type":"text","text":"{\"status\":\"queued\",\"task\":\"task-selected\",\"queue\":\"queue-selected\"}"}]}}}`
	writePiFamilyLog(t, root, "direct.jsonl", piFamilyHeader(t, "omp-direct", workspace), direct)
	q := Query{Agent: "OMP", Workspace: workspace, Task: "task-selected", Queue: "queue-selected"}
	requirePiFamilyMatch(t, lookupOMP, q, Identity{Agent: "OMP", Session: "omp-direct"})
}

func TestOMPLookupPrefersNewerTitleSlot(t *testing.T) {
	home, workspace := piFamilyLookupEnvironment(t)
	root := filepath.Join(home, ".omp", "agent", "sessions", "--project--")
	writePiFamilyLog(t, root, "session.jsonl",
		`{"type":"title","v":1,"title":"Persisted title","updatedAt":"2026-01-01T01:00:00Z"}`,
		piFamilyHeader(t, "omp-session", workspace),
		`{"type":"title_change","title":"Earlier title","timestamp":"2026-01-01T00:00:00Z"}`)

	q := Query{Agent: "OMP", Workspace: workspace, Session: "omp-session"}
	requirePiFamilyMatch(t, lookupOMP, q, Identity{Agent: "OMP", Session: "omp-session", Title: "Persisted title"})
}

func TestUnknownPiFamilyHostDoesNotUseSharedOverride(t *testing.T) {
	home, workspace := piFamilyLookupEnvironment(t)
	agentDir := filepath.Join(home, "shared-override")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	writePiFamilyLog(t, filepath.Join(agentDir, "sessions"), "receipt.jsonl", piFamilyHeader(t, "unknown-host", workspace))
	q := Query{Workspace: workspace, Session: "unknown-host"}
	for _, adapter := range []func(context.Context, Query, func(Identity)) error{lookupPi, lookupOMP} {
		if err := adapter(t.Context(), q, func(m Identity) { t.Errorf("unexpected match from shared override: %+v", m) }); err != nil {
			t.Fatal(err)
		}
	}
}

func piFamilyLookupEnvironment(t *testing.T) (home, workspace string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	for _, env := range []string{"PI_CODING_AGENT_DIR", "PI_CONFIG_DIR", "OMP_PROFILE", "PI_PROFILE"} {
		t.Setenv(env, "")
	}
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home, workspace
}

func piFamilyHeader(t *testing.T, session, workspace string) string {
	t.Helper()
	data, err := json.Marshal(map[string]string{"type": "session", "id": session, "cwd": workspace})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writePiFamilyLog(t *testing.T, root, name string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requirePiFamilyMatch(t *testing.T, fn func(context.Context, Query, func(Identity)) error, q Query, want Identity) {
	t.Helper()
	var got []Identity
	if err := fn(t.Context(), q, func(m Identity) { got = append(got, m) }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []Identity{want}) {
		t.Fatalf("matches = %+v, want %+v", got, want)
	}
}
