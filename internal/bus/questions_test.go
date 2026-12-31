package bus

import (
	"strings"
	"testing"
	"time"
)

func TestQuestionPausesAndContinuesSameExecution(t *testing.T) {
	r, a, b, h := pair(t)
	task, peer := h.launches[0].Task, h.launches[1].Member
	before := r.call("read", obj{"ref": task})
	ask := a.call("send", obj{
		"to": peer, "text": "Which API version?", "pause": obj{"delivery": before["message"], "timeout_seconds": 30},
	})
	if got := r.call("read", obj{"ref": task}); got["state"] != "waiting_reply" || got["awaiting_reply"] != ask["id"] {
		t.Fatalf("task did not yield: %#v", got)
	}
	if got := a.call("question.status", obj{"ref": ask["id"]}); got["status"] != "queued" {
		t.Fatalf("question status: %#v", got)
	}
	a.bad("complete", obj{"delivery": before["message"], "summary": "Old turn cannot complete"})
	b.take()
	if got := a.call("question.status", obj{"ref": ask["id"]}); got["status"] != "awaiting_reply" {
		t.Fatalf("question receipt: %#v", got)
	}
	reply := b.call("send", obj{"reply_to": ask["id"], "text": "Use v2"})
	r.tick()
	var continued obj
	for _, event := range events(a.call("receive", nil)) {
		if event.(obj)["type"] == "task.assign" {
			continued = event.(obj)
		}
	}
	if continued["id"] == before["message"] || continued["execution"] != before["execution"] || continued["task"] != task || continued["reply_ref"] != reply["id"] {
		t.Fatalf("continuation used the wrong delivery, execution, task, or reply: %#v", continued)
	}
	a.bad("complete", obj{"delivery": before["message"], "summary": "Late report"})
	a.call("complete", obj{"delivery": continued["id"], "summary": "Used v2"})
	if got := a.call("question.status", obj{"ref": ask["id"]}); got["status"] != "resumed" {
		t.Fatalf("question status: %#v", got)
	}
}

func TestQuestionCyclesAndLateReplies(t *testing.T) {
	for _, end := range []string{"cancel", "expire"} {
		t.Run(end, func(t *testing.T) {
			r, a, b, h := pair(t)
			task := h.launches[0].Task
			before := r.call("read", obj{"ref": task})
			peerBefore := r.call("read", obj{"ref": h.launches[1].Task})
			params := obj{"to": h.launches[1].Member, "text": "Question", "pause": obj{"delivery": before["message"], "timeout_seconds": 30}}
			ask := a.call("send", params)
			for range 2 {
				got := b.call("send", obj{"to": h.launches[0].Member, "text": "Cycle", "pause": obj{"delivery": peerBefore["message"]}})
				if got["status"] != "cycle_detected" || got["id"] != nil {
					t.Fatalf("cycle did not return a rejection receipt: %#v", got)
				}
			}
			if got := r.call("read", obj{"ref": h.launches[1].Task}); got["state"] != "running" || got["awaiting_reply"] != nil {
				t.Fatalf("cycle added a wait edge: %#v", got)
			}
			if got := events(a.call("receive", obj{"type": "message.question"})); len(got) != 0 {
				t.Fatalf("cycle reached the other worker's mailbox: %#v", got)
			}
			notice := r.take()
			if notice["type"] != "task.reply_required" || notice["task"] != h.launches[1].Task ||
				!strings.Contains(notice["text"].(string), "cycle") {
				t.Fatalf("wrong cycle notice: %#v", notice)
			}
			if got := events(r.call("receive", nil)); len(got) != 0 {
				t.Fatalf("repeated cycle created duplicate notices: %#v", got)
			}
			if end == "cancel" {
				r.call("cancel", obj{"task": task})
			} else {
				if _, err := r.b.db.Exec("UPDATE question_waits SET deadline=? WHERE ref=?", time.Now().Add(-time.Second).Unix(), ask["id"]); err != nil {
					t.Fatal(err)
				}
				r.tick()
				notice := r.take()
				if notice["type"] != "task.reply_required" || notice["task"] != task {
					t.Fatalf("wrong timeout notice: %#v", notice)
				}
			}
			b.call("send", obj{"reply_to": ask["id"], "text": "Late reply"})
			r.tick()
			want := "cancelled"
			if end == "expire" {
				want = "expired"
			}
			if got := a.call("question.status", obj{"ref": ask["id"]}); got["status"] != want {
				t.Fatalf("late reply changed %s wait: %#v", want, got)
			}
			if end == "expire" {
				r.call("question.resolve", obj{"ref": ask["id"], "text": "Use v1"})
				r.tick()
				if got := r.call("read", obj{"ref": task}); got["state"] != "assigned" || got["execution"] != before["execution"] {
					t.Fatalf("owner resolution did not resume the task: %#v", got)
				}
			}
		})
	}
}

func TestQuestionResumeWaitsForNativeTurnAndHandback(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "agy", "task": "Ask and resume"})
	r.tick()
	l := h.launches[0]
	a := r.worker(l)
	a.call("event", obj{"kind": "start", "session": "a102f7a7-1c4c-402b-a82b-796496ad097c", "turn": "original", "text": l.Prompt})
	delivery := a.take()
	ask := a.call("send", obj{"kind": "decision", "text": "Choose a version", "pause": obj{"delivery": delivery["id"]}})
	r.call("send", obj{"reply_to": ask["id"], "text": "Use v2"})
	r.tick()
	if got := r.call("read", obj{"ref": l.Task}); got["state"] != "waiting_reply" {
		t.Fatalf("reply overlapped a native turn: %#v", got)
	}
	a.call("event", obj{"kind": "stop", "session": "a102f7a7-1c4c-402b-a82b-796496ad097c", "turn": "original", "text": "Waiting for reply"})
	a.call("event", obj{"kind": "start", "session": "a102f7a7-1c4c-402b-a82b-796496ad097c", "turn": "manual", "text": "Human presses enter"})
	r.bad("handback", obj{"agent": l.Member})
	a.call("event", obj{"kind": "stop", "session": "a102f7a7-1c4c-402b-a82b-796496ad097c", "turn": "manual", "text": "Manual turn ended"})
	r.tick()
	if got := r.call("read", obj{"ref": l.Task}); got["state"] != "waiting_reply" {
		t.Fatalf("automation took control after a manual turn: %#v", got)
	}
	if got := r.call("handback", obj{"agent": l.Member}); got["taken_over"] != false {
		t.Fatalf("handback did not reset takeover: %#v", got)
	}
	r.tick()
	if got := r.call("read", obj{"ref": l.Task}); got["state"] != "assigned" {
		t.Fatalf("owner handback did not restore delivery: %#v", got)
	}
}

func TestQuestionResumeAcrossDaemonRestart(t *testing.T) {
	r, h, path := setup(t)
	r.call("delegate", obj{"agent": "pi", "task": "Use the decided API"})
	r.tick()
	l := h.launches[0]
	worker := r.worker(l)
	first := worker.take()
	question := worker.call("send", obj{"kind": "decision", "text": "Choose a version", "pause": obj{"delivery": first["id"]}})
	if err := r.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	r.b, worker.b = b, b
	if got := r.call("read", obj{"ref": l.Task}); got["state"] != awaitingPeerReply {
		t.Fatalf("broker restart lost the task wait: %#v", got)
	}
	r.take()
	reply := r.call("send", obj{"reply_to": question["id"], "text": "Use version 2"})
	r.tick()
	got := events(worker.call("receive", obj{"type": "task.assign"}))
	if len(got) != 1 || got[0].(obj)["execution"] != first["execution"] || got[0].(obj)["reply_ref"] != reply["id"] {
		t.Fatalf("broker restart lost the answer or execution: %#v", got)
	}
}

func TestQuestionReadContinuationResumesManualInbox(t *testing.T) {
	r, h, _ := setup(t)
	result := r.call("delegate", obj{"agent": "agy", "task": "Read schema"})
	r.tick()
	l := h.launches[0]
	worker := r.worker(l)
	session := "a102f7a7-1c4c-402b-a82b-796496ad097c"
	worker.call("event", obj{"kind": "start", "session": session, "turn": "original", "text": l.Prompt})
	first := worker.take()
	ask := worker.call("send", obj{"kind": "decision", "text": "Which version?", "pause": obj{"delivery": first["id"]}})
	worker.call("event", obj{"kind": "stop", "session": session, "turn": "original", "text": "Waiting for reply"})
	r.take()
	reply := r.call("send", obj{"reply_to": ask["id"], "text": "Use version 2"})
	r.tick()
	if err := r.b.update(t.Context(), result["team"].(string), func(tx *transaction) error {
		a := tx.member(l.Member)
		if a.ExitTask != l.Task {
			t.Fatalf("no continuation was staged for native handoff: %+v", a)
		}
		a.ExitAfter = time.Now().Add(-time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.tick()
	if len(h.launches) != 2 || h.launches[1].ResumeSession != session || h.launches[1].Member != l.Member {
		t.Fatalf("continuation did not reuse the native session: %#v", h.launches)
	}
	worker.bad("receive", nil)
	follow := r.worker(h.launches[1])
	page := events(follow.call("receive", obj{"type": "task.assign"}))
	if len(page) != 1 || page[0].(obj)["execution"] != first["execution"] || page[0].(obj)["reply_ref"] != reply["id"] {
		t.Fatalf("wrong resumed execution or answer: %#v", page)
	}
}

func TestReplyWaitCycleInvariant(t *testing.T) {
	// Enumerate every directed three-agent wait graph, including cycles
	// that do not contain the asker. A proposed edge cannot enter a cycle.
	actors := []string{"", "alice", "bob", "charlie"}
	for a := range actors {
		for b := range actors {
			for c := range actors {
				edges := map[string]string{"alice": actors[a], "bob": actors[b], "charlie": actors[c]}
				for _, to := range actors[1:] {
					seen := map[string]bool{"alice": true}
					target := to
					for len(seen) <= 3 && target != "" && !seen[target] {
						seen[target] = true
						target = edges[target]
					}
					want := target != ""
					got := replyWouldCycle("alice", to, func(id string) string { return edges[id] })
					if got != want {
						t.Fatalf("graph %v from alice to %s: got %t, want %t", edges, to, got, want)
					}
				}
			}
		}
	}
}
