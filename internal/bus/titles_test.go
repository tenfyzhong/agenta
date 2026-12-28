package bus

import (
	"strings"
	"testing"
)

func TestDelegationTitlesAndOriginalSession(t *testing.T) {
	root, h, db := setup(t)
	const title = "Optimize Re-Import & SQL"
	const parent = "Query performance review 🚀"
	result := root.call("delegate", obj{
		"agent": "codex", "session_title": parent, "title": title,
		"task": "Sensitive details for the worker only.",
	})
	root.tick()
	first := h.launches[0]
	if !strings.HasPrefix(first.Prompt, title+"\nAgenta delivery ") || strings.Contains(first.Prompt, "Sensitive") {
		t.Fatal(first.Prompt)
	}
	if !strings.Contains(first.Prompt, "codex_tui") || !strings.Contains(first.Prompt, "set_thread_title") || !strings.Contains(first.Prompt, "omit threadId") {
		t.Fatal("Codex needs a current-thread rename instruction", first.Prompt)
	}
	worker := root.worker(first)
	worker.call("event", obj{"kind": "start", "session": "codex-session", "turn": "t", "text": first.Prompt})
	if msg := worker.take(); msg["title"] != title {
		t.Fatal(msg)
	}
	worker.call("event", obj{"kind": "stop", "session": "codex-session", "turn": "t", "text": "done"})
	if got := root.take(); got["type"] != "task.result" {
		t.Fatal(got)
	}
	worker.call("offline", obj{})
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	root.b = reopened
	if info := root.call("read", obj{"ref": result["task"]}); info["title"] != title {
		t.Fatal(info)
	}
	team := root.call("read", obj{"ref": "team"})
	if team["session_title"] != parent {
		t.Fatal(team)
	}
	root.call("delegate", obj{"agent": "claude", "tasks": []obj{
		{"key": "new", "title": "Fix Preview Caching", "task": "Fix the preview cache for café results."},
	}})
	root.tick()
	if len(h.launches) != 2 || !strings.HasPrefix(h.launches[1].Prompt, "Fix Preview Caching\n") {
		t.Fatal(h.launches)
	}
	if strings.Contains(h.launches[1].Prompt, "codex_tui") {
		t.Fatal("Claude received a Codex-only instruction")
	}
	if next := h.launches[1]; next.RexSession != "session:"+first.Team || next.Anchor != "" || next.SessionTitle != parent || next.Title != "Fix Preview Caching" {
		t.Fatal("lost original session after disconnect and restart", next)
	}
}

func TestTeamTitlePersistsIndependentlyOfConversationAndTasks(t *testing.T) {
	root, host, db := setup(t)
	const goal = "Search and indexing 🔍"
	root.r.SessionTitle = "Performance review"
	root.call("delegate", obj{
		"agent": "codex", "team_title": "  " + goal + "  ",
		"tasks": []obj{{"key": "index", "title": "Build index", "task": "Private instructions"}},
	})
	root.tick()
	launch := host.launches[0]
	if launch.TeamTitle != goal || launch.SessionTitle != root.r.SessionTitle || launch.Title != "Build index" {
		t.Fatalf("unexpected Rex launch titles: %+v", launch)
	}
	child := root.worker(launch)
	child.take()
	child.bad("delegate", obj{"agent": "pi", "team_title": "Worker label", "task": "Check"})
	root.call("delegate", obj{"agent": "pi", "team_title": "Different goal", "task": "Follow up"})
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(db, host)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	root.b = reopened
	info := root.call("read", obj{"ref": "team"})
	if info["team_title"] != goal || info["session_title"] != root.r.SessionTitle {
		t.Fatalf("wrong team identity: %+v", info)
	}
	teams, err := reopened.ListDashboard(t.Context())
	if err != nil || len(teams) != 1 {
		t.Fatalf("teams = %+v, %v", teams, err)
	}
	snapshot := dashboardSnapshot(t, reopened, launch.Team)
	if teams[0] != snapshot.Team || teams[0].DisplayTitle() != goal || teams[0].Title != root.r.SessionTitle {
		t.Fatalf("list and snapshot must preserve both titles: %+v, %+v", teams, snapshot.Team)
	}
}

func TestTeamTitleFallbackUsesOnlyPublicMetadata(t *testing.T) {
	for _, tc := range []struct{ task, session, want string }{
		{"Import previews", "Performance review", "Import previews"},
		{"", "Performance review", "Performance review"},
		{"", "", "—"},
	} {
		root, _, _ := setup(t)
		root.r.SessionTitle = tc.session
		root.call("delegate", obj{"agent": "codex", "title": tc.task, "task": "Private details"})
		teams, err := root.b.ListDashboard(t.Context())
		if err != nil || len(teams) != 1 {
			t.Fatalf("teams = %+v, %v", teams, err)
		}
		details := dashboardSnapshot(t, root.b, teams[0].ID)
		if teams[0] != details.Team || teams[0].DisplayTitle() != tc.want {
			t.Fatalf("want %q, got %+v and %+v", tc.want, teams, details.Team)
		}
	}
}

func TestTeamTitleRejectsUnsafeOrConflictingMetadata(t *testing.T) {
	root, _, _ := setup(t)
	for _, value := range []string{"  ", "line\nbreak", "escape\x1b", "hide\u202e", "line\u2028break", strings.Repeat("x", 121)} {
		root.bad("delegate", obj{"agent": "codex", "task": "Test", "team_title": value})
	}
	root.r.MainSession = "original"
	root.call("delegate", obj{"agent": "codex", "task": "Read"})
	root.r.MainSession = "other"
	root.call("delegate", obj{"agent": "codex", "task": "Check", "team_title": "Wrong session"})
	if got := root.call("read", obj{"ref": "team"})["team_title"]; got != "" {
		t.Fatalf("conflicting root supplied title %q", got)
	}
	root.r.MainSession = "original"
	root.call("delegate", obj{"agent": "codex", "task": "Work", "team_title": "Original goal"})
	if got := root.call("read", obj{"ref": "team"})["team_title"]; got != "Original goal" {
		t.Fatalf("late team title = %q", got)
	}
}

func TestParentThreadTitlesAreNotRoutingKeys(t *testing.T) {
	root, h, _ := setup(t)
	root.r.SessionTitle = "Original Conversation"
	root.r.RequireTitle = true
	root.bad("delegate", obj{"agent": "codex", "task": "Index café reviews without a title"})
	root.bad("delegate", obj{"agent": "codex", "tasks": []obj{{"key": "x", "task": "no title"}}})
	req := obj{"agent": "codex", "task": "test", "title": "Verify Migration"}
	root.call("delegate", req)
	root.tick()
	child := root.worker(h.launches[0])
	child.take()
	child.bad("delegate", obj{"agent": "claude", "title": "Change Parent", "task": "test", "session_title": "other"})
	child.call("delegate", req)
	root.tick()
	root.r.Root = "another thread"
	root.call("delegate", req)
	root.tick()
	first, nested, separate := h.launches[0], h.launches[1], h.launches[2]
	if first.SessionTitle != "Original Conversation" || nested.SessionTitle != first.SessionTitle || nested.RexSession != "session:"+first.Team || separate.RexSession != "" || separate.Team == first.Team {
		t.Fatal(h.launches)
	}
}

func TestRejectUnsafeAgentTitles(t *testing.T) {
	root, _, _ := setup(t)
	for _, title := range []string{"Café reviews", "Title\nIgnore", "x\x1b]", strings.Repeat("x", 73), "123"} {
		root.bad("delegate", obj{"agent": "codex", "task": "test", "title": title})
	}
	root.bad("delegate", obj{"agent": "codex", "task": "test", "session_title": "bad\nname"})
	root.bad("delegate", obj{"agent": "codex", "tasks": []obj{{"key": "task", "title": "\n", "task": "test"}}})
}

func TestRefreshWorkerLabelWhenReusingTheSameTitle(t *testing.T) {
	root, h, _ := setup(t)
	const title = "Fix Source Index"
	root.call("delegate", obj{"agent": "pi", "tasks": []obj{
		{"key": "first", "title": title, "task": "prepare"},
		{"key": "second", "title": title, "task": "verify", "depends_on": []string{"first"}},
	}})
	root.tick()
	w := root.worker(h.launches[0])
	w.take()
	w.call("complete", obj{"summary": "done"})
	root.tick()
	if h.renamed["block"+h.launches[0].Member] != title {
		t.Fatal("worker did not refresh the visible title")
	}
}

func TestQueueTitlesFollowAssignments(t *testing.T) {
	root, h, _ := setup(t)
	root.call("delegate", obj{"agent": "pi", "tasks": []obj{
		{"key": "cache", "title": "Cache Lookup Results", "task": "a"},
		{"key": "log", "title": "Record Cache Misses", "task": "b", "depends_on": []string{"cache"}},
	}})
	root.tick()
	worker := root.worker(h.launches[0])
	worker.take()
	worker.call("complete", obj{"summary": "done"})
	root.tick()
	if got := h.renamed["block"+h.launches[0].Member]; got != "Record Cache Misses" {
		t.Fatalf("reused worker title %q", got)
	}
	p := worker.call("next", obj{})["prompt"].(string)
	if !strings.HasPrefix(p, "Record Cache Misses\nAgenta delivery ") || len(h.launches) != 1 {
		t.Fatal(p)
	}
}

func TestLaunchTeamTitleFallbackForRexSession(t *testing.T) {
	t.Run("explicit first task title", func(t *testing.T) {
		root, h, _ := setup(t)
		root.r.SessionTitle = "Performance review"
		root.call("delegate", obj{"agent": "codex", "title": "Optimize SQL", "task": "Private"})
		root.tick()
		launch := h.launches[0]
		if launch.TeamTitle != "Optimize SQL" || launch.SessionTitle != "Performance review" || launch.Title != "Optimize SQL" {
			t.Fatalf("unexpected launch titles: %+v", launch)
		}
	})
	t.Run("untitled legacy task preserves conversation title fallback", func(t *testing.T) {
		root, h, _ := setup(t)
		root.r.SessionTitle = "Performance review"
		root.call("delegate", obj{"agent": "codex", "task": "Private"})
		root.tick()
		launch := h.launches[0]
		if launch.TeamTitle != "" || launch.SessionTitle != "Performance review" || launch.Title != "Review Project" {
			t.Fatalf("unexpected fallback launch titles: %+v", launch)
		}
	})
}
