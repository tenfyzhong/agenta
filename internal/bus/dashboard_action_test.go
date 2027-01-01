package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/board"
)

func TestDashboardTaskActionIsScopedAuditedAndIdempotent(t *testing.T) {
	root, _, _ := setup(t)
	a := root.call("delegate", obj{"agent": "codex", "task": "Inspect fixtures"})
	teamID, taskID := a["team"].(string), a["task"].(string)
	other := root
	other.r.Root = "s2"
	otherID := other.call("delegate", obj{"agent": "codex", "task": "Inspect another team"})["team"].(string)
	before := dashboardSnapshot(t, root.b, teamID)
	action := board.Action{
		Team: teamID, Target: taskID, Kind: "pause", Revision: before.Tasks[0].ActionRevision,
		RequestID: "first", Confirmed: true,
	}
	for _, tc := range []struct {
		name, errorPart string
		change          func(*board.Action)
	}{
		{"unconfirmed", "confirm", func(a *board.Action) { a.Confirmed = false }},
		{"unsafe operation", "unknown", func(a *board.Action) { a.Kind = "cancel" }},
		{"arbitrary payload", "text", func(a *board.Action) { a.Text = "extra" }},
		{"wrong team", "target", func(a *board.Action) { a.Team = otherID }},
		{"stale version", "changed", func(a *board.Action) { a.Revision = strings.Repeat("0", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := action
			tc.change(&p)
			if v, err := root.b.DashboardAction(t.Context(), p); err == nil || !strings.Contains(err.Error(), tc.errorPart) {
				t.Fatalf("result = %+v, error = %v", v, err)
			}
		})
	}
	if got := dashboardSnapshot(t, root.b, teamID).Team.Version; got != before.Team.Version {
		t.Fatalf("rejected action changed version from %d to %d", before.Team.Version, got)
	}
	result, err := root.b.DashboardAction(t.Context(), action)
	if err != nil || result.Event == "" {
		t.Fatalf("pause = %+v, %v", result, err)
	}
	paused := dashboardSnapshot(t, root.b, teamID)
	if paused.Tasks[0].State != "paused" {
		t.Fatal(paused.Tasks[0])
	}
	replay, err := root.b.DashboardAction(t.Context(), action)
	if err != nil || replay != result {
		t.Fatalf("same confirmed request must replay once: %+v, %v", replay, err)
	}
	action.Kind = "resume"
	if _, err := root.b.DashboardAction(t.Context(), action); err == nil || !strings.Contains(err.Error(), "different") {
		t.Fatalf("reusing request ID for another action = %v", err)
	}
	action.RequestID = "second"
	if _, err := root.b.DashboardAction(t.Context(), action); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("resume against old snapshot = %v", err)
	}
	action.Revision = paused.Tasks[0].ActionRevision
	if _, err := root.b.DashboardAction(t.Context(), action); err != nil {
		t.Fatal(err)
	}
	updated := dashboardSnapshot(t, root.b, teamID)
	if updated.Tasks[0].State != "waiting" {
		t.Fatal(updated.Tasks[0])
	}
	if count := len(slices.DeleteFunc(slices.Clone(updated.Events), func(e board.Event) bool {
		return e.Kind != "dashboard.action"
	})); count != 2 {
		t.Fatalf("expected two audit events, got %d", count)
	}
	inbox := events(root.call("receive", obj{"type": "dashboard.action"}))
	if len(inbox) != 2 {
		t.Fatalf("main inbox = %+v", inbox)
	}
}

func TestDashboardMessageTargets(t *testing.T) {
	root, host, _ := setup(t)
	a := root.call("delegate", obj{"agent": "codex", "task": "Inspect fixture"})
	root.tick()
	worker := root.worker(host.launches[0])
	worker.take()
	teamID, workerID := a["team"].(string), host.launches[0].Member
	snap := dashboardSnapshot(t, root.b, teamID)
	question := board.Action{Team: teamID, Target: workerID, Kind: "question", Revision: snap.Workers[0].ActionRevision, Text: "Which fixture?", RequestID: "ask", Confirmed: true}
	if _, err := root.b.DashboardAction(t.Context(), question); err != nil {
		t.Fatal(err)
	}
	inbox := events(worker.call("receive", obj{"type": "message.question"}))
	if len(inbox) != 1 {
		t.Fatalf("worker inbox = %+v", inbox)
	}
	message := inbox[0].(map[string]any)
	worker.call("send", obj{"reply_to": message["id"], "text": "The shared one"})
	snap = dashboardSnapshot(t, root.b, teamID)
	var incoming board.ChatMessage
	for _, item := range snap.Chat {
		if item.Kind == "reply" && item.Sender == workerID {
			incoming = item
		}
		if item.ID == message["id"] && item.ReplyRevision != "" {
			t.Fatal("main cannot reply to a message addressed to a worker")
		}
		if item.ID == message["id"] && item.DeliveryState != "answered" {
			t.Fatalf("question status after reply = %q", item.DeliveryState)
		}
	}
	reply := board.Action{Team: teamID, Target: incoming.ID, Kind: "reply", Revision: incoming.ReplyRevision, Text: "Please verify it", RequestID: "reply", Confirmed: true}
	if _, err := root.b.DashboardAction(t.Context(), reply); err != nil {
		t.Fatal(err)
	}
	inbox = events(worker.call("receive", obj{"reply_to": incoming.ID}))
	if len(inbox) != 1 || inbox[0].(map[string]any)["thread"] != message["thread"] {
		t.Fatalf("expected original thread in worker inbox: %+v", inbox)
	}
}

func TestDashboardWorkerGuardChangesEvenWhenDisplayStateReturns(t *testing.T) {
	root, host, _ := setup(t)
	receipt := root.call("delegate", obj{"agent": "codex", "task": "Inspect fixture"})
	root.tick()
	team, worker := receipt["team"].(string), host.launches[0].Member
	initial := dashboardSnapshot(t, root.b, team).Workers[0]
	root.call("hold", obj{"agent": worker})
	root.call("release", obj{"agent": worker})
	after := dashboardSnapshot(t, root.b, team).Workers[0]
	if after.Held != initial.Held || after.ActionRevision == initial.ActionRevision {
		t.Fatalf("revision missed changes that returned state to its initial value: %+v, %+v", initial, after)
	}
	p := board.Action{Team: team, Target: worker, Kind: "hold", Revision: initial.ActionRevision, RequestID: "stale", Confirmed: true}
	if _, err := root.b.DashboardAction(t.Context(), p); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("action from the old state should fail: %v", err)
	}
}

func TestDashboardGuidanceUsesExistingDiscussionTurn(t *testing.T) {
	root, host, _ := setupDiscussion(t)
	start := root.call("discuss.start", obj{
		"title": "Compare API strategies", "topic": "Compare paginated response formats",
		"max_rounds": 2, "participants": []obj{{"key": "review", "agent": "pi"}},
	})
	team, discussion := start["team"].(string), start["discussion"].(string)
	root.tick()
	worker := root.worker(host.launches[0])
	first := worker.take()
	confirmAllRequired(worker, first)
	worker.call("complete", obj{"delivery": first["id"], "summary": "Use the current format", "stance": "propose"})
	before := dashboardSnapshot(t, root.b, team).Discussions[0]
	if before.State != "awaiting_reply" {
		t.Fatal(before.State)
	}
	guide := board.Action{
		Team: team, Target: discussion, Kind: "guide", Revision: before.ActionRevision,
		RequestID: "guide", Confirmed: true, Text: "Explain the empty page response",
	}
	if _, err := root.b.DashboardAction(t.Context(), guide); err != nil {
		t.Fatal(err)
	}
	after := dashboardSnapshot(t, root.b, team).Discussions[0]
	if after.Round != 2 || after.State != "running" || len(after.Guidance) != 1 || after.Participants[0].Member != before.Participants[0].Member {
		t.Fatalf("guidance must append to the same discussion: %+v", after)
	}
}

func TestDashboardSessionConversationIsVisibleAndCanReply(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "dashboard-session-a", t.TempDir())
	b := sessionClient(r, "Antigravity", "dashboard-session-b", t.TempDir())
	a.call("session.register", nil)
	peer := b.call("session.register", nil)["session"]
	link := a.call("session.connect", obj{"to": peer})["link"]
	b.take()
	b.call("session.accept", obj{"link": link})
	a.take()
	sent := a.call("session.send", obj{"link": link, "text": "Is the contract ready?"})
	team := r.b.lookupRootTeam(t.Context(), b.r.Root, b.r.Directory)
	all, err := r.b.ListDashboard(t.Context())
	if err != nil || !slices.ContainsFunc(all, func(s board.Summary) bool { return s.ID == team && s.Active() }) {
		t.Fatalf("session with unread messages must be visible: %+v, %v", all, err)
	}
	snap := dashboardSnapshot(t, r.b, team)
	idx := slices.IndexFunc(snap.Chat, func(m board.ChatMessage) bool { return m.ID == sent["id"] })
	if idx < 0 {
		t.Fatalf("session message not visible in team chat: %+v", snap.Chat)
	}
	msg := snap.Chat[idx]
	body, err := r.b.ReadDashboardMessage(t.Context(), team, msg.ID)
	if err != nil || body != "Is the contract ready?" {
		t.Fatalf("open session message: %q, %v", body, err)
	}
	action := board.Action{
		Team: team, Target: msg.ID, Kind: "reply", Text: "Yes. The commit is ready.",
		Revision: msg.ReplyRevision, RequestID: "dashboard-session-reply", Confirmed: true,
	}
	if _, err := r.b.DashboardAction(t.Context(), action); err != nil {
		t.Fatal(err)
	}
	if got := a.take(); got["type"] != "session.reply" || got["thread"] != sent["thread"] || got["text"] != action.Text {
		t.Fatalf("session reply changed thread or content: %v", got)
	}
	a.call("session.disconnect", obj{"link": link})
	snap = dashboardSnapshot(t, r.b, team)
	idx = slices.IndexFunc(snap.Chat, func(m board.ChatMessage) bool { return m.ID == sent["id"] })
	if idx < 0 || snap.Chat[idx].ReplyRevision != "" {
		t.Fatalf("disconnected history must remain visible without offering a reply: %+v", snap.Chat)
	}
	action.RequestID = "reply-after-disconnect"
	if _, err := r.b.DashboardAction(t.Context(), action); err == nil {
		t.Fatal("a confirmation opened before disconnect cannot use the closed link")
	}
}

func TestDashboardAcceptRequiresNewConfirmationAfterPanelPass(t *testing.T) {
	f := newGitDAGRepo(t)
	root := f.owner
	job := root.call("delegate", obj{
		"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": root.mappedPlan(),
		"review": true, "reviewers": []obj{{"agent": "omp"}, {"agent": "opencode"}},
	})
	root.tick()
	loop := loopFixture{f, job, f.host.launches[0]}
	head := loop.submit(1, "implementation", "verified")
	team := job["team"].(string)
	pending := dashboardSnapshot(t, root.b, team).Tasks[0]
	if pending.CanAccept {
		t.Fatal("Dashboard offered acceptance before any review reports")
	}
	p := board.Action{
		Team: team, Target: pending.ID, Kind: "accept", RequestID: "accept",
		Revision: pending.ActionRevision, Confirmed: true,
	}
	for i, launch := range f.host.launches[1:] {
		reviewer := root.worker(launch)
		delivery := reviewer.take()
		reviewer.readAssignment(delivery)
		reviewer.call("complete", obj{
			"delivery": delivery["id"], "reviewed_commit": head, "verdict": "pass",
			"summary": "Reviewed the candidate", "evidence": obj{"R1": "Verified the assigned check"},
		})
		if i == 0 && dashboardSnapshot(t, root.b, team).Tasks[0].CanAccept {
			t.Fatal("Dashboard offered acceptance after only one reviewer passed")
		}
	}
	ready := dashboardSnapshot(t, root.b, team).Tasks[0]
	if !ready.CanAccept || ready.ActionRevision == pending.ActionRevision {
		t.Fatalf("settled panel was not reflected in the action precondition: pending=%+v ready=%+v", pending, ready)
	}
	if _, err := root.b.DashboardAction(t.Context(), p); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("old confirmation accepted a panel the person had not seen: %v", err)
	}
	p.Revision = ready.ActionRevision
	if _, err := root.b.DashboardAction(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}
