package bus

import (
	"context"
	"strings"
	"testing"
	"time"
)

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
		res, err := root.b.WaitEvents(context.Background(), WaitRequest{
			Team:  teamID,
			After: 0,
			Until: "any",
			Wait:  5 * time.Second,
		})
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
	res, err := root.b.WaitEvents(context.Background(), WaitRequest{
		Team: teamID,
		Wait: 20 * time.Millisecond,
	})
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
		agent string
		want  string
	}{
		{"Antigravity", "background"},
		{"Claude Code", "Monitor"},
		{"Codex", "automatically wake"},
		{"OpenCode", "automatically wake"},
		{"Pi", "agenta install"},
		{"OMP", "agenta install"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			root, _ := setupRootWake(t, tc.agent, "session-"+strings.ToLower(strings.ReplaceAll(tc.agent, " ", "-")))
			resp := root.call("delegate", obj{"agent": "agy", "title": "Check Host", "task": "Check"})
			next, _ := resp["next"].(string)
			if !strings.Contains(next, tc.want) {
				t.Fatalf("next for %s = %q, want substring %q", tc.agent, next, tc.want)
			}
		})
	}
}
