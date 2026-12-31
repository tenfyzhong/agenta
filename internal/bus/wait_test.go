package bus

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (c client) waitFor(team string) WaitRequest {
	return WaitRequest{Team: team, Root: c.r.Root, Directory: c.r.Directory, MainAgent: c.r.MainAgent, MainSession: c.r.MainSession}
}

func TestWaitRequiresControllerBeforeAnyTransfer(t *testing.T) {
	r, h, _ := setup(t)
	a := sessionClient(r, "Pi", "origin", t.TempDir())
	b := sessionClient(r, "OMP", "peer", t.TempDir())
	job := a.call("delegate", obj{"agent": "pi", "task": "check"})
	team := job["team"].(string)
	r.tick()
	w := r.worker(h.launches[0])
	w.take()
	w.call("complete", obj{"summary": "owner-only result"})
	for _, register := range []bool{false, true} {
		if register {
			a.call("session.register", nil)
		}
		mismatch := a.waitFor(team)
		mismatch.MainSession = "different"
		for _, req := range []WaitRequest{{Team: team}, b.waitFor(team), mismatch} {
			if reply, err := r.b.WaitEvents(t.Context(), req); err == nil || len(reply.Events) > 0 {
				t.Fatalf("non-owner subscribed to a team inbox (registered=%v): %v", register, reply)
			}
		}
	}
	if res, err := r.b.WaitEvents(t.Context(), a.waitFor(team)); err != nil || len(res.Events) != 1 || res.Events[0].Text != "owner-only result" {
		t.Fatal(res, err)
	}
}

func TestSessionStreamOutlivesCompletedTasksUntilOffline(t *testing.T) {
	for _, tasks := range []bool{false, true} {
		r, h, _ := setup(t)
		a := sessionClient(r, "Pi", "origin", t.TempDir())
		if tasks {
			a.call("delegate", obj{"agent": "pi", "task": "inspect"})
			r.tick()
			w := r.worker(h.launches[0])
			w.take()
			w.call("complete", obj{"summary": "done"})
			a.take()
		}
		team := a.call("session.register", nil)["team"].(string)
		req := a.waitFor(team)
		req.Stream = true
		if res, err := r.b.WaitEvents(t.Context(), req); err != nil || res.AllDone {
			t.Errorf("registered stream ended (tasks=%v): %+v, %v", tasks, res, err)
		}
		if res, err := r.b.WaitEvents(t.Context(), a.waitFor(team)); err != nil || res.AllDone != tasks {
			t.Errorf("task-only status changed: %+v, %v", res, err)
		}
		a.call("session.register", obj{"offline": true})
		if res, err := r.b.WaitEvents(t.Context(), req); err != nil || !res.AllDone {
			t.Errorf("offline stream stayed open (tasks=%v): %+v, %v", tasks, res, err)
		}
	}
}

func TestWaitEventsBlocksUntilNewEventWithoutAcknowledging(t *testing.T) {
	root, h := setupRootWake(t, "Antigravity", "9e1d606c-700b-4845-a935-748ad55dfff8")
	resp := root.call("delegate", obj{
		"agent": "agy",
		"title": "Build Feature",
		"task":  "Build it",
	})
	teamID := resp["team"].(string)
	watchCmd, _ := resp["watch_command"].(string)
	if !strings.Contains(watchCmd, "agenta wait --team "+teamID) {
		t.Fatalf("unexpected watch_command: %q", watchCmd)
	}
	next, _ := resp["next"].(string)
	if !strings.Contains(next, "watch_command") || !strings.Contains(next, "background") {
		t.Fatalf("expected Antigravity background wait guidance, got %q", next)
	}
	root.tick()

	done := make(chan WaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		request := root.waitFor(teamID)
		request.Wait = 5 * time.Second
		res, err := root.b.WaitEvents(context.Background(), request)
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()

	time.Sleep(50 * time.Millisecond)
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Feature built"})

	select {
	case err := <-errCh:
		t.Fatalf("WaitEvents failed: %v", err)
	case res := <-done:
		if res.Team != teamID || len(res.Events) != 1 || res.Events[0].Kind != "task.result" || res.Events[0].Batch != resp["batch"] || res.Events[0].Ref == "" {
			t.Fatalf("unexpected WaitEvents result: %+v", res)
		}
		if !res.AllDone || res.Cursor == 0 || !strings.Contains(res.Prompt, teamID) {
			t.Fatalf("unexpected WaitEvents metadata: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WaitEvents")
	}

	// Events must remain queued so the woken main agent can call receive.
	rec := root.call("receive", nil)
	if len(events(rec)) != 1 {
		t.Fatalf("expected receive to still retrieve the unacknowledged event, got %#v", rec)
	}
}

func TestWaitEventsSuppressesPushWithGracePeriod(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a6666-6666-7666-8666-666666666666")
	resp := root.call("delegate", obj{"agent": "agy", "title": "Check Grace", "task": "Work"})
	teamID := resp["team"].(string)
	root.tick()

	// A short WaitEvents poll that expires should keep the watcher grace window alive.
	request := root.waitFor(teamID)
	request.Wait = 20 * time.Millisecond
	res, err := root.b.WaitEvents(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 0 {
		t.Fatalf("expected empty events before worker completes, got %+v", res)
	}

	w := root.worker(h.launches[0])
	w.call("receive", nil)
	w.call("complete", obj{"summary": "Done"})
	root.tick()

	if len(h.wakes()) != 0 {
		t.Fatalf("expected watcher grace window to suppress duplicate server push, got %#v", h.wakes())
	}
}

func TestWaitEventsWorkerTokenWaitsForChildTask(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a7777-7777-7777-8777-777777777777")
	root.call("delegate", obj{"agent": "agy", "title": "Parent Read", "task": "Inspect"})
	root.tick()
	parent := root.worker(h.launches[0])
	parent.call("receive", nil)

	childResp := parent.call("delegate", obj{"agent": "codex", "title": "Child Read", "task": "Sub-inspect"})
	if cmd, _ := childResp["watch_command"].(string); !strings.HasPrefix(cmd, "agenta wait --after ") {
		t.Fatalf("expected worker delegate to include worker watch_command, got %#v", childResp)
	}
	root.tick()
	child := root.worker(h.launches[1])
	child.call("receive", nil)
	child.call("complete", obj{"summary": "Child finding"})

	res, err := root.b.WaitEvents(context.Background(), WaitRequest{
		Token: h.launches[0].Token,
		Wait:  time.Second,
	})
	if err != nil {
		t.Fatalf("worker WaitEvents failed: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].Kind != "task.result" {
		t.Fatalf("unexpected worker wait result: %+v", res)
	}
}

func TestWorkerWaitIncludesDecisionsAndCancellation(t *testing.T) {
	root, h, _ := setup(t)
	root.call("delegate", obj{"agent": "agy", "task": "inspect"})
	root.tick()
	l := h.launches[0]
	w := root.worker(l)
	w.take()
	w.call("send", obj{"kind": "decision", "text": "continue?"})
	root.call("send", obj{"reply_to": root.take()["id"], "text": "yes"})
	root.call("cancel", obj{"task": l.Task})
	res, err := root.b.WaitEvents(t.Context(), WaitRequest{Token: l.Token})
	if err != nil || len(res.Events) != 2 || res.Events[0].Kind != "decision.response" || res.Events[1].Kind != "task.cancel" {
		t.Fatalf("missing worker notifications: %+v, %v", res, err)
	}
	if got := events(w.call("receive", nil)); len(got) != 2 {
		t.Fatal("wait consumed mail", got)
	}
}

func TestDelegateNextGuidanceByMainAgent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		agent    string
		session  string
		canPush  *bool
		wantMode string
		want     []string
	}{
		{
			name: "Antigravity", agent: "Antigravity", session: "9e1d606c-700b-4845-a935-748ad55dfff8",
			wantMode: "background_wait", want: []string{"watch_command", "background", "end your turn", "do not poll", "agenta call receive"},
		},
		{
			name: "Claude Code", agent: "Claude Code", session: "9e1d606c-700b-4845-a935-748ad55dfff8",
			wantMode: "background_wait", want: []string{"Monitor", "background", "without polling", "agenta call receive"},
		},
		{
			name: "Codex push available", agent: "Codex", session: "019a1111-1111-7111-8111-111111111111",
			wantMode: "push", want: []string{"automatically wake", "End your turn without polling", "agenta call receive"},
		},
		{
			name: "Codex push unavailable", agent: "Codex", session: "019a1111-1111-7111-8111-111111111111",
			canPush:  boolPtr(false),
			wantMode: "wait", want: []string{"unavailable", "watch_command", "agenta call receive"},
		},
		{
			name: "Codex missing session", agent: "Codex", session: "",
			wantMode: "wait", want: []string{"unavailable", "watch_command", "agenta call receive"},
		},
		{
			name: "OpenCode push available", agent: "OpenCode", session: "ses_abc123",
			wantMode: "push", want: []string{"automatically wake", "End your turn without polling", "agenta call receive"},
		},
		{
			name: "OpenCode push unavailable", agent: "OpenCode", session: "ses_abc123",
			canPush:  boolPtr(false),
			wantMode: "wait", want: []string{"unavailable", "watch_command", "agenta call receive"},
		},
		{
			name: "Pi", agent: "Pi", session: "pi-1",
			wantMode: "plugin_watch", want: []string{"agenta install", "without polling", "watch_command", "agenta call receive"},
		},
		{
			name: "OMP", agent: "OMP", session: "omp-1",
			wantMode: "plugin_watch", want: []string{"agenta install", "without polling", "watch_command", "agenta call receive"},
		},
		{
			name: "Unknown host", agent: "", session: "",
			wantMode: "wait", want: []string{"watch_command", "without polling", "agenta call receive"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, h := setupRootWake(t, tc.agent, tc.session)
			if tc.canPush != nil {
				h.canWake = tc.canPush
			}
			resp := root.call("delegate", obj{"agent": "agy", "title": "Check Host", "task": "Check"})
			if gotMode, _ := resp["wake_mode"].(string); gotMode != tc.wantMode {
				t.Fatalf("wake_mode for %s = %q, want %q (resp=%#v)", tc.name, gotMode, tc.wantMode, resp)
			}
			watchCmd, _ := resp["watch_command"].(string)
			teamID, _ := resp["team"].(string)
			if watchCmd != "agenta wait --team "+teamID+" --after 0" {
				t.Fatalf("watch_command = %q, want exact team wait command", watchCmd)
			}
			next, _ := resp["next"].(string)
			for _, sub := range tc.want {
				if !strings.Contains(next, sub) {
					t.Errorf("next for %s = %q, want substring %q", tc.name, next, sub)
				}
			}
			if len(next) > 300 {
				t.Errorf("next for %s is too long (%d bytes): %q", tc.name, len(next), next)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func TestDelegateProbesCanWakeRootOutsideDBTransaction(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a1111-1111-7111-8111-111111111111")
	probed := false
	h.canWakeFn = func(ctx context.Context, agent, session string) bool {
		probed = true
		probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		var n int
		if err := root.b.db.QueryRowContext(probeCtx, "SELECT 1").Scan(&n); err != nil {
			t.Errorf("SQLite connection blocked during CanWakeRoot probe: %v", err)
			return false
		}
		return true
	}
	resp := root.call("delegate", obj{"agent": "agy", "title": "Check Probe Lock", "task": "Work"})
	if !probed {
		t.Fatal("expected CanWakeRoot probe to run")
	}
	if resp["wake_mode"] != "push" {
		t.Fatalf("wake_mode = %v, want push", resp["wake_mode"])
	}
}

func TestWaitRejectsARevokedWorkerTokenBeforePreview(t *testing.T) {
	r, h, _ := setup(t)
	job := r.call("delegate", obj{"agent": "pi", "task": "work"})
	r.tick()
	w := r.worker(h.launches[0])
	req := WaitRequest{Token: w.r.Token}
	target, err := r.b.resolveWaitTarget(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.b.db.Exec("DELETE FROM identities WHERE key=?", workerKey(w.r.Token)); err != nil {
		t.Fatal(err)
	}
	// A reassignment can address the same member with a new credential.
	r.call("send", obj{"to": job["agent"], "text": "For the newly managed worker"})
	if got, err := r.b.inspectWait(t.Context(), target, req); err == nil {
		t.Fatalf("revoked token still returned events: %v", got.Events)
	}
}
