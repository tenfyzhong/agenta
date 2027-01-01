package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type rootWakeCall struct {
	agent, session, prompt string
}

type wakeFakeHost struct {
	fakeHost
	mu          sync.Mutex
	rootWakes   []rootWakeCall
	rootWakeErr error
	canWake     *bool
	canWakeFn   func(context.Context, string, string) bool
	integrateFn func(context.Context, string, string, string, []string) (workspace.Integration, error)
}

func (f *wakeFakeHost) CanWakeRoot(ctx context.Context, agent, session string) bool {
	if f.canWakeFn != nil {
		return f.canWakeFn(ctx, agent, session)
	}
	if f.canWake != nil {
		return *f.canWake
	}
	return supportsRootPush(agent) && strings.TrimSpace(session) != ""
}

func (f *wakeFakeHost) WakeRoot(_ context.Context, agent, session, prompt string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rootWakes = append(f.rootWakes, rootWakeCall{agent: agent, session: session, prompt: prompt})
	return f.rootWakeErr
}

func (f *wakeFakeHost) Integrate(ctx context.Context, dir, branch, base string, commits []string) (workspace.Integration, error) {
	if f.integrateFn != nil {
		return f.integrateFn(ctx, dir, branch, base, commits)
	}
	return f.fakeHost.Integrate(ctx, dir, branch, base, commits)
}

func (f *wakeFakeHost) wakes() []rootWakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]rootWakeCall, len(f.rootWakes))
	copy(out, f.rootWakes)
	return out
}

func setupRootWake(t *testing.T, agent, session string) (client, *wakeFakeHost) {
	t.Helper()
	d := t.TempDir()
	h := &wakeFakeHost{}
	b, err := Open(d+"/state.db", h)
	if err != nil {
		t.Fatal(err)
	}
	b.rootWakeDelay = 0
	t.Cleanup(func() { _ = b.Close() })
	root := client{t, b, Request{
		Root:        "thread:" + session,
		Directory:   d,
		MainAgent:   agent,
		MainSession: session,
	}}
	return root, h
}

func TestRootWakeCoalescesEventsAndAdvancesWatermark(t *testing.T) {
	const threadID = "019a1111-1111-7111-8111-111111111111"
	root, h := setupRootWake(t, "Codex", threadID)

	resp := root.call("delegate", obj{
		"agent":      "agy",
		"count":      2,
		"team_title": "Eval TestGen",
		"tasks": []obj{
			{"key": "a", "title": "Implement A", "task": "Do A"},
			{"key": "b", "title": "Implement B", "task": "Do B"},
		},
	})
	teamID, _ := resp["team"].(string)
	if !strings.HasPrefix(teamID, "g") {
		t.Fatalf("expected delegate to return team ID, got %#v", resp)
	}
	root.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected 2 worker launches, got %d", len(h.launches))
	}

	for i, l := range h.launches {
		w := root.worker(l)
		w.call("receive", nil)
		w.call("complete", obj{"summary": "Finished task " + string(rune('A'+i))})
	}

	root.tick()
	wakes := h.wakes()
	if len(wakes) != 1 {
		t.Fatalf("expected 1 coalesced root wake, got %d: %#v", len(wakes), wakes)
	}
	if wakes[0].agent != "Codex" || wakes[0].session != threadID {
		t.Fatalf("unexpected wake target: %#v", wakes[0])
	}
	for _, want := range []string{teamID, root.r.Directory, "receive", "2 new event"} {
		if !strings.Contains(wakes[0].prompt, want) {
			t.Errorf("wake prompt missing %q: %s", want, wakes[0].prompt)
		}
	}

	// Second tick must not re-wake for already-notified events.
	root.tick()
	if len(h.wakes()) != 1 {
		t.Fatalf("expected no duplicate wake on repeat tick, got %d", len(h.wakes()))
	}

	// Dashboard records root.wake_sent.
	snap, err := root.b.WatchDashboard(context.Background(), teamID, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundSent := false
	for _, ev := range snap.Events {
		if ev.Kind == "root.wake_sent" {
			foundSent = true
			break
		}
	}
	if !foundSent {
		t.Fatalf("expected root.wake_sent in dashboard events, got %#v", snap.Events)
	}

	// Root consumes events via receive, then a third task completes -> wakes once more.
	rec := root.call("receive", nil)
	if len(events(rec)) != 2 {
		t.Fatalf("expected 2 events from receive, got %#v", rec)
	}
	root.call("delegate", obj{
		"queue": resp["queue"],
		"title": "Implement C",
		"task":  "Do C",
	})
	root.tick()
	// Deliver to reused worker (simulate direct receive + complete).
	w0 := root.worker(h.launches[0])
	next := w0.take()
	w0.call("complete", obj{"delivery": next["id"], "summary": "Finished task C"})
	root.tick()

	if len(h.wakes()) != 2 {
		t.Fatalf("expected 2nd root wake after new event, got %d", len(h.wakes()))
	}
}

func TestFilteredReceiveDoesNotHideEarlierRootWake(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a2222-2222-7222-8222-222222222222")
	root.call("delegate", obj{"agent": "agy", "count": 2, "tasks": []obj{
		{"key": "first", "title": "First", "task": "review"},
		{"key": "second", "title": "Second", "task": "review"},
	}})
	root.tick()
	for _, l := range h.launches {
		w := root.worker(l)
		w.take()
		w.call("complete", obj{"summary": l.Title})
	}
	if got := events(root.call("receive", obj{"task": h.launches[1].Task, "wait_ms": 1000})); len(got) != 1 {
		t.Fatal(got)
	}
	root.tick()
	root.tick()
	if got := h.wakes(); len(got) != 1 || !strings.Contains(got[0].prompt, "First") || strings.Contains(got[0].prompt, "Second") {
		t.Fatalf("expected one wake for the skipped event, got %v", got)
	}
	if root.take()["task"] != h.launches[0].Task {
		t.Fatal("wake consumed the skipped result")
	}
}

func TestRootWakeSkippedWhenEventsAlreadyReceived(t *testing.T) {
	const threadID = "019a2222-2222-7222-8222-222222222222"
	root, h := setupRootWake(t, "Codex", threadID)

	root.call("delegate", obj{"agent": "agy", "title": "Check Status", "task": "Check status"})
	root.tick()
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Done"})

	// Root receives before Tick runs.
	rec := root.call("receive", nil)
	if len(events(rec)) != 1 {
		t.Fatalf("expected 1 event, got %#v", rec)
	}
	root.tick()
	if len(h.wakes()) != 0 {
		t.Fatalf("expected 0 root wakes when events already acknowledged, got %#v", h.wakes())
	}
}

func TestRootWakeCoversReviewAndRebaseConflict(t *testing.T) {
	t.Run("task.review", func(t *testing.T) {
		root, h := setupRootWake(t, "OpenCode", "ses_review123")
		root.call("delegate", obj{"agent": "agy", "review": true, "title": "Review Task", "task": "Work"})
		root.tick()
		w := root.worker(h.launches[0])
		w.call("receive", nil)
		w.call("complete", obj{"summary": "Ready for review"})
		root.tick()

		wakes := h.wakes()
		if len(wakes) != 1 || wakes[0].agent != "OpenCode" || wakes[0].session != "ses_review123" {
			t.Fatalf("expected OpenCode wake for task.review, got %#v", wakes)
		}
		if !strings.Contains(wakes[0].prompt, "task.review") {
			t.Fatalf("expected task.review in wake prompt, got %s", wakes[0].prompt)
		}
	})

	t.Run("task.rebase_conflict", func(t *testing.T) {
		root, h := setupRootWake(t, "Codex", "019a3333-3333-7333-8333-333333333333")
		h.integrateFn = func(_ context.Context, _, _, _ string, commits []string) (workspace.Integration, error) {
			return workspace.Integration{
				Conflict: &workspace.Conflict{Dir: "/tmp/conflict", Files: []string{"main.go"}, Commit: commits[0]},
			}, errors.New("rebase conflict")
		}
		plan := root.call("plan.create", obj{"draft_id": root.draft("# Plan\nImplement feature")})
		root.call("plan.approve", obj{"plan_ref": plan["plan_ref"]})
		root.call("delegate", obj{
			"agent":    "agy",
			"mode":     "write",
			"plan_ref": plan["plan_ref"],
			"title":    "Write Feature",
			"task":     "Write it",
		})
		root.tick()
		w := root.worker(h.launches[0])
		w.call("receive", nil)
		w.call("read", obj{"ref": plan["plan_ref"], "view": "full"})
		w.call("complete", obj{"summary": "Committed"})
		root.tick()

		wakes := h.wakes()
		if len(wakes) != 1 {
			t.Fatalf("expected 1 wake for rebase conflict, got %#v", wakes)
		}
		if !strings.Contains(wakes[0].prompt, "task.rebase_conflict") {
			t.Fatalf("expected task.rebase_conflict in wake prompt, got %s", wakes[0].prompt)
		}
	})
}

func TestRootWakeSuppressedByActiveWatcher(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a4444-4444-7444-8444-444444444444")
	resp := root.call("delegate", obj{"agent": "agy", "title": "Watch Task", "task": "Work"})
	teamID := resp["team"].(string)
	root.tick()

	release := root.b.watchRoot(rootWatch{teamID: teamID})
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Done"})

	root.tick()
	if len(h.wakes()) != 0 {
		t.Fatalf("expected Push wake to be suppressed while watcher is active, got %#v", h.wakes())
	}

	release(false)
	root.tick()
	if len(h.wakes()) != 1 {
		t.Fatalf("expected Push wake after watcher disconnects, got %#v", h.wakes())
	}
}

func TestRootWakeRetriesAfterFailureAndBackoff(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a5555-5555-7555-8555-555555555555")
	h.rootWakeErr = errors.New("daemon unavailable")

	resp := root.call("delegate", obj{"agent": "agy", "title": "Retry Wake", "task": "Work"})
	teamID := resp["team"].(string)
	root.tick()
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Done"})

	root.tick()
	if len(h.wakes()) != 1 {
		t.Fatalf("expected initial failed attempt, got %d", len(h.wakes()))
	}
	// Immediate repeat tick must respect backoff.
	root.tick()
	if len(h.wakes()) != 1 {
		t.Fatalf("expected backoff to suppress immediate retry, got %d", len(h.wakes()))
	}

	// Verify failure event was recorded.
	snap, err := root.b.WatchDashboard(context.Background(), teamID, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundFail := false
	for _, ev := range snap.Events {
		if ev.Kind == "root.wake_failed" {
			foundFail = true
			break
		}
	}
	if !foundFail {
		t.Fatalf("expected root.wake_failed in dashboard events, got %#v", snap.Events)
	}

	// Simulate backoff expiry and recovery.
	h.mu.Lock()
	h.rootWakeErr = nil
	h.mu.Unlock()
	if err := root.b.update(context.Background(), teamID, func(tx *transaction) error {
		tx.RootWakeAt = time.Now().Add(-time.Minute).Unix()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	root.tick()
	if len(h.wakes()) != 2 {
		t.Fatalf("expected retry after backoff expiry, got %d", len(h.wakes()))
	}
	// After success, repeat tick must not wake again.
	root.tick()
	if len(h.wakes()) != 2 {
		t.Fatalf("expected no wake after successful retry, got %d", len(h.wakes()))
	}
}

func TestRootWakeSkipsUnsupportedHosts(t *testing.T) {
	for _, tc := range []struct {
		agent, session string
	}{
		{"Antigravity", "9e1d606c-700b-4845-a935-748ad55dfff8"},
		{"Claude Code", "claude-session-1"},
		{"Pi", "pi-session-1"},
		{"OMP", "omp-session-1"},
		{"Codex", ""},
	} {
		t.Run(tc.agent+"/"+tc.session, func(t *testing.T) {
			root, h := setupRootWake(t, tc.agent, tc.session)
			root.call("delegate", obj{"agent": "agy", "title": "No Push", "task": "Work"})
			root.tick()
			w := root.worker(h.launches[0])
			w.call("receive", nil)
			w.call("complete", obj{"summary": "Done"})
			root.tick()
			if len(h.wakes()) != 0 {
				t.Fatalf("expected 0 push wakes for %s, got %#v", tc.agent, h.wakes())
			}
		})
	}
}

func TestRootWakeSuppressedDuringBlockingReceive(t *testing.T) {
	const threadID = "019a8888-8888-7888-8888-888888888888"
	root, h := setupRootWake(t, "Codex", threadID)

	root.call("delegate", obj{"agent": "agy", "title": "Fix Bug", "task": "Apply fix"})
	root.tick()

	recDone := make(chan obj, 1)
	go func() {
		recDone <- root.call("receive", obj{"wait_ms": 5000})
	}()

	time.Sleep(50 * time.Millisecond)
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Fix applied"})

	// Tick immediately while root is blocked in receive(wait_ms=5000).
	root.tick()

	select {
	case rec := <-recDone:
		if len(events(rec)) != 1 {
			t.Fatalf("expected blocking receive to collect 1 event, got %#v", rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocking receive")
	}

	if len(h.wakes()) != 0 {
		t.Fatalf("expected blocking receive to suppress redundant server push, got %#v", h.wakes())
	}
}

func TestRootWakeDebounceCoalescesAndRespectsReceive(t *testing.T) {
	const threadID = "019a9999-9999-7999-8999-999999999999"
	root, h := setupRootWake(t, "Codex", threadID)
	root.b.rootWakeDelay = 80 * time.Millisecond

	root.call("delegate", obj{"agent": "agy", "title": "Debounce Task", "task": "Work"})
	root.tick()
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Done"})

	// Immediate tick within debounce window must defer wake.
	root.tick()
	if len(h.wakes()) != 0 {
		t.Fatalf("expected wake to be deferred within debounce window, got %#v", h.wakes())
	}

	// After debounce window elapses, tick wakes root once.
	time.Sleep(100 * time.Millisecond)
	root.tick()
	if len(h.wakes()) != 1 {
		t.Fatalf("expected 1 wake after debounce window, got %#v", h.wakes())
	}
}

var _ = json.Marshal
