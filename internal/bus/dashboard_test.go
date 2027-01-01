package bus

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
)

func TestDashboardMainSessionUsesStableRootIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, root, want string
	}{
		{"host conversation", "thread:018f354f-6714-7450-836f-09fd8daabd82", "018f354f-6714-7450-836f-09fd8daabd82"},
		{"named CLI session", "session:review-one", "review-one"},
		{"Rex origin", "rex:block:source", "block:source"},
		{"workspace only", "workspace", ""},

		{"empty identity", "session:", ""},
		{"control sequences", "thread:invalid\x1b[0m", ""},
		{"oversized identity", "thread:" + strings.Repeat("x", 121), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, host, _ := setup(t)
			root.r.Root = tc.root
			root.call("delegate", obj{"agent": "codex", "task": "Inspect the log"})
			root.tick()

			summaries, err := root.b.ListDashboard(t.Context())
			if err != nil || len(summaries) != 1 {
				t.Fatalf("team list = %+v, %v", summaries, err)
			}
			snapshot := dashboardSnapshot(t, root.b, host.launches[0].Team)
			for _, team := range []board.Summary{summaries[0], snapshot.Team} {
				if team.MainSession != tc.want {
					t.Errorf("main_session = %q, want %q", team.MainSession, tc.want)
				}
			}
		})
	}
}

func TestDashboardMainIdentityOnlyRecordsRootMetadata(t *testing.T) {
	root, host, path := setup(t)
	root.r.Root = "workspace"
	root.call("delegate", obj{"agent": "codex", "task": "Read old records"})
	root.tick()
	launch := host.launches[0]

	worker := root.worker(launch)
	worker.r.Root = "thread:wrong"
	worker.r.MainSession = "worker-session"
	worker.r.MainAgent = "codex"
	worker.call("read", obj{"ref": "self"})
	legacy := dashboardSnapshot(t, root.b, launch.Team).Team
	if legacy.MainAgent != "" || legacy.MainSession != "" {
		t.Fatalf("worker supplied main identity: %q, %q", legacy.MainAgent, legacy.MainSession)
	}

	root.r.MainAgent, root.r.MainSession = "claude", "native-session-id"
	root.r.SessionTitle = "Review the dashboard"
	root.call("read", obj{"ref": "self"})
	root.r.MainAgent, root.r.MainSession = "codex", "unrelated"
	root.call("read", obj{"ref": "self"})
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path, host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })

	summaries, err := restarted.ListDashboard(t.Context())
	if err != nil || len(summaries) != 1 {
		t.Fatalf("team list = %+v, %v", summaries, err)
	}
	snap := dashboardSnapshot(t, restarted, launch.Team)
	for _, team := range []board.Summary{summaries[0], snap.Team} {
		if team.MainAgent != "claude" || team.MainSession != "native-session-id" || team.Title != root.r.SessionTitle {
			t.Fatalf("main identity was not preserved: %+v", team)
		}
		if team.Session != "session:"+launch.Team {
			t.Fatalf("Rex navigation session = %q", team.Session)
		}
	}
}

func TestDashboardMainIdentityRejectsConflictingPartialUpdate(t *testing.T) {
	root, host, _ := setup(t)
	root.r.Root = "session:label"
	root.r.MainAgent = "codex\x1b[0m"
	root.r.MainSession = "native-session"
	root.call("delegate", obj{"agent": "codex", "task": "Check the label"})
	root.tick()
	root.r.MainAgent, root.r.MainSession = "claude", "some-other-session"
	root.r.SessionTitle = "Wrong conversation"
	root.call("read", obj{"ref": "self"})
	root.r.SessionTitle = ""
	root.call("delegate", obj{"agent": "codex", "task": "Check again", "session_title": "Unrelated fallback"})
	team := dashboardSnapshot(t, root.b, host.launches[0].Team).Team
	if team.MainAgent != "" || team.MainSession != "native-session" || team.Title != "" {
		t.Fatalf("conflicting identity caused an update: %q, %q, %q", team.MainAgent, team.MainSession, team.Title)
	}
}

func TestDashboardNativeSessionTakesPrecedenceOverLocalFallback(t *testing.T) {
	for _, key := range []string{"rex:block:root", "session:project"} {
		t.Run(key, func(t *testing.T) {
			root, host, _ := setup(t)
			root.r.Root = key
			root.call("read", obj{"ref": "self"})
			root.r.MainAgent, root.r.MainSession = "Pi", "native-id"
			root.call("delegate", obj{"agent": "codex", "task": "Investigate"})
			root.tick()
			root.r.MainAgent, root.r.MainSession = "", ""
			root.call("delegate", obj{"agent": "codex", "task": "Report", "session_title": "Main conversation"})
			got := dashboardSnapshot(t, root.b, host.launches[0].Team).Team
			if got.MainAgent != "Pi" || got.MainSession != "native-id" || got.Title != "Main conversation" {
				t.Fatalf("native identity lost after plain CLI call: %+v", got)
			}
		})
	}
}

func TestDashboardSnapshotUsesTeamStateAndPersistsHistory(t *testing.T) {
	root, host, path := setup(t)
	root.r.Anchor = "block:origin"
	root.r.SessionTitle = "Dashboard team"
	empty := root
	empty.r.Root = "no-tasks"
	empty.call("read", obj{"ref": "self"})

	tasks := make([]obj, 31)
	for i := range tasks {
		tasks[i] = obj{"key": fmt.Sprintf("t%d", i), "task": fmt.Sprintf("Check part %d", i)}
		if i > 0 {
			tasks[i]["depends_on"] = []string{"t0"}
		}
	}
	root.call("delegate", obj{"agent": "codex", "tasks": tasks})
	root.tick()
	if len(host.launches) != 1 {
		t.Fatalf("launch count = %d", len(host.launches))
	}
	launch := host.launches[0]
	summary, err := root.b.ListDashboard(context.Background())
	if err != nil || len(summary) != 1 {
		t.Fatalf("team list = %+v, %v", summary, err)
	}
	if got := summary[0]; got.Title != root.r.SessionTitle || got.Origin != root.r.Anchor || got.Session != "session:"+launch.Team || got.Total != 31 || got.Version == 0 {
		t.Fatalf("summary = %+v", got)
	}
	snapshot := dashboardSnapshot(t, root.b, launch.Team)
	if len(snapshot.Tasks) != 31 || len(snapshot.Workers) != 1 || snapshot.Tasks[0].State != "assigned" || snapshot.Tasks[0].Created == 0 || snapshot.Tasks[0].Assigned == 0 || snapshot.Tasks[0].Started != 0 {
		t.Fatalf("task or worker projection missing: %+v, %+v", snapshot.Tasks[0], snapshot.Workers)
	}
	if got := snapshot.Tasks[30].WaitingFor; len(got) != 1 || got[0] != launch.Task {
		t.Fatalf("waiting dependencies = %v", got)
	}
	worker := root.worker(launch)
	worker.take()
	running := dashboardSnapshot(t, root.b, launch.Team)
	if running.Team.Running != 1 || running.Tasks[0].Started == 0 || running.Workers[0].Active != launch.Task {
		t.Fatalf("running projection = %+v %+v %+v", running.Team, running.Tasks[0], running.Workers[0])
	}
	worker.call("complete", obj{"summary": "first result"})
	running = dashboardSnapshot(t, root.b, launch.Team)
	if running.Team.Done != 1 || running.Tasks[0].Finished == 0 || len(running.Tasks[30].WaitingFor) != 0 || running.Workers[0].Completed != 1 {
		t.Fatalf("completion projection = %+v %+v %+v", running.Team, running.Tasks[0], running.Workers[0])
	}
	workerID := launch.Member
	root.call("send", obj{"to": workerID, "task": launch.Task, "text": "private question text"})
	running = dashboardSnapshot(t, root.b, launch.Team)
	if len(running.Events) == 0 {
		t.Fatal("missing events")
	}
	foundQuestion := false
	for _, event := range running.Events {
		if event.Kind == "message.question" {
			foundQuestion = true
			if event.Text != "" || event.Task != launch.Task {
				t.Fatalf("question leaked text or lost its task link: %+v", event)
			}
		}
	}
	if !foundQuestion {
		t.Fatalf("missing question event: %+v", running.Events)
	}
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path, host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	persisted := dashboardSnapshot(t, restarted, launch.Team)
	if persisted.Team.Created != running.Team.Created || persisted.Team.Version < running.Team.Version || persisted.Tasks[0].Finished != running.Tasks[0].Finished || len(persisted.Events) < len(running.Events) {
		t.Fatalf("dashboard data lost on restart: %+v", persisted.Team)
	}
}

func TestDashboardWatchWakesWithoutNewMessageAndIgnoresOtherTeams(t *testing.T) {
	root, host, _ := setup(t)
	root.call("delegate", obj{"agent": "codex", "task": "first"})
	root.tick()
	launch := host.launches[0]
	before := dashboardSnapshot(t, root.b, launch.Team)

	type observation struct {
		data board.Snapshot
		err  error
	}
	done := make(chan observation, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		snapshot, err := root.b.WatchDashboard(ctx, launch.Team, "", before.Team.Version, time.Second)
		done <- observation{snapshot, err}
	}()
	other := root
	other.r.Root = "other"
	other.call("delegate", obj{"agent": "codex", "task": "second"})
	select {
	case v := <-done:
		t.Fatalf("watch returned after another team's update: %+v", v)
	case <-time.After(25 * time.Millisecond):
	}
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": "main", "turn": "provider-turn", "text": launch.Prompt})
	select {
	case v := <-done:
		if v.err != nil || v.data.Team.Version <= before.Team.Version || !v.data.Workers[0].Busy {
			t.Fatalf("watch = %+v", v)
		}
	case <-time.After(900 * time.Millisecond):
		t.Fatal("watch did not return promptly")
	}
	cancel()
	if _, err := root.b.WatchDashboard(ctx, launch.Team, "", 0, time.Second); err == nil {
		t.Fatal("watch accepted a canceled context")
	}
	if _, err := root.b.WatchDashboard(context.Background(), "missing", "", 0, 0); err == nil {
		t.Fatal("watch accepted a nonexistent team")
	}
	summary, err := root.b.ListDashboard(context.Background())
	if err != nil || len(summary) != 2 {
		t.Fatalf("team list = %+v, %v", summary, err)
	}
}

func TestDashboardWriteProgressTracksReviewAndRebase(t *testing.T) {
	root, host, _ := integrationSetup(t)
	root.call("delegate", obj{
		"agent": "codex", "mode": "write", "review": true, "plan_ref": root.approved("approved"),
		"tasks": []obj{{"key": "first", "task": "ship it"}, {"key": "second", "task": "omit this"}},
	})
	root.tick()
	launch := host.launches[0]
	before := dashboardSnapshot(t, root.b, launch.Team)
	root.call("cancel", obj{"task": before.Tasks[1].ID})
	worker := assignedWriter(root, launch)
	worker.call("complete", obj{"summary": "verified candidate"})
	pendingReview := dashboardSnapshot(t, root.b, launch.Team)
	if task := pendingReview.Tasks[0]; task.State != "review" || task.Finished != 0 || task.Commit == "" {
		t.Fatalf("review = %+v", task)
	}
	if rate, eligible := pendingReview.Team.Progress(); rate != 0 || eligible != 1 || pendingReview.Team.Cancelled != 1 {
		t.Fatalf("progress = %d%% of %d, summary %+v", rate, eligible, pendingReview.Team)
	}
	root.call("accept", obj{"task": launch.Task})
	pending := dashboardSnapshot(t, root.b, launch.Team)
	if task := pending.Tasks[0]; task.State != "pending_integration" || task.Finished != 0 || pending.Team.Finished != 0 {
		t.Fatalf("pending = %+v, team %+v", task, pending.Team)
	}
	root.tick()
	done := dashboardSnapshot(t, root.b, launch.Team)
	if task := done.Tasks[0]; task.State != "done" || task.Finished == 0 || task.Commit != "rebased-commit-"+launch.Member || done.Team.Finished == 0 {
		t.Fatalf("done = %+v, team %+v", task, done.Team)
	}
	if rate, eligible := done.Team.Progress(); rate != 100 || eligible != 1 {
		t.Fatalf("progress = %d%% of %d", rate, eligible)
	}
}

type fastExitDashboardHost struct {
	*fakeHost
	root client
}

func (h fastExitDashboardHost) Start(ctx context.Context, l Launch) (string, string, error) {
	h.root.worker(l).call("offline", nil)
	return h.fakeHost.Start(ctx, l)
}

func TestDashboardKeepsExitedWorkerPane(t *testing.T) {
	root, h, _ := setup(t)
	root.b.host = fastExitDashboardHost{h, root}
	root.call("delegate", obj{"agent": "pi", "task": "Check project"})
	root.tick()
	launch := h.launches[0]
	s := dashboardSnapshot(t, root.b, launch.Team)
	if s.Workers[0].Online || s.Workers[0].Block != "block"+launch.Member || s.Team.Blocked != 1 {
		t.Fatalf("lost exited pane: %+v", s.Workers[0])
	}
}

func TestDashboardStaleResultNeedsRefresh(t *testing.T) {
	root, h, _ := setup(t)
	root.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "x", "task": "first"}, {"key": "y", "task": "next", "depends_on": []string{"x"}}}})
	root.tick()
	launch := h.launches[0]
	worker := root.worker(launch)
	worker.take()
	worker.call("complete", obj{"summary": "first"})
	root.tick()
	next := worker.take()
	old := worker.call("complete", obj{"delivery": next["id"], "summary": "old result"})
	root.call("publish", obj{"task": launch.Task, "text": "changed"})
	s := dashboardSnapshot(t, root.b, launch.Team)
	if !s.Tasks[1].Hold || s.Team.Done != 1 || s.Team.Blocked != 1 || s.Team.Finished != 0 || s.Workers[0].Completed != 1 {
		t.Errorf("stale task counted as complete: %+v", s.Team)
	}
	root.call("refresh", obj{"task": next["task"]})
	q := obj{"batch": next["batch"]}
	if got := root.call("collect", q); strings.Contains(asJSON(got), "old result") {
		t.Fatalf("obsolete result collected: %v", got)
	}
	root.bad("ack", obj{"batch": next["batch"], "ref": old["ref"]})
	if got := readFullPlan(root, old["ref"]); got != "old result" {
		t.Fatal(got)
	}
	s = dashboardSnapshot(t, root.b, launch.Team)
	if s.Tasks[1].Result != "" || s.Tasks[1].Started != 0 || s.Tasks[1].Finished != 0 {
		t.Fatalf("obsolete result carried over: %+v", s.Tasks[1])
	}
}

func TestDashboardLegacyTaskTimesRemainUnknown(t *testing.T) {
	root, host, path := setup(t)
	root.call("delegate", obj{"agent": "codex", "task": "existing assignment"})
	root.tick()
	launch := host.launches[0]
	worker := root.worker(launch)
	worker.take()
	// Remove dashboard-specific fields as they would be absent on upgrade.
	_, err := root.b.db.Exec(`UPDATE teams SET state=json_remove(CAST(state AS TEXT),
		'$.DashboardVersion', '$.DashboardCreated', '$.DashboardUpdated', '$.DashboardFinished',
		'$.Tasks[0].DashboardCreated', '$.Tasks[0].DashboardAssigned', '$.Tasks[0].DashboardStarted',
		'$.Members[1].DashboardUpdated') WHERE id=?`, launch.Team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.b.db.Exec("DROP TABLE dashboard_events"); err != nil {
		t.Fatal(err)
	}
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path, host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	worker.b = restarted
	old := dashboardSnapshot(t, restarted, launch.Team)
	j := old.Tasks[0]
	if j.State != "running" || j.Created != 0 || j.Assigned != 0 || j.Started != 0 || old.Team.Created != 0 || len(old.Events) != 0 {
		t.Fatalf("invented legacy times or events: %+v, %+v", old.Team, j)
	}
	worker.call("complete", obj{"summary": "completed after upgrade"})
	next := dashboardSnapshot(t, restarted, launch.Team)
	j = next.Tasks[0]
	if j.Finished == 0 || j.Started != 0 || next.Team.Created != 0 || next.Team.Version <= old.Team.Version {
		t.Fatalf("transition after upgrade = %+v, %+v", next.Team, j)
	}
}

func dashboardSnapshot(t *testing.T, b *Broker, teamID string) board.Snapshot {
	t.Helper()
	snapshot, err := b.WatchDashboard(context.Background(), teamID, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestDashboardSnapshotExposesPlanRefVersionAndPath(t *testing.T) {
	root, host, _ := setup(t)
	v1 := root.call("plan.create", obj{"draft_id": root.draft("# Plan v1\n\nImplement step one.\n")})
	ref1 := v1["plan_ref"].(string)
	planID := v1["plan_id"].(string)
	root.call("plan.approve", obj{"plan_ref": ref1})
	root.call("delegate", obj{
		"title": "Apply plan v1", "agent": "codex", "mode": "write", "plan_ref": ref1, "task": "Execute v1",
	})
	root.call("delegate", obj{
		"title": "Inspect codebase", "agent": "codex", "mode": "read", "task": "Read without plan",
	})
	v2 := root.call("plan.revise", obj{"plan_ref": ref1, "draft_id": root.draft("# Plan v2\n\nUpdated implementation.\n")})
	ref2 := v2["plan_ref"].(string)
	root.call("plan.approve", obj{"plan_ref": ref2})
	root.call("delegate", obj{
		"title": "Apply plan v2", "agent": "codex", "mode": "write", "plan_ref": ref2, "task": "Execute v2",
	})
	root.tick()

	teamID := host.launches[0].Team
	home := root.b.home
	snap := dashboardSnapshot(t, root.b, teamID)
	byTitle := make(map[string]board.Task, len(snap.Tasks))
	for _, task := range snap.Tasks {
		byTitle[task.Title] = task
	}
	wantV1 := filepath.Join(home, "plans", teamID, planID, "v1", "plan.md")
	if got := byTitle["Apply plan v1"]; got.PlanRef != ref1 || got.PlanVersion != 1 || got.PlanPath != wantV1 {
		t.Fatalf("write-one plan = (%q, %d, %q), want (%q, 1, %q)", got.PlanRef, got.PlanVersion, got.PlanPath, ref1, wantV1)
	}
	wantV2 := filepath.Join(home, "plans", teamID, planID, "v2", "plan.md")
	if got := byTitle["Apply plan v2"]; got.PlanRef != ref2 || got.PlanVersion != 2 || got.PlanPath != wantV2 {
		t.Fatalf("write-two plan = (%q, %d, %q), want (%q, 2, %q)", got.PlanRef, got.PlanVersion, got.PlanPath, ref2, wantV2)
	}
	if got := byTitle["Inspect codebase"]; got.PlanRef != "" || got.PlanVersion != 0 || got.PlanPath != "" {
		t.Fatalf("read-only task unexpectedly had plan metadata: %+v", got)
	}
}

func TestDashboardDiscussionProjection(t *testing.T) {
	root, host, _ := setupDiscussion(t)
	started := root.call("discuss.start", obj{
		"team_title": "Cache Debate",
		"title":      "Cache Strategy Debate",
		"topic":      "Compare write-through and invalidation.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "arch", "agent": "pi", "focus": "Simplicity"},
			{"key": "backend", "agent": "pi", "focus": "Consistency"},
		},
	})
	teamID := started["team"].(string)
	discID := started["discussion"].(string)

	summaries, err := root.b.ListDashboard(t.Context())
	if err != nil || len(summaries) != 1 || summaries[0].Discussions != 1 || summaries[0].ActiveDiscussions != 1 || !summaries[0].Active() {
		t.Fatalf("unexpected discussion team summary: %+v, %v", summaries, err)
	}
	snap := dashboardSnapshot(t, root.b, teamID)
	if len(snap.Discussions) != 1 || snap.Discussions[0].ID != discID || snap.Discussions[0].State != "running" {
		t.Fatalf("unexpected discussion snapshot: %+v", snap.Discussions)
	}
	root.tick()
	for _, l := range host.launches {
		w := root.worker(l)
		ev := w.take()
		// While worker is running, dashboard snapshot projects live turn state "running".
		midSnap := dashboardSnapshot(t, root.b, teamID)
		sawRunning := false
		for _, turn := range midSnap.Discussions[0].Rounds[0].Turns {
			if turn.Task == ev["task"] && turn.State == "running" {
				sawRunning = true
			}
		}
		if !sawRunning {
			t.Fatalf("expected live running turn state in snapshot: %+v", midSnap.Discussions[0].Rounds[0].Turns)
		}
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R1 position", "stance": "propose"})
	}
	root.tick()
	for _, l := range host.launches {
		w := root.worker(l)
		w.call("next", nil)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "Agreed", "stance": "agree"})
	}
	finalSnap := dashboardSnapshot(t, root.b, teamID)
	if finalSnap.Team.ActiveDiscussions != 0 || finalSnap.Discussions[0].State != "converged" || finalSnap.Discussions[0].SummaryRef == "" {
		t.Fatalf("expected converged discussion in snapshot: %+v", finalSnap.Discussions)
	}
	var sawSummary bool
	for _, doc := range finalSnap.Documents {
		if doc.Ref == finalSnap.Discussions[0].SummaryRef && doc.Kind == "discussion_summary" && doc.Discussion == discID {
			sawSummary = true
		}
	}
	if !sawSummary {
		t.Fatalf("summary document missing from dashboard documents: %+v", finalSnap.Documents)
	}
}

func TestDashboardSnapshotProjectsUnifiedChatStream(t *testing.T) {
	t.Run("delegate_and_peer_messages_chronological", func(t *testing.T) {
		root, host, _ := setup(t)
		root.r.MainAgent = "Codex"
		d1 := root.call("delegate", obj{
			"agent": "codex",
			"title": "Compare Storage Engines",
			"task":  "Compare SQLite WAL vs BoltDB for local queue state.",
		})
		teamID := d1["team"].(string)
		root.tick()
		l := host.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "session": "s1", "turn": "t1", "text": l.Prompt})
		ev1 := w.take()
		w.call("complete", obj{"delivery": ev1["id"], "summary": "SQLite WAL wins on concurrent reads."})
		w.call("event", obj{"kind": "stop", "session": "s1", "turn": "t1"})

		// Direct message + reply between Main and Worker.
		q := root.call("send", obj{"to": l.Member, "task": l.Task, "text": "What about write fsync latency?"})
		w.take()
		w.call("send", obj{"reply_to": q["id"], "text": "WAL normal sync keeps latency under 1ms."})

		// Follow-up delegate on same queue, currently running.
		root.call("delegate", obj{
			"queue": d1["queue"],
			"title": "Benchmark 10k Rows",
			"task":  "Estimate 10k row scan memory.",
		})
		root.tick()
		w.take()

		snap := dashboardSnapshot(t, root.b, teamID)
		var kinds []string
		for _, msg := range snap.Chat {
			kinds = append(kinds, msg.Kind)
		}
		for _, task := range snap.Tasks {
			scoped, err := root.b.WatchDashboard(t.Context(), teamID, task.ID, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			var expected, history []string
			for _, msg := range snap.Chat {
				if msg.TaskID == task.ID {
					expected = append(expected, msg.ID)
					if msg.Kind != "status" {
						history = append(history, msg.ID)
					}
				}
			}
			var got []string
			for _, msg := range scoped.Chat {
				got = append(got, msg.ID)
			}
			if !slices.Equal(expected, got) || scoped.ChatTotal != len(history) || scoped.ChatStatusTotal != len(expected)-len(history) {
				t.Fatalf("scope %s: %v vs %v", task.ID, got, expected)
			}
			for size := 1; size <= len(history)+1; size++ {
				ids := []string{}
				cursor := ""
				for {
					page, err := root.b.ReadDashboardChatPage(t.Context(), teamID, task.ID, cursor, "", size)
					if err != nil || page.Total != len(history) || page.TaskID != task.ID {
						t.Fatalf("page %+v %v", page, err)
					}
					for _, msg := range slices.Backward(page.Messages) {
						ids = append(ids, msg.ID)
					}
					if !page.HasMore {
						break
					}
					if page.Cursor == "" || len(ids) >= len(history) {
						t.Fatal("invalid cursor")
					}
					cursor = page.Cursor
				}
				slices.Reverse(ids)
				if !slices.Equal(history, ids) {
					t.Fatalf("page size %d: %v vs %v", size, history, ids)
				}
			}
		}
		wantKinds := []string{"assign", "result", "message", "reply", "assign", "status"}
		if strings.Join(kinds, ",") != strings.Join(wantKinds, ",") {
			t.Fatalf("unexpected chat sequence %v, want %v; chat=%+v", kinds, wantKinds, snap.Chat)
		}
		if snap.Chat[0].SenderName != "Codex" || snap.Chat[0].DocRef == "" || !strings.Contains(snap.Chat[0].Summary, "Compare SQLite WAL") {
			t.Fatalf("unexpected first assign message: %+v", snap.Chat[0])
		}
		if snap.Chat[1].DocRef == "" || !strings.Contains(snap.Chat[1].Summary, "SQLite WAL wins") {
			t.Fatalf("unexpected first result message: %+v", snap.Chat[1])
		}
		if !strings.Contains(snap.Chat[2].Summary, "fsync latency") || !strings.Contains(snap.Chat[3].Summary, "under 1ms") {
			t.Fatalf("missing direct message/reply: %+v / %+v", snap.Chat[2], snap.Chat[3])
		}
		if snap.Chat[5].Kind != "status" || snap.Chat[5].State != "running" {
			t.Fatalf("expected live running tail status, got %+v", snap.Chat[5])
		}
	})

	t.Run("one_on_one_discussion_projects_topic_turns_guidance_without_boilerplate", func(t *testing.T) {
		root, host, _ := setupDiscussion(t)
		started := root.call("discuss.start", obj{
			"title":      "Cache Strategy Chat",
			"topic":      "Should we add an in-memory LRU cache?",
			"max_rounds": 3,
			"participants": []obj{
				{"key": "partner", "agent": "pi", "focus": "Memory bounds"},
			},
		})
		teamID := started["team"].(string)
		discID := started["discussion"].(string)
		root.tick()
		w := root.worker(host.launches[0])
		ev1 := w.take()
		confirmAllRequired(w, ev1)
		w.call("complete", obj{"delivery": ev1["id"], "summary": "Propose 32 MiB byte-bounded LRU", "stance": "propose"})

		// In awaiting_reply state: topic -> result -> awaiting_reply status (NO boilerplate task.assign).
		snap1 := dashboardSnapshot(t, root.b, teamID)
		var kinds1 []string
		for _, msg := range snap1.Chat {
			kinds1 = append(kinds1, msg.Kind)
		}
		if strings.Join(kinds1, ",") != "topic,result,status" {
			t.Fatalf("unexpected 1v1 awaiting_reply chat kinds %v: %+v", kinds1, snap1.Chat)
		}
		if snap1.Chat[1].Stance != "propose" || snap1.Chat[1].DocRef == "" || snap1.Chat[1].DiscussionID != discID {
			t.Fatalf("unexpected discussion turn chat item: %+v", snap1.Chat[1])
		}
		if snap1.Chat[2].State != "awaiting_reply" {
			t.Fatalf("expected awaiting_reply tail status, got %+v", snap1.Chat[2])
		}

		// Continue with guidance -> topic -> R1 result -> guidance -> live R2 status.
		root.call("discuss.continue", obj{"discussion": discID, "guidance": "What eviction key should we use?"})
		root.tick()
		snap2 := dashboardSnapshot(t, root.b, teamID)
		var kinds2 []string
		for _, msg := range snap2.Chat {
			kinds2 = append(kinds2, msg.Kind)
		}
		if strings.Join(kinds2, ",") != "topic,result,guidance,status" {
			t.Fatalf("unexpected continued discussion chat kinds %v: %+v", kinds2, snap2.Chat)
		}
		if snap2.Chat[2].DocRef == "" || snap2.Chat[2].Round != 2 {
			t.Fatalf("unexpected guidance chat item: %+v", snap2.Chat[2])
		}
	})

	t.Run("long_direct_message_truncation_and_full_read_rpc", func(t *testing.T) {
		root, host, _ := setup(t)
		d1 := root.call("delegate", obj{"agent": "codex", "title": "Long Msg", "task": "Wait for details"})
		teamID := d1["team"].(string)
		root.tick()
		l := host.launches[0]
		longText := strings.Repeat("a", 9000) + "TAIL_MARKER_64K"
		sent := root.call("send", obj{"to": l.Member, "task": l.Task, "text": longText})
		msgID := sent["id"].(string)

		snap := dashboardSnapshot(t, root.b, teamID)
		var found *board.ChatMessage
		for i := range snap.Chat {
			if snap.Chat[i].ID == msgID {
				found = &snap.Chat[i]
				break
			}
		}
		if found == nil || !found.Truncated {
			t.Fatalf("expected truncated flag on >8KiB direct message, got %+v", found)
		}
		fullBody, err := root.b.ReadDashboardMessage(context.Background(), teamID, msgID)
		if err != nil || fullBody != longText || !strings.Contains(fullBody, "TAIL_MARKER_64K") {
			t.Fatalf("ReadDashboardMessage failed to return full body: err=%v len=%d", err, len(fullBody))
		}
	})

	t.Run("deduplicates_cancelled_assignments_and_preserves_causal_order", func(t *testing.T) {
		root, host, _ := setupDiscussion(t)
		started := root.call("discuss.start", obj{
			"title":      "Causal Order Check",
			"topic":      "Check same-second ordering between turn and direct message.",
			"max_rounds": 3,
			"participants": []obj{
				{"key": "partner", "agent": "pi"},
			},
		})
		teamID := started["team"].(string)
		root.tick()
		l := host.launches[0]
		w := root.worker(l)
		ev1 := w.take()
		confirmAllRequired(w, ev1)
		w.call("complete", obj{"delivery": ev1["id"], "summary": "Turn R1 finished", "stance": "propose"})

		// Immediately send a direct question in the same second AFTER R1 completed.
		q := root.call("send", obj{"to": l.Member, "text": "Same-second follow-up question"})

		snap := dashboardSnapshot(t, root.b, teamID)
		turnIdx, msgIdx := -1, -1
		for i, c := range snap.Chat {
			if c.Kind == "result" && strings.Contains(c.Summary, "Turn R1 finished") {
				turnIdx = i
			}
			if c.ID == q["id"].(string) {
				msgIdx = i
			}
		}
		if turnIdx < 0 || msgIdx < 0 || turnIdx >= msgIdx {
			t.Fatalf("same-second causal order inverted: turnIdx=%d msgIdx=%d chat=%+v", turnIdx, msgIdx, snap.Chat)
		}
	})

	t.Run("unified_chat_cap_reports_total_and_truncation", func(t *testing.T) {
		root, host, _ := setup(t)
		d1 := root.call("delegate", obj{"agent": "codex", "title": "Cap Test", "task": "Inspect"})
		teamID := d1["team"].(string)
		root.tick()
		l := host.launches[0]
		for i := range 505 {
			root.call("send", obj{"to": l.Member, "kind": "note", "text": fmt.Sprintf("note %03d", i)})
		}
		snap := dashboardSnapshot(t, root.b, teamID)
		if !snap.ChatTruncated || snap.ChatTotal != 506 {
			t.Fatalf("expected ChatTruncated=true ChatTotal=506, got truncated=%v total=%d", snap.ChatTruncated, snap.ChatTotal)
		}
		historyCount := 0
		for _, c := range snap.Chat {
			if c.Kind != "status" {
				historyCount++
			}
		}
		if historyCount != dashboardChatLimit {
			t.Fatalf("expected %d capped history items, got %d", dashboardChatLimit, historyCount)
		}
	})

	t.Run("deduplicates_review_and_result_and_preserves_plan_apply_and_review_prompts", func(t *testing.T) {
		root, host, _ := setup(t)
		draft1 := root.call("plan.prepare", obj{"title": "Plan V1"})
		dir1 := draft1["directory"].(string)
		for name, text := range map[string]string{
			"plan.md":            "# Plan V1\nInitial spec.",
			"sources/request.md": "Preserve audit trail.",
			"tasks/impl.md":      "---\nkey: impl\ntitle: Implement V1\nchecks:\n  - id: R1\n    source: request\n    requirement: Preserve audit\n    acceptance: Unit test\n---\nImplement V1.\n",
		} {
			if err := os.WriteFile(filepath.Join(dir1, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		p1 := root.call("plan.create", obj{"draft_id": draft1["draft_id"]})["plan_ref"].(string)
		root.call("plan.approve", obj{"plan_ref": p1})

		del := root.call("delegate", obj{
			"agent":    "codex",
			"mode":     "write",
			"plan_ref": p1,
			"task_key": "impl",
			"review":   true,
		})
		teamID := del["team"].(string)
		taskID := del["task"].(string)
		root.tick()
		l := host.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "session": "s-w1", "turn": "t1", "text": l.Prompt})
		ev1 := w.take()

		// Revise plan to v2 and apply to running task -> v1 assignment was cancelled & replaced by v2 assignment.
		draft2 := root.call("plan.prepare", obj{"title": "Plan V2"})
		dir2 := draft2["directory"].(string)
		for name, text := range map[string]string{
			"plan.md":            "# Plan V2\nUpdated spec.",
			"sources/request.md": "Preserve audit trail.",
			"tasks/impl.md":      "---\nkey: impl\ntitle: Implement V2\nchecks:\n  - id: R1\n    source: request\n    requirement: Preserve audit\n    acceptance: Unit test\n---\nImplement V2.\n",
		} {
			if err := os.WriteFile(filepath.Join(dir2, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		p2 := root.call("plan.revise", obj{"plan_ref": p1, "draft_id": draft2["draft_id"]})["plan_ref"].(string)
		root.call("plan.approve", obj{"plan_ref": p2})
		root.call("plan.apply", obj{"task": taskID, "plan_ref": p2})
		w.call("event", obj{"kind": "stop", "session": "s-w1", "turn": "t1"})
		root.tick()

		ev2 := w.take()
		confirmAllRequired(w, ev2)
		w.call("plan.check", obj{"delivery": ev2["id"], "assessment": "R1 checked against V2"})
		w.call("complete", obj{"delivery": ev2["id"], "summary": "Implemented V2", "evidence": obj{"R1": "tested"}})
		root.tick()

		// Independent reviewer launches with ReviewOf != "".
		var revLaunch Launch
		for _, cand := range host.launches {
			if cand.Task != taskID {
				revLaunch = cand
			}
		}
		if revLaunch.Task == "" {
			t.Fatal("expected independent reviewer launch")
		}
		wRev := root.worker(revLaunch)
		revEv := wRev.take()
		confirmAllRequired(wRev, revEv)
		wRev.call("complete", obj{"delivery": revEv["id"], "summary": "LGTM", "verdict": "pass", "evidence": obj{"R1": "verified"}})
		root.tick()

		// Accept write task -> integration emits task.result for the SAME result ref as task.review.
		root.call("accept", obj{"task": taskID})
		root.tick()

		snap := dashboardSnapshot(t, root.b, teamID)
		writeResults := 0
		var revAssign *board.ChatMessage
		for i := range snap.Chat {
			c := &snap.Chat[i]
			if c.Kind == "result" && c.TaskID == taskID {
				writeResults++
			}
			if c.Kind == "assign" && c.TaskID == revLaunch.Task {
				revAssign = c
			}
		}
		if writeResults != 1 {
			t.Fatalf("expected 1 deduplicated write result after review+integration, got %d; chat=%+v", writeResults, snap.Chat)
		}
		if revAssign == nil || revAssign.DocRef != "" || !strings.Contains(revAssign.Summary, "verified") {
			t.Fatalf("independent review assignment must keep review prompt without overwriting DocRef: %+v", revAssign)
		}
		// M7/M8: V1 was received by worker before plan.apply -> both V1 and V2 must be visible with distinct refs and titles.
		var v1Assign, v2Assign *board.ChatMessage
		for i := range snap.Chat {
			c := &snap.Chat[i]
			if c.Kind == "assign" && c.TaskID == taskID {
				if c.ID == ev1["id"].(string) {
					v1Assign = c
				}
				if c.ID == ev2["id"].(string) {
					v2Assign = c
				}
			}
		}
		if v1Assign == nil || v2Assign == nil {
			t.Fatalf("expected both received V1 and V2 assignments in chat, got v1=%+v v2=%+v", v1Assign, v2Assign)
		}
		if v1Assign.DocRef == "" || v2Assign.DocRef == "" || v1Assign.DocRef == v2Assign.DocRef {
			t.Fatalf("expected distinct DocRefs for V1 and V2, got v1=%q v2=%q", v1Assign.DocRef, v2Assign.DocRef)
		}
		if !strings.Contains(v1Assign.Title, "Implement V1") || !strings.Contains(v2Assign.Title, "Implement V2") {
			t.Fatalf("expected original titles preserved for V1/V2, got v1=%q v2=%q", v1Assign.Title, v2Assign.Title)
		}
	})

	t.Run("preserves_received_assignment_on_block_fail_and_blocked_plan_apply", func(t *testing.T) {
		root, host, _ := setup(t)
		draft1 := root.call("plan.prepare", obj{"title": "Blocked V1"})
		dir1 := draft1["directory"].(string)
		for name, text := range map[string]string{
			"plan.md":            "# Blocked V1\nInitial spec.",
			"sources/request.md": "Keep V1 intact.",
			"tasks/impl.md":      "---\nkey: impl\ntitle: Blocked Task V1\nchecks:\n  - id: R1\n    source: request\n    requirement: Keep V1\n    acceptance: Test\n---\nWork V1.\n",
		} {
			if err := os.WriteFile(filepath.Join(dir1, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		p1 := root.call("plan.create", obj{"draft_id": draft1["draft_id"]})["plan_ref"].(string)
		root.call("plan.approve", obj{"plan_ref": p1})

		del := root.call("delegate", obj{
			"agent":    "codex",
			"mode":     "read",
			"plan_ref": p1,
			"task_key": "impl",
		})
		teamID := del["team"].(string)
		taskID := del["task"].(string)
		root.tick()
		w := root.worker(host.launches[0])
		ev1 := w.take()
		w.call("block", obj{"delivery": ev1["id"], "text": "Need updated spec"})

		snapBlocked := dashboardSnapshot(t, root.b, teamID)
		var v1Ref string
		for _, c := range snapBlocked.Chat {
			if c.Kind == "assign" && c.ID == ev1["id"].(string) {
				v1Ref = c.DocRef
			}
		}
		if v1Ref == "" {
			t.Fatalf("received assignment disappeared from chat after worker reported block: %+v", snapBlocked.Chat)
		}

		// Apply V2 while task is blocked (no new message emitted yet) -> V1 must keep its original V1 DocRef!
		draft2 := root.call("plan.prepare", obj{"title": "Blocked V2"})
		dir2 := draft2["directory"].(string)
		for name, text := range map[string]string{
			"plan.md":            "# Blocked V2\nUpdated spec.",
			"sources/request.md": "Keep V1 intact.",
			"tasks/impl.md":      "---\nkey: impl\ntitle: Blocked Task V2\nchecks:\n  - id: R1\n    source: request\n    requirement: Keep V1\n    acceptance: Test\n---\nWork V2.\n",
		} {
			if err := os.WriteFile(filepath.Join(dir2, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		p2 := root.call("plan.revise", obj{"plan_ref": p1, "draft_id": draft2["draft_id"]})["plan_ref"].(string)
		root.call("plan.approve", obj{"plan_ref": p2})
		root.call("plan.apply", obj{"task": taskID, "plan_ref": p2})

		snapAfterApply := dashboardSnapshot(t, root.b, teamID)
		var v1After *board.ChatMessage
		for i := range snapAfterApply.Chat {
			if snapAfterApply.Chat[i].ID == ev1["id"].(string) {
				v1After = &snapAfterApply.Chat[i]
			}
		}
		if v1After == nil || v1After.DocRef != v1Ref {
			t.Fatalf("plan.apply on blocked task must NOT overwrite V1 DocRef %q, got %+v", v1Ref, v1After)
		}
	})

	t.Run("paginates_mixed_history_without_gaps_or_duplicates_and_keeps_bodies_bounded", func(t *testing.T) {
		root, host, _ := setup(t)
		del := root.call("delegate", obj{"agent": "codex", "title": "Paginate", "task": "Inspect pagination"})
		teamID := del["team"].(string)
		root.tick()
		w := root.worker(host.launches[0])
		_ = w.take()

		// Insert 530 mixed messages (including large 32 KiB bodies in older history) plus 1 discussion topic.
		largePayload := strings.Repeat("LargeMessageBody0123456789abcdef", 1024) // 32 KiB
		for i := 0; i < 530; i++ {
			body := fmt.Sprintf("msg-%03d", i)
			if i < 20 {
				body = fmt.Sprintf("large-%02d-", i) + largePayload
			}
			root.call("send", obj{"to": host.launches[0].Member, "kind": "note", "text": body})
		}

		snap := dashboardSnapshot(t, root.b, teamID)
		if !snap.ChatTruncated || snap.ChatCursor == "" {
			t.Fatalf("expected truncated snapshot with cursor, got truncated=%v cursor=%q total=%d", snap.ChatTruncated, snap.ChatCursor, snap.ChatTotal)
		}
		if snap.ChatTotal < 531 {
			t.Fatalf("expected ChatTotal >= 531, got %d", snap.ChatTotal)
		}

		// The task assignment lies outside the latest team page.
		scoped, err := root.b.WatchDashboard(t.Context(), teamID, host.launches[0].Task, 0, 0)
		if err != nil || scoped.ChatTotal != 1 || scoped.ChatTruncated || len(scoped.Chat) == 0 || scoped.Chat[0].Kind != "assign" {
			t.Fatalf("old task: %+v %v", scoped.Chat, err)
		}
		// Walk every page backwards via ReadDashboardChatPage(before) and verify zero gaps and zero duplicates.
		var all []board.ChatMessage
		cursor := ""
		for pageNum := 0; pageNum < 20; pageNum++ {
			page, err := root.b.ReadDashboardChatPage(context.Background(), teamID, "", cursor, "", 120)
			if err != nil {
				t.Fatalf("page %d: %v", pageNum, err)
			}
			if len(page.Messages) == 0 {
				t.Fatalf("page %d unexpectedly empty", pageNum)
			}
			all = append(page.Messages, all...)
			if !page.HasMore {
				break
			}
			if page.Cursor == "" || page.Cursor == cursor {
				t.Fatalf("page %d did not advance cursor: %q", pageNum, page.Cursor)
			}
			cursor = page.Cursor
		}
		if len(all) != snap.ChatTotal {
			t.Fatalf("paginated count = %d, want ChatTotal = %d", len(all), snap.ChatTotal)
		}
		// Walk forward from oldest message using after cursor and verify exact match!
		var forward []board.ChatMessage
		forward = append(forward, all[0])
		afterCur := all[0].Cursor
		for pageNum := 0; pageNum < 20; pageNum++ {
			page, err := root.b.ReadDashboardChatPage(context.Background(), teamID, "", "", afterCur, 120)
			if err != nil {
				t.Fatalf("forward page %d: %v", pageNum, err)
			}
			forward = append(forward, page.Messages...)
			if !page.HasNewer {
				break
			}
			if page.NextCursor == "" || page.NextCursor == afterCur {
				t.Fatalf("forward page %d did not advance NextCursor: %q", pageNum, page.NextCursor)
			}
			afterCur = page.NextCursor
		}
		if len(forward) != len(all) {
			t.Fatalf("forward count = %d, want %d", len(forward), len(all))
		}
		for i := range all {
			if forward[i].ID != all[i].ID {
				t.Fatalf("forward mismatch at %d: %q vs %q", i, forward[i].ID, all[i].ID)
			}
		}
		seen := make(map[string]bool, len(all))
		for _, m := range all {
			if seen[m.ID] {
				t.Fatalf("duplicate message %q across pages", m.ID)
			}
			seen[m.ID] = true
			if len(m.Summary) > maxChatSummaryBytes {
				t.Fatalf("summary exceeded %d bytes: %d", maxChatSummaryBytes, len(m.Summary))
			}
		}
		// Verify large older message is flagged Truncated and readable in full.
		var largeID string
		for _, m := range all {
			if strings.HasPrefix(m.Summary, "large-00-") {
				if !m.Truncated {
					t.Fatalf("expected large message to be flagged Truncated: %+v", m)
				}
				largeID = m.ID
				break
			}
		}
		if largeID == "" {
			t.Fatal("missing large-00 message in paginated history")
		}
		full, err := root.b.ReadDashboardMessage(context.Background(), teamID, largeID)
		if err != nil || len(full) != len("large-00-")+len(largePayload) {
			t.Fatalf("ReadDashboardMessage len=%d err=%v", len(full), err)
		}
	})

	t.Run("dedup_preserves_original_timestamp_and_ordering_is_strictly_transitive", func(t *testing.T) {
		root, host, _ := setup(t)
		draft := root.call("plan.prepare", obj{"title": "Dedup Time Plan"})
		if err := os.WriteFile(filepath.Join(draft["directory"].(string), "plan.md"), []byte("# Dedup Time Plan\nKeep original review time."), 0600); err != nil {
			t.Fatal(err)
		}
		planRef := root.call("plan.create", obj{"draft_id": draft["draft_id"]})["plan_ref"].(string)
		root.call("plan.approve", obj{"plan_ref": planRef})
		del := root.call("delegate", obj{"agent": "codex", "mode": "write", "plan_ref": planRef, "review": true, "title": "Review Dedup Time", "task": "Make a change"})
		teamID := del["team"].(string)
		taskID := del["task"].(string)
		root.tick()
		w := root.worker(host.launches[0])
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "Write ready for review"})
		root.tick()

		// Capture review message seq and force distinct timestamps across review -> follow-up -> result.
		var reviewSeq int64
		if err := root.b.db.QueryRow(`SELECT seq FROM messages WHERE team=? AND task=? AND kind='task.review'`, teamID, taskID).Scan(&reviewSeq); err != nil {
			t.Fatal(err)
		}
		if _, err := root.b.db.Exec(`UPDATE messages SET created=1000 WHERE seq=?`, reviewSeq); err != nil {
			t.Fatal(err)
		}
		follow := root.call("send", obj{"to": host.launches[0].Member, "kind": "note", "text": "Follow-up between review and accept"})
		if _, err := root.b.db.Exec(`UPDATE messages SET created=1010 WHERE id=?`, follow["id"]); err != nil {
			t.Fatal(err)
		}
		root.call("accept", obj{"task": taskID})
		root.tick()
		if _, err := root.b.db.Exec(`UPDATE messages SET created=1020 WHERE team=? AND task=? AND kind='task.result'`, teamID, taskID); err != nil {
			t.Fatal(err)
		}

		snap := dashboardSnapshot(t, root.b, teamID)
		resIdx, followIdx := -1, -1
		for i, c := range snap.Chat {
			if c.Kind == "result" && c.TaskID == taskID {
				resIdx = i
			}
			if c.ID == follow["id"].(string) {
				followIdx = i
			}
		}
		if resIdx < 0 || followIdx < 0 || resIdx >= followIdx {
			t.Fatalf("expected deduplicated result before follow-up, got resIdx=%d followIdx=%d", resIdx, followIdx)
		}
		if snap.Chat[resIdx].Seq != reviewSeq || snap.Chat[resIdx].Time != 1000 {
			t.Fatalf("dedup must preserve original seq=%d time=1000, got seq=%d time=%d", reviewSeq, snap.Chat[resIdx].Seq, snap.Chat[resIdx].Time)
		}

		// Transitivity property check across mixed new causal entries, legacy entries, and skewed timestamps.
		keys := []chatSortEntry{
			{msg: board.ChatMessage{ID: "m1", Seq: 10, Time: 1000}, key: makeMessageSortKey(10, 1000, "m1")},
			{msg: board.ChatMessage{ID: "m2", Seq: 11, Time: 1010}, key: makeMessageSortKey(11, 1010, "m2")},
			{msg: board.ChatMessage{ID: "m3", Seq: 12, Time: 1005}, key: makeMessageSortKey(12, 1005, "m3")},
			{msg: board.ChatMessage{ID: "new_disc_1", Time: 1000}, key: makeDiscussionSortKey(10, 1, 1000, 1, 0, "new_disc_1")},
			{msg: board.ChatMessage{ID: "new_disc_2", Time: 1000}, key: makeDiscussionSortKey(10, 2, 1000, 25, 1, "new_disc_2")},
			{msg: board.ChatMessage{ID: "legacy_early", Time: 999}, key: makeLegacyDiscussionSortKey(0, 999, 1, 0, "legacy_early")},
			{msg: board.ChatMessage{ID: "legacy_mid", Time: 1005}, key: makeLegacyDiscussionSortKey(10, 1005, 25, 0, "legacy_mid")},
			{msg: board.ChatMessage{ID: "legacy_late", Time: 1015}, key: makeLegacyDiscussionSortKey(12, 1015, 35, 0, "legacy_late")},
		}
		for i := range keys {
			if compareChatSortKey(keys[i].key, keys[i].key) != 0 {
				t.Fatalf("irreflexive failure at %d", i)
			}
			for j := range keys {
				ij := compareChatSortKey(keys[i].key, keys[j].key)
				ji := compareChatSortKey(keys[j].key, keys[i].key)
				if ij != -ji {
					t.Fatalf("antisymmetry failure (%d,%d): %d vs %d", i, j, ij, ji)
				}
				for k := range keys {
					jk := compareChatSortKey(keys[j].key, keys[k].key)
					ik := compareChatSortKey(keys[i].key, keys[k].key)
					if ij <= 0 && jk <= 0 && ik > 0 {
						t.Fatalf("transitivity cycle (%d,%d,%d)", i, j, k)
					}
				}
			}
		}
	})

	t.Run("prioritizes_live_and_reply_needed_statuses_over_queued_and_failed_across_64_65_128_budget", func(t *testing.T) {
		for _, totalCount := range []int{64, 65, 128} {
			t.Run(fmt.Sprintf("statuses_%d", totalCount), func(t *testing.T) {
				root, host, _ := setup(t)
				// Create 1 running task, 1 failed task, 1 awaiting_reply 1v1 discussion,
				// and fill the rest with older waiting tasks so total statuses == totalCount.
				disc := root.call("discuss.start", obj{
					"title":      "Reply Needed 1v1",
					"topic":      "Check status priority",
					"max_rounds": 3,
					"participants": []obj{
						{"key": "partner", "agent": "codex"},
					},
				})
				teamID := disc["team"].(string)
				discID := disc["discussion"].(string)
				root.tick()
				wDisc := root.worker(host.launches[0])
				evDisc := wDisc.take()
				confirmAllRequired(wDisc, evDisc)
				wDisc.call("complete", obj{"delivery": evDisc["id"], "summary": "R1 reply", "stance": "propose"})
				root.tick()

				// Create one failed task and one running task + waiting tasks on a single worker queue.
				root.call("delegate", obj{"agent": "codex", "title": "Older Failed Task", "task": "Fail once"})
				root.tick()
				wFail := root.worker(host.launches[len(host.launches)-1])
				evFail := wFail.take()
				wFail.call("fail", obj{"delivery": evFail["id"], "text": "terminal failure"})

				runDel := root.call("delegate", obj{"agent": "codex", "title": "Active Working Task", "task": "Run now"})
				runTaskID := runDel["task"].(string)
				queue := runDel["queue"].(string)
				root.tick()
				wRun := root.worker(host.launches[len(host.launches)-1])
				_ = wRun.take()

				// Queue waiting tasks on the same busy worker queue to reach totalCount statuses:
				// 1 awaiting_reply + 1 failed + 1 running + (totalCount - 3) waiting.
				waitingNeeded := totalCount - 3
				for i := 0; i < waitingNeeded; i++ {
					root.call("delegate", obj{"queue": queue, "title": fmt.Sprintf("Queued %03d", i), "task": "Wait in queue"})
				}

				// Stamp older timestamps on waiting & failed tasks and newer timestamps on running & awaiting_reply!
				if err := root.b.update(context.Background(), teamID, func(tx *transaction) error {
					for _, j := range tx.Tasks {
						switch j.State {
						case "waiting":
							j.DashboardCreated = 1000
						case "failed":
							j.DashboardCreated = 1000
							j.DashboardStarted = 1001
						case "running":
							j.DashboardCreated = 2000
							j.DashboardStarted = 2005
						}
					}
					if d := tx.discussion(discID); d != nil {
						d.UpdatedAt = 2010
					}
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}

				snap := dashboardSnapshot(t, root.b, teamID)
				if snap.ChatStatusTotal != totalCount {
					t.Fatalf("ChatStatusTotal = %d, want %d", snap.ChatStatusTotal, totalCount)
				}
				var statuses []board.ChatMessage
				hasWorking, hasAwaitingReply, hasFailed := false, false, false
				for _, c := range snap.Chat {
					if c.Kind != "status" {
						continue
					}
					statuses = append(statuses, c)
					if c.TaskID == runTaskID && c.State == "running" {
						hasWorking = true
					}
					if c.DiscussionID == discID && c.State == discussionStateAwaitingReply {
						hasAwaitingReply = true
					}
					if c.State == "failed" {
						hasFailed = true
					}
				}
				wantReturned := min(totalCount, maxChatStatusRows)
				if len(statuses) != wantReturned {
					t.Fatalf("returned statuses = %d, want %d", len(statuses), wantReturned)
				}
				if !hasWorking {
					t.Fatalf("newest running task was dropped from bounded %d status window", wantReturned)
				}
				if !hasAwaitingReply {
					t.Fatalf("newest awaiting_reply 1v1 discussion was dropped from bounded %d status window", wantReturned)
				}
				if totalCount > maxChatStatusRows && hasFailed {
					t.Fatalf("terminal failed task should be evicted before live/queued cards when overflowing (%d > 64)", totalCount)
				}
				// Verify chronological order of returned statuses.
				for i := 1; i < len(statuses); i++ {
					if statuses[i].Time < statuses[i-1].Time {
						t.Fatalf("statuses out of chronological order at %d: %d < %d", i, statuses[i].Time, statuses[i-1].Time)
					}
				}
			})
		}
	})
}
