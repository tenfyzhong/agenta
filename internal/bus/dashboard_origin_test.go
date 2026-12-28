package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tenfyzhong/agenta/internal/board"
)

func TestNativeDashboardIdentityNeverChangesTeamRouting(t *testing.T) {
	for _, route := range []string{"workspace", "session:named-setup", "rex:block-1"} {
		t.Run(route, func(t *testing.T) { checkNativeDashboardIdentity(t, route) })
	}
}

func checkNativeDashboardIdentity(t *testing.T, route string) {
	root, host, _ := setup(t)
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	root.r.Root = route
	root.r.MainAgent = "Pi"
	reply := root.call("delegate", obj{"agent": "codex", "title": "Inspect charts", "task": "Private input", "team_title": "Shared overview"})
	root.tick()
	id := host.launches[0].Team
	if err := os.Mkdir(filepath.Join(dir, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "sessions", "source.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, entry := range []obj{
		{"type": "session", "id": "native-parent", "cwd": root.r.Directory},
		{"type": "session_info", "name": "Planning"},
		{"type": "message", "message": obj{"role": "assistant", "content": []obj{{"id": "call-agenta", "type": "toolCall", "name": "bash", "arguments": obj{"command": "agenta call delegate"}}}}},
		{"type": "message", "message": obj{"role": "toolResult", "toolName": "bash", "toolCallId": "call-agenta", "content": []obj{{"type": "text", "text": string(data)}}}},
	} {
		if err := enc.Encode(entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		var raw []byte
		if err := root.b.db.QueryRow("select state from teams where id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := stored()
	list, err := root.b.ListDashboard(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	for _, s := range []board.Summary{list[0], dashboardSnapshot(t, root.b, id).Team} {
		if s.ID != id || s.MainSession != "native-parent" || s.Title != "Planning" || s.TeamTitle != "Shared overview" || s.MainAgent != "Pi" || s.Session != "session:"+id {
			t.Fatalf("unexpected summary %+v", s)
		}
	}
	if stored() != before {
		t.Fatal("reading host metadata changed persisted team state")
	}
	root.call("delegate", obj{"agent": "codex", "title": "Next step", "task": "Another task"})
	if got := dashboardSnapshot(t, root.b, id).Team.Total; got != 2 {
		t.Fatalf("existing CLI session lost its team: %d", got)
	}
}
