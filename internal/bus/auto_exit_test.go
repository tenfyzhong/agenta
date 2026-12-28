package bus

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

type exitHost struct {
	*fakeHost
	closed []string
	err    error
}

func (h *exitHost) CloseWorker(_ context.Context, session, block string) error {
	h.closed = append(h.closed, session+"/"+block)
	return h.err
}

func TestAutoExitClosesOnlyFinishedWorkerAndReopensQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		first := h.launches[0]
		queue := root.call("read", obj{"ref": first.Member})["queue"]
		a.call("complete", obj{"summary": "saved result"})
		root.tick()
		if len(h.closed) != 0 {
			t.Fatal("closed before the result call could return")
		}
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+first.Team+"/block"+first.Member {
			t.Fatalf("closed %v, want only the completed worker", h.closed)
		}
		a.bad("read", obj{"ref": "self"})
		if got := root.take(); got["text"] != "saved result" || got["task_state"] != "done" {
			t.Fatal(got)
		}
		b.call("read", obj{"ref": "self"})
		root.call("delegate", obj{"queue": queue, "task": "follow up"})
		root.tick()
		if len(h.launches) != 3 || h.launches[2].Member != first.Member || h.launches[2].Token == first.Token {
			t.Fatal("queue did not start a fresh session")
		}
		if got := root.worker(h.launches[2]).take(); got["text"] != "follow up" {
			t.Fatal(got)
		}
	})
}

func TestAutoExitWaitsForReviewHoldAndQueuedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, host, _ := setup(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		first := root.call("delegate", obj{"agent": "pi", "task": "review", "review": true})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "session": "s", "text": l.Prompt})
		w.take()
		w.call("event", obj{"kind": "stop", "session": "s", "text": "submitted"})
		checkOpen := func() {
			t.Helper()
			root.tick()
			time.Sleep(5 * time.Second)
			root.tick()
			if len(h.closed) != 0 {
				t.Fatal("worker closed with unfinished work")
			}
		}
		checkOpen()
		w.call("hold", nil)
		root.call("accept", obj{"task": first["task"]})
		checkOpen()
		w.call("release", nil)
		root.call("send", obj{"to": l.Member, "text": "question"})
		checkOpen()
		w.take()
		root.call("delegate", obj{"queue": first["queue"], "task": "second"})
		checkOpen()
		w.take()
		w.call("complete", obj{"summary": "done"})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 {
			t.Fatalf("worker stayed open after final task: %v", h.closed)
		}
	})
}

func TestAutoExitHonorsTakeoverOnlyForMatchingTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		for i, w := range []client{a, b} {
			w.call("event", obj{"kind": "start", "turn": "current", "text": h.launches[i].Prompt})
			w.call("event", obj{"kind": "stop", "turn": "current", "text": "done"})
		}
		root.tick()
		a.call("event", obj{"kind": "takeover", "turn": "current"})
		b.call("event", obj{"kind": "takeover", "turn": "previous"})
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+h.launches[1].Team+"/block"+h.launches[1].Member {
			t.Fatalf("unexpected worker closures: %v", h.closed)
		}
	})
}

func TestAutoExitRetriesOnlyTheRetiredBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, host, _ := setup(t)
		h := &exitHost{fakeHost: host, err: errTest("Rex unavailable")}
		root.b.host = h
		root.call("delegate", obj{"agent": "agy", "task": "inspect"})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "text": l.Prompt})
		w.take()
		w.call("event", obj{"kind": "stop", "text": "done"})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 {
			t.Fatal("no attempt to close the worker")
		}
		w.bad("receive", nil)
		h.err = nil
		time.Sleep(20 * time.Second)
		root.tick()
		root.tick()
		if len(h.closed) != 2 || h.closed[0] != h.closed[1] {
			t.Fatalf("unexpected close attempts: %v", h.closed)
		}
	})
}

func TestAutoExitRestartsGraceAfterFollowUpAndPreservesManualSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		a.call("complete", obj{"summary": "saved"})
		b.call("complete", obj{"summary": "saved"})
		root.tick()
		b.call("event", obj{"kind": "start", "turn": "manual"})
		b.call("event", obj{"kind": "stop", "turn": "manual", "text": "manual answer"})
		root.call("send", obj{"to": h.launches[0].Member, "text": "clarify"})
		prompt := a.call("next", nil)["prompt"]
		a.call("event", obj{"kind": "start", "turn": "question", "text": prompt})
		a.take()
		time.Sleep(5 * time.Second)
		root.tick()
		a.call("event", obj{"kind": "stop", "turn": "question", "text": "answer"})
		root.tick()
		if len(h.closed) != 0 {
			t.Fatal("closed during a manual session or while the follow-up hook was returning")
		}
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+h.launches[0].Team+"/block"+h.launches[0].Member {
			t.Fatalf("expected only the automatic session to close: %v", h.closed)
		}
	})
}
