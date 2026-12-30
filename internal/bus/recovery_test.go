package bus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type hostWithProbe struct {
	*fakeHost
	probeErr    error
	beforeCheck func()
}

func (h *hostWithProbe) Alive(context.Context, string) (bool, error) { return false, h.probeErr }
func (h *hostWithProbe) Prepare(c context.Context, l Launch, v []string) (string, string, error) {
	if h.beforeCheck != nil {
		f := h.beforeCheck
		h.beforeCheck = nil
		f()
	}
	return h.fakeHost.Prepare(c, l, v)
}
func TestOfflineRecoveryNeedsPositiveEvidence(t *testing.T) {
	r, h, _ := setup(t)
	probe := &hostWithProbe{fakeHost: h, probeErr: errors.New("rex unreachable")}
	r.b.host = probe
	v := r.call("delegate", obj{"agent": "pi", "task": "one"})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	if err := r.b.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state := r.call("read", obj{"ref": v["task"]})["state"]; state != "running" {
		t.Fatal(state)
	}
	probe.probeErr = nil
	if err := r.b.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state := r.call("read", obj{"ref": v["task"]})["state"]; state != "blocked" {
		t.Fatal(state)
	}
	a.bad("complete", obj{"summary": "late answer"})
	r.call("retry", obj{"task": v["task"]})
	r.tick()
	if len(h.launches) != 2 || h.launches[1].Anchor != "" {
		t.Fatal("dead target was reused")
	}
}

func TestCodexTemporaryThreadCannotEndUnboundDelivery(t *testing.T) {
	for _, kind := range []string{"exit", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			root, host, _ := integrationSetup(t)
			root.call("delegate", obj{"agent": "codex", "mode": "write", "plan_ref": root.approved("approved"), "task": "implement"})
			root.tick()
			worker := assignedWriter(root, host.launches[0])
			worker.call("event", obj{"kind": kind, "session": "temporary"})
			if kind == "interrupt" {
				worker.call("block", obj{"text": "real blocker"})
				if got := root.take(); got["text"] != "real blocker" {
					t.Fatal(got)
				}
				return
			}
			worker.call("complete", obj{"summary": "verified"})
			worker.call("event", obj{"kind": "stop", "session": "main", "text": "final"})
			root.tick()
			if got := root.take(); got["task_state"] != "done" || got["text"] != "verified" || len(host.batches) != 1 {
				t.Fatal(got)
			}
		})
	}
}

func TestCodexBindsOnlyDeliveryThreadAndHonorsItsExit(t *testing.T) {
	root, host, _ := setup(t)
	root.call("delegate", obj{"agent": "codex", "task": "inspect"})
	root.tick()
	launch := host.launches[0]
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": "temporary", "text": "Agenta delivery unrelated."})
	worker.call("event", obj{"kind": "start", "session": "main", "turn": "1", "text": launch.Prompt})
	worker.take()
	worker.call("event", obj{"kind": "exit", "session": "temporary"})
	worker.call("event", obj{"kind": "exit", "session": "main"})
	if got := root.take(); got["text"] != "worker exit" {
		t.Fatal(got)
	}
	worker.bad("read", obj{"ref": "self"})
}

func TestCodexRetryDoesNotInheritPreviousTurn(t *testing.T) {
	root, host, _ := setup(t)
	job := root.call("delegate", obj{"agent": "codex", "task": "inspect"})
	root.tick()
	first := root.worker(host.launches[0])
	first.call("event", obj{"kind": "start", "session": "old", "turn": "old-turn", "text": host.launches[0].Prompt})
	first.call("offline", nil)
	root.take()
	root.call("retry", obj{"task": job["task"]})
	root.tick()
	second := root.worker(host.launches[1])
	second.r.CodexThread = "11111111-2222-3333-4444-555555555555"
	second.take()
	second.call("event", obj{"kind": "interrupt", "session": second.r.CodexThread, "turn": "new-turn"})
	if got := root.take(); got["text"] != "worker interrupt" {
		t.Fatal(got)
	}
}

func TestChangedInputBeforeHandoffIsRechecked(t *testing.T) {
	r, h, _ := setup(t)
	probe := &hostWithProbe{fakeHost: h}
	r.b.host = probe
	r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "x", "task": "alpha"}, {"key": "y", "task": "beta", "depends_on": []string{"x"}}}})
	r.tick()
	a := r.worker(h.launches[0])
	m := a.take()
	a.call("complete", obj{"summary": "version one"})
	probe.beforeCheck = func() { r.call("publish", obj{"task": m["task"], "text": "version two"}) }
	r.tick()
	got := a.take()
	if got["type"] != "task.assign" || !strings.Contains(asJSON(got), "version two") {
		t.Fatal(got)
	}
}
func TestWaitingForEachOtherReturnsEarly(t *testing.T) {
	_, a, b, h := pair(t)
	m := a.call("send", obj{"to": h.launches[1].Member, "text": "question one"})
	n := b.call("send", obj{"to": h.launches[0].Member, "text": "question two"})
	c := make(chan error, 2)
	start := time.Now()
	for i, who := range []client{a, b} {
		go func() {
			_, e := who.run("receive", obj{"reply_to": []any{m["id"], n["id"]}[i], "wait_ms": 750})
			c <- e
		}()
	}
	e := <-c
	if e == nil || !strings.Contains(e.Error(), "cycle") || time.Since(start) > 600*time.Millisecond {
		t.Errorf("cyclic wait was not rejected: %v", e)
	}
	a.call("send", obj{"reply_to": n["id"], "text": "answer"})
	b.call("send", obj{"reply_to": m["id"], "text": "answer"})
	if e := <-c; e != nil {
		t.Error(e)
	}
}

func TestWorkerWokenForResultAndDecision(t *testing.T) {
	_, a, _, h := pair(t)
	a.call("delegate", obj{"agent": "pi", "task": "investigate"})
	a.tick()
	child := a.worker(h.launches[2])
	child.take()
	a.call("complete", obj{"summary": "my piece"})
	d := child.call("send", obj{"kind": "decision", "text": "proposal"})
	a.take()
	a.call("send", obj{"reply_to": d["id"], "text": "ok"})
	child.call("complete", obj{"summary": "investigated"})
	for _, c := range []client{a, child} {
		if c.call("next", nil)["prompt"] == "" {
			t.Error("no wakeup")
		}
	}
}
func TestCapacityReturnedOnExit(t *testing.T) {
	r, h, _ := setup(t)
	for i := range 7 {
		r.call("delegate", obj{"agent": "pi", "task": "inspect"})
		r.tick()
		a := r.worker(h.launches[i])
		a.take()
		a.call("complete", obj{"summary": "ok"})
		a.call("offline", nil)
	}
}

func TestDeliveryFenceAfterStaleStop(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "x", "task": "first"}, {"key": "y", "task": "next", "depends_on": []string{"x"}}}})
	r.tick()
	a := r.worker(h.launches[0])
	x := a.take()
	a.call("complete", obj{"summary": "ok"})
	r.tick()
	p := a.call("next", nil)
	a.call("event", obj{"kind": "start", "turn": "t", "text": p["prompt"]})
	y := a.take()
	r.call("publish", obj{"task": x["task"], "text": "different"})
	a.call("event", obj{"kind": "stop", "turn": "t", "text": "unconfirmed"})
	if got := r.call("read", obj{"ref": y["task"]}); got["hold"] != true || got["state"] == "done" {
		t.Fatal(got)
	}
	r.call("refresh", obj{"task": y["task"]})
	if got := events(a.call("receive", obj{"type": "context.updated"})); len(got) != 0 {
		t.Fatal("obsolete dependency warning", got)
	}
	if next := a.call("next", nil); !strings.Contains(asJSON(next), "Agenta delivery") {
		t.Fatal("refreshed worker never woken", next)
	}
}
func TestTaskThreadPrivateAndPublic(t *testing.T) {
	r, a, b, h := pair(t)
	m := a.call("send", obj{"to": h.launches[1].Member, "text": "contract?", "task": h.launches[0].Task})
	b.take()
	reply := b.call("send", obj{"reply_to": m["id"], "text": "use v2"})
	if got := r.call("read", obj{"ref": m["thread"]}); !strings.Contains(asJSON(got), reply["id"].(string)) {
		t.Fatal(got)
	}
	r.bad("send", obj{"reply_to": m["id"], "text": "spoof"})
	a.call("complete", obj{"summary": "result"})
	r.take()
	v := r.call("read", obj{"ref": h.launches[0].Task})
	if v["delivery"] != "acknowledged" {
		t.Fatal("task handoff not inspectable", v)
	}
}
func TestReadCompleteFailureIsRetryable(t *testing.T) {
	r, h, _ := setup(t)
	probe := &failedVerify{fakeHost: h}
	r.b.host = probe
	v := r.call("delegate", obj{"agent": "pi", "task": "test"})
	r.tick()
	a := r.worker(h.launches[0])
	a.call("event", obj{"kind": "start", "text": h.launches[0].Prompt})
	a.take()
	a.call("event", obj{"kind": "stop", "text": "result with failed checks"})
	if got := r.call("read", obj{"ref": v["task"]}); got["state"] != "blocked" {
		t.Fatal(got)
	}
	r.call("retry", obj{"task": v["task"]})
}

type failedVerify struct{ *fakeHost }

func (h *failedVerify) Verify(context.Context, string, string, string) (string, error) {
	return "", errors.New("dirty checkout")
}

func TestRetiredMemberDoesNotBypassCapacity(t *testing.T) {
	r, h, _ := setup(t)
	old := r.call("delegate", obj{"agent": "pi", "task": "first"})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	a.call("complete", obj{"summary": "ok"})
	a.call("offline", nil)
	r.call("delegate", obj{"agent": "codex", "count": 6, "task": "review"})
	r.bad("delegate", obj{"queue": old["queue"], "task": "overflow"})
	r.tick()
	if len(h.launches) != 2 {
		t.Fatal("the full team stalled")
	}
}
func TestRequestReplayAndParallelWriters(t *testing.T) {
	r, a, b, h := pair(t)
	const count = 12
	done := make(chan error, count)
	for i := 0; i < count; i++ {
		go func() {
			writer := a
			writer.r.RequestID = "duplicate"
			_, e := writer.run("send", obj{"to": h.launches[1].Member, "text": "once"})
			done <- e
		}()
	}
	for range count {
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	}
	if len(events(b.call("receive", nil))) != 1 {
		t.Fatal("duplicate posts")
	}
	if len(events(r.call("receive", nil))) != 0 {
		t.Fatal("private post escaped")
	}
}
