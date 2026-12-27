package bus

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
)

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
	worker.call("complete", obj{"text": "first result"})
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
		snapshot, err := root.b.WatchDashboard(ctx, launch.Team, before.Team.Version, time.Second)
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
	worker.call("event", obj{"kind": "start", "turn": "provider-turn"})
	select {
	case v := <-done:
		if v.err != nil || v.data.Team.Version <= before.Team.Version || !v.data.Workers[0].Busy {
			t.Fatalf("watch = %+v", v)
		}
	case <-time.After(900 * time.Millisecond):
		t.Fatal("watch did not return promptly")
	}
	cancel()
	if _, err := root.b.WatchDashboard(ctx, launch.Team, 0, time.Second); err == nil {
		t.Fatal("watch accepted a canceled context")
	}
	if _, err := root.b.WatchDashboard(context.Background(), "missing", 0, 0); err == nil {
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
		"agent": "codex", "mode": "write", "review": true, "plan": "approved",
		"tasks": []obj{{"key": "first", "task": "ship it"}, {"key": "second", "task": "omit this"}},
	})
	root.tick()
	launch := host.launches[0]
	before := dashboardSnapshot(t, root.b, launch.Team)
	root.call("cancel", obj{"task": before.Tasks[1].ID})
	worker := assignedWriter(root, launch)
	worker.call("complete", obj{"text": "verified candidate"})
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
	worker.call("complete", obj{"text": "first"})
	root.tick()
	next := worker.take()
	worker.call("complete", obj{"text": "old result"})
	root.call("publish", obj{"task": launch.Task, "text": "changed"})
	s := dashboardSnapshot(t, root.b, launch.Team)
	if !s.Tasks[1].Hold || s.Team.Done != 1 || s.Team.Blocked != 1 || s.Team.Finished != 0 || s.Workers[0].Completed != 1 {
		t.Errorf("stale task counted as complete: %+v", s.Team)
	}
	root.call("refresh", obj{"task": next["task"]})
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
	worker.call("complete", obj{"text": "completed after upgrade"})
	next := dashboardSnapshot(t, restarted, launch.Team)
	j = next.Tasks[0]
	if j.Finished == 0 || j.Started != 0 || next.Team.Created != 0 || next.Team.Version <= old.Team.Version {
		t.Fatalf("transition after upgrade = %+v, %+v", next.Team, j)
	}
}

func dashboardSnapshot(t *testing.T, b *Broker, teamID string) board.Snapshot {
	t.Helper()
	snapshot, err := b.WatchDashboard(context.Background(), teamID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
