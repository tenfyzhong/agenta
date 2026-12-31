package bus

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type fakeHost struct {
	launches []Launch
	renamed  map[string]string
	dirty    bool
}

func (f *fakeHost) Prepare(ctx context.Context, l Launch, commits []string) (string, string, error) {
	if f.dirty {
		return "", "", errTest("dirty worktree")
	}
	return l.Root, "base", nil
}
func (f *fakeHost) Start(_ context.Context, l Launch) (string, string, error) {
	f.launches = append(f.launches, l)
	return "block" + l.Member, "session:" + l.Team, nil
}
func (*fakeHost) CloseWorker(context.Context, string, string) error { return nil }
func (*fakeHost) CleanupSession(context.Context, string, string, []string) (bool, error) {
	return false, nil
}
func (*fakeHost) DestroyEmptySession(context.Context, string) (bool, error) {
	return false, nil
}
func (f *fakeHost) Rename(_ context.Context, block, title string) error {
	if f.renamed == nil {
		f.renamed = make(map[string]string)
	}
	f.renamed[block] = title
	return nil
}
func (f *fakeHost) Verify(_ context.Context, dir, mode, base string) (string, error) {
	if mode == "write" {
		return "verified", nil
	}
	return "", nil
}
func (*fakeHost) Target(context.Context, string) (string, string, error) {
	return "refs/heads/test", "initial", nil
}
func (*fakeHost) Integrate(_ context.Context, _, _, _ string, commits []string) (workspace.Integration, error) {
	applied := make(map[string]string)
	for _, c := range commits {
		applied[c] = c
	}
	return workspace.Integration{Head: "integrated", Applied: applied}, nil
}
func (*fakeHost) Contains(context.Context, string, string, string, string) error { return nil }
func (f *fakeHost) Wake(context.Context, string, string, string) error           { return errTest("unsupported") }

type errTest string

func (e errTest) Error() string { return string(e) }

type obj = map[string]any
type client struct {
	t *testing.T
	b *Broker
	r Request
}

func (c client) run(method string, p obj) (obj, error) {
	c.t.Helper()
	c.r.Method = method
	if p == nil {
		p = obj{}
	}
	c.r.Params, _ = json.Marshal(p)
	v, e := c.b.Handle(context.Background(), c.r)
	if e != nil {
		return nil, e
	}
	raw, _ := json.Marshal(v)
	var r obj
	if err := json.Unmarshal(raw, &r); err != nil {
		c.t.Fatal(err)
	}
	return r, nil
}
func (c client) call(method string, p obj) obj {
	c.t.Helper()
	v, e := c.run(method, p)
	if e != nil {
		c.t.Fatalf("%s: %v", method, e)
	}
	return v
}
func (c client) bad(method string, p obj) {
	c.t.Helper()
	if v, e := c.run(method, p); e == nil {
		c.t.Fatalf("%s should have failed: %v", method, v)
	}
}
func (c client) worker(l Launch) client { return client{c.t, c.b, Request{Token: l.Token}} }
func setup(t *testing.T) (client, *fakeHost, string) {
	t.Helper()
	d := t.TempDir()
	path := filepath.Join(d, "state.db")
	h := &fakeHost{}
	b, e := Open(path, h)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = b.Close() })
	return client{t, b, Request{Root: "s1", Directory: d}}, h, path
}
func (c client) tick() {
	c.t.Helper()
	if e := c.b.Tick(context.Background()); e != nil {
		c.t.Fatal(e)
	}
}
func events(m obj) []any {
	if m["events"] == nil {
		return nil
	}
	return m["events"].([]any)
}
func (c client) take() obj {
	c.t.Helper()
	v := events(c.call("receive", nil))
	if len(v) != 1 {
		c.t.Fatalf("want one event: %+v", v)
	}
	return v[0].(obj)
}
func pair(t *testing.T) (client, client, client, *fakeHost) {
	t.Helper()
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "codex", "count": 2, "tasks": []obj{{"key": "a", "task": "alpha"}, {"key": "b", "task": "beta"}}})
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("launches %v", h.launches)
	}
	a, b := r.worker(h.launches[0]), r.worker(h.launches[1])
	a.take()
	b.take()
	return r, a, b, h
}
func TestRoutingThreadsAndPermissions(t *testing.T) {
	r, a, b, h := pair(t)
	x, y := h.launches[0], h.launches[1]
	a.bad("send", obj{"from": y.Member, "to": x.Member, "text": "spoof"})
	a.bad("cancel", obj{"task": y.Task})
	other := r
	other.r.Root = "other"
	other.bad("read", obj{"ref": x.Member})
	other.bad("send", obj{"to": x.Member, "text": "unauthorized"})
	m := a.call("send", obj{"to": y.Member, "task": x.Task, "kind": "question", "text": "signature?"})
	n := a.call("send", obj{"to": y.Member, "text": "schema?"})
	if len(events(r.call("receive", nil))) != 0 {
		t.Fatal("peer question leaked to parent")
	}
	got := events(b.call("receive", nil))
	if len(got) != 2 || got[0].(obj)["id"] != m["id"] {
		t.Fatal(got)
	}
	b.call("send", obj{"reply_to": n["id"], "text": "second"})
	b.call("send", obj{"reply_to": m["id"], "text": "first"})
	v := events(a.call("receive", obj{"reply_to": m["id"]}))
	if len(v) != 1 || v[0].(obj)["thread"] != m["thread"] || v[0].(obj)["text"] != "first" {
		t.Fatal(v)
	}
	if got := a.take(); got["text"] != "second" {
		t.Fatal(got)
	}
	if !strings.Contains(asJSON(r.call("read", obj{"ref": x.Task, "view": "threads"})), m["thread"].(string)) {
		t.Fatal("missing public thread")
	}
	if len(events(r.call("receive", nil))) != 0 {
		t.Fatal("peer reply marked task complete")
	}
}
func asJSON(x any) string { b, _ := json.Marshal(x); return string(b) }
func TestIdempotentRestartAndUncertain(t *testing.T) {
	r, h, p := setup(t)
	r.r.RequestID = "k1"
	req := obj{"agent": "codex", "task": "review"}
	one := r.call("delegate", req)
	two := r.call("delegate", req)
	if asJSON(one) != asJSON(two) {
		t.Fatal(one, two)
	}
	r.bad("delegate", obj{"agent": "codex", "task": "different"})
	r.tick()
	l := h.launches[0]
	if e := r.b.Close(); e != nil {
		t.Fatal(e)
	}
	b, e := Open(p, h)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = b.Close() }()
	r.b = b
	r.r.RequestID = ""
	r.tick()
	if len(h.launches) != 1 {
		t.Fatal("uncertain launch repeated")
	}
	a := r.worker(l)
	if got := a.take(); got["text"] != "review" {
		t.Fatal(got)
	}
	a.call("complete", obj{"summary": "ok"})
	if r.take()["type"] != "task.result" {
		t.Fatal("lost result")
	}
}
func TestDAGContextAndHold(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	r, h, _ := setup(t)
	r.bad("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "x", "task": "x", "depends_on": []string{"x"}}}})
	r.call("delegate", obj{"agent": "pi", "count": 2, "role": "developer", "tasks": []obj{{"key": "x", "task": "alpha"}, {"key": "y", "task": "beta"}, {"key": "z", "task": "combine", "depends_on": []string{"x", "y"}}}})
	r.tick()
	x, y := h.launches[0], h.launches[1]
	a, b := r.worker(x), r.worker(y)
	a.take()
	b.take()
	a.call("complete", obj{"summary": "first evidence"})
	r.tick()
	if len(events(a.call("receive", nil))) != 0 {
		t.Fatal("early join")
	}
	b.call("complete", obj{"summary": "second evidence"})
	r.tick()
	v := a.take()
	if v["text"] != "combine" || !strings.Contains(asJSON(v), "first evidence") || !strings.Contains(asJSON(v), "second evidence") {
		t.Fatal(v)
	}
	draft := a.call("result.prepare", nil)
	if err := os.WriteFile(draft["path"].(string), []byte("old report"), 0600); err != nil {
		t.Fatal(err)
	}
	r.call("publish", obj{"task": x.Task, "text": "changed contract"})
	a.bad("complete", obj{"delivery": v["id"], "summary": "old"})
	r.call("refresh", obj{"task": v["task"]})
	a.bad("complete", obj{"summary": "stale", "result_ref": draft["result_ref"]})
	a.call("complete", obj{"delivery": v["id"], "summary": "new"})
	got := events(r.call("receive", nil))
	if len(got) != 2 || got[0].(obj)["task"] != y.Task || got[1].(obj)["text"] != "new" {
		t.Fatal("obsolete dependency result or blocker", got)
	}
	if got := events(a.call("receive", obj{"type": "context.updated"})); len(got) != 0 {
		t.Fatal("obsolete dependency warning", got)
	}
	if len(h.launches) != 2 {
		t.Fatal("worker not reused")
	}
}
func TestInterruptAndHuman(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "claude", "task": "inspect"})
	r.tick()
	l := h.launches[0]
	a := r.worker(l)
	a.call("event", obj{"kind": "start", "session": "s", "turn": "1", "text": l.Prompt})
	a.take()
	a.call("event", obj{"kind": "stop", "session": "s", "turn": "wrong", "text": "stale"})
	if len(events(r.call("receive", nil))) > 0 {
		t.Fatal("stale callback")
	}
	a.call("event", obj{"kind": "stop", "session": "s", "turn": "1", "text": "reply"})
	r.take()
	a.call("event", obj{"kind": "start", "session": "s", "turn": "2", "text": "human input"})
	r.call("send", obj{"to": l.Member, "text": "follow up"})
	if p := a.call("next", nil)["prompt"]; p != "" {
		t.Fatal("draft interrupted")
	}
	a.call("event", obj{"kind": "stop", "session": "s", "turn": "2", "text": "private"})
	if len(events(r.call("receive", nil))) > 0 {
		t.Fatal("manual reply leaked")
	}
	if next := a.call("next", nil); next["prompt"] != "" || next["taken_over"] != true {
		t.Fatal("automatic delivery after a manual turn", next)
	}
	if a.call("next", obj{"manual": true})["prompt"] == "" {
		t.Fatal("no explicit idle delivery during takeover")
	}
}
func TestConcurrentWait(t *testing.T) {
	r, a, _, _ := pair(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		if _, e := a.run("complete", obj{"summary": "async"}); e != nil {
			t.Error(e)
		}
	}()
	v := r.call("receive", obj{"wait_ms": 1000})
	wg.Wait()
	if len(events(v)) != 1 {
		t.Fatal(v)
	}
}

func TestDecisionsAndExplicitReview(t *testing.T) {
	r, h, _ := setup(t)
	resp := r.call("delegate", obj{"agent": "omp", "task": "design", "review": true})
	r.tick()
	a := r.worker(h.launches[0])
	if x := a.take(); x["mode"] != "read" {
		t.Fatal(x)
	}
	d := a.call("send", obj{"kind": "decision", "text": "which API?"})
	if r.take()["type"] != "decision.request" {
		t.Fatal("missing escalation")
	}
	r.call("send", obj{"reply_to": d["id"], "text": "use v2"})
	if a.take()["type"] != "decision.response" {
		t.Fatal("missing decision")
	}
	a.call("complete", obj{"summary": "ready"})
	if got := r.call("read", obj{"ref": resp["task"]}); got["state"] != "review" {
		t.Fatal(got)
	}
	r.call("accept", obj{"task": resp["task"]})
}
func TestRecoveryDuringPrepareAndExpiredToken(t *testing.T) {
	r, h, path := setup(t)
	v := r.call("delegate", obj{"agent": "pi", "task": "work"})
	key := r.call("read", obj{"ref": "team"})["team"].(string)
	if err := r.b.update(context.Background(), key, func(tx *transaction) error {
		a := tx.Members[1]
		j := tx.Tasks[0]
		j.State = "preparing"
		j.Worker = a.ID
		a.Active = j.ID
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if e := r.b.Close(); e != nil {
		t.Fatal(e)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	r.b = b
	r.tick()
	if len(h.launches) != 1 {
		t.Fatal("reservation stranded after restart")
	}
	a := r.worker(h.launches[0])
	a.call("offline", nil)
	a.bad("read", obj{"ref": "team"})
	r.call("retry", obj{"task": v["task"]})
	r.tick()
	if len(h.launches) != 2 {
		t.Fatal("not re-launched")
	}
}
func TestCancellationAndTransferFence(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "pi", "task": "work"})
	r.tick()
	l := h.launches[0]
	a := r.worker(l)
	a.take()
	a.bad("delegate", obj{"agent": "codex", "mode": "write", "task": "write from read"})
	a.call("delegate", obj{"agent": "claude", "task": "nested"})
	r.tick()
	b := r.worker(h.launches[1])
	b.take()
	b.bad("delegate", obj{"agent": "codex", "task": "too deep"})
	r.call("cancel", obj{"task": l.Task})
	a.bad("complete", obj{"summary": "late"})
	if a.take()["type"] != "task.cancel" {
		t.Fatal("lost cancel")
	}
}
func TestMessageFollowupCannotCompleteNextTask(t *testing.T) {
	r, h, _ := setup(t)
	d := r.call("delegate", obj{"agent": "pi", "task": "first"})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	a.call("complete", obj{"summary": "one"})
	r.take()
	q := r.call("send", obj{"to": d["agent"], "text": "old question"})
	r.call("delegate", obj{"queue": d["queue"], "task": "second"})
	r.tick()
	p := a.call("next", nil)
	if !strings.Contains(asJSON(p), q["id"].(string)) {
		t.Fatal(p)
	}
	a.call("event", obj{"kind": "start", "session": "p", "turn": "1", "text": p["prompt"]})
	if e := a.take(); e["type"] != "message.question" {
		t.Fatal(e)
	}
	a.call("event", obj{"kind": "stop", "session": "p", "turn": "1", "text": "answer"})
	if e := r.take(); e["type"] != "message.reply" {
		t.Fatal(e)
	}
	r.tick()
	if e := a.take(); e["text"] != "second" {
		t.Fatal(e)
	}
}

func TestOfferedQuestionReservesWorkerUntilAnswerOrInterrupt(t *testing.T) {
	for _, interrupt := range []bool{true, false} {
		r, h, _ := setup(t)
		d := r.call("delegate", obj{"agent": "pi", "task": "first"})
		r.tick()
		w := r.worker(h.launches[0])
		w.take()
		w.call("complete", obj{"summary": "first"})
		r.take()
		q := r.call("send", obj{"to": d["agent"], "text": "clarify"})
		next := r.call("delegate", obj{"queue": d["queue"], "task": "next"})
		r.tick()
		prompt := w.call("next", nil)["prompt"]
		if !interrupt {
			if got := events(w.call("receive", obj{"task": next["task"]})); len(got) != 0 {
				t.Fatal("filtered receive stole the offered turn")
			}
		}
		w.call("event", obj{"kind": "start", "text": prompt, "turn": "q"})
		w.take()
		if interrupt {
			w.call("event", obj{"kind": "interrupt", "turn": "q"})
			if got := w.call("read", obj{"ref": q["id"]}); got["state"] != "uncertain" {
				t.Fatal("interrupted question lost", got)
			}
		} else {
			w.call("event", obj{"kind": "stop", "turn": "q", "text": "answered"})
		}
		if got := w.call("next", nil)["prompt"]; got == "" {
			t.Fatal("successor stalled behind a finished turn")
		}
	}
}

func TestWorkerCompletionRepliesToDecision(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "pi", "task": "research"})
	r.tick()
	parent := r.worker(h.launches[0])
	parent.take()
	parent.call("delegate", obj{"agent": "pi", "task": "child"})
	r.tick()
	child := r.worker(h.launches[1])
	child.take()
	parent.call("complete", obj{"summary": "reported"})
	q := child.call("send", obj{"kind": "decision", "text": "which?"})
	parent.call("next", nil)
	parent.take()
	parent.call("complete", obj{"delivery": q["id"], "summary": "A"})
	if got := child.take(); got["type"] != "decision.response" || got["reply_to"] != q["id"] {
		t.Fatal("wrong decision event", got)
	}
}

func TestPrivateTurnDoesNotStealOffer(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "claude", "task": "start"})
	r.tick()
	l := h.launches[0]
	a := r.worker(l)
	a.call("event", obj{"kind": "start", "session": "s", "turn": "manual", "text": "draft"})
	a.call("event", obj{"kind": "stop", "session": "s", "turn": "manual", "text": "private"})
	a.call("event", obj{"kind": "start", "session": "s", "turn": "real", "text": l.Prompt})
	a.take()
	a.call("event", obj{"kind": "stop", "session": "s", "turn": "real", "text": "public"})
	got := r.take()
	if got["text"] != "public" {
		t.Fatal(got)
	}
}
func TestParentHoldAndCancelWithoutInput(t *testing.T) {
	r, h, _ := setup(t)
	x := r.call("delegate", obj{"agent": "codex", "task": "review"})
	r.call("hold", obj{"agent": x["agent"]})
	r.tick()
	if len(h.launches) > 0 {
		t.Fatal("launched held agent")
	}
	r.call("release", obj{"agent": x["agent"]})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	a.call("complete", obj{"summary": "ok"})
	r.call("send", obj{"to": x["agent"], "text": "further detail?"})
	a.call("hold", nil)
	if a.call("next", nil)["prompt"] != "" {
		t.Fatal("delivered while held")
	}
	a.call("release", nil)
}
func TestFailedTaskNeverUnlocksFollower(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "x", "task": "one"}, {"key": "y", "task": "two", "depends_on": []string{"x"}}}})
	r.tick()
	a := r.worker(h.launches[0])
	m := a.take()
	a.call("fail", obj{"text": "invalid input"})
	r.tick()
	if e := r.take(); e["type"] != "task.failed" {
		t.Fatal(e)
	}
	if p := a.call("next", nil)["prompt"]; p != "" {
		t.Fatal(p)
	}
	r.call("retry", obj{"task": m["task"]})
	r.tick()
	n := a.take()
	if n["task"] != m["task"] || n["execution"] == m["execution"] {
		t.Fatal(m, n)
	}
}
func TestReadAndReplyBounds(t *testing.T) {
	r, a, b, h := pair(t)
	m := a.call("send", obj{"to": h.launches[1].Member, "text": "private"})
	r.bad("read", obj{"ref": m["id"]})
	b.take()
	b.call("send", obj{"reply_to": m["id"], "text": "answer"})
	r.call("send", obj{"to": h.launches[1].Member, "text": strings.Repeat("x", 65000)})
	got := b.take()
	if len(got["text"].(string)) > 1200 || got["ref"] == nil {
		t.Fatal("large answer leaked into default receive")
	}
}
