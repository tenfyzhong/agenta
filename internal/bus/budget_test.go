package bus

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestBudgetOfflineQueueAllowsIdle(t *testing.T) {
	synctest.Test(t, checkBudgetOfflineQueue)
}

func TestBudgetCountsOneTurnAcrossNativePaneRecycle(t *testing.T) {
	for _, agent := range []string{"agy", "claude"} {
		t.Run(agent, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			r.call("budget.set", obj{"max_assignments": 2})
			d := r.call("discuss.start", obj{"title": "Two Rounds", "topic": "Choose storage", "max_rounds": 2, "participants": []obj{{"key": "store", "agent": agent}}})
			r.tick()
			l := h.launches[0]
			w := r.worker(l)
			const session = "550e8400-e29b-41d4-a716-446655440001"
			w.call("event", obj{"kind": "start", "session": session, "turn": "1", "text": l.Prompt})
			q := w.take()
			confirmAllRequired(w, q)
			w.call("complete", obj{"delivery": q["id"], "summary": "Use SQLite", "stance": "propose"})
			w.call("event", obj{"kind": "stop", "session": session, "turn": "1"})
			r.take()
			r.call("discuss.continue", obj{"discussion": d["discussion"], "guidance": "Check concurrent access."})
			r.tick()
			if err := r.b.update(t.Context(), d["team"].(string), func(tx *transaction) error {
				tx.member(l.Member).ExitAfter = time.Now().Add(-time.Second).UnixMilli()
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick()
			r.tick()
			s := r.call("budget.status", nil)
			if len(h.launches) != 2 || h.launches[1].ResumeSession != session || s["assignments"] != float64(2) || s["missing_cost"] != float64(2) {
				t.Fatalf("launched %d times with usage %v", len(h.launches), s)
			}
		})
	}
}

func TestBudgetQueuedOffersRespectLateCosts(t *testing.T) {
	for _, mode := range []string{"next", "receive", "already_offered"} {
		t.Run(mode, func(t *testing.T) {
			r, h, _ := setup(t)
			r.call("budget.set", obj{"max_assignments": 2, "max_cost_micros": 30})
			job := r.call("delegate", obj{"agent": "pi", "task": "one"})
			r.tick()
			w := r.worker(h.launches[0])
			m := w.take()
			w.call("complete", obj{"summary": "done"})
			r.call("delegate", obj{"queue": job["queue"], "task": "two"})
			r.tick()
			if mode == "already_offered" && w.call("next", nil)["prompt"] == "" {
				t.Fatal("the final reserved assignment must still be available")
			}
			r.call("usage.report", obj{"delivery": m["id"], "cost_micros": 30})
			switch mode {
			case "next":
				if w.call("next", nil)["prompt"] != "" {
					t.Fatal("automatic offer exceeded reported cost")
				}
			case "receive":
				if len(events(w.call("receive", nil))) != 0 {
					t.Fatal("manual offer exceeded reported cost")
				}
			}
			if mode != "already_offered" {
				if len(events(r.call("receive", obj{"type": "budget.exhausted"}))) != 1 {
					t.Fatal("no budget notice")
				}
				r.call("budget.set", obj{"clear": true})
			}
			got := w.take()
			if got["type"] != "task.assign" {
				t.Fatal(got)
			}
			w.call("complete", obj{"summary": "done", "delivery": got["id"]})
		})
	}
}

func checkBudgetOfflineQueue(t *testing.T) {
	r, h, _ := setup(t)
	r.call("budget.set", obj{"max_assignments": 1})
	d := r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "a", "task": "one"}, {"key": "b", "task": "two"}}})
	r.tick()
	w := r.worker(h.launches[0])
	w.take()
	w.call("complete", obj{"summary": "done"})
	w.call("offline", nil)
	r.tick()
	// Allow the last worker's deferred terminal cleanup to finish.
	time.Sleep(2 * time.Second)
	r.tick()
	r.call("receive", nil)
	if busy, err := r.b.hasWork(t.Context(), d["team"].(string)); err != nil || busy {
		t.Fatalf("offline team still running: %v %v", busy, err)
	}
	r.call("budget.set", obj{"clear": true})
	if busy, err := r.b.hasWork(t.Context(), d["team"].(string)); err != nil || !busy {
		t.Fatalf("cleared budget did not reactivate: %v %v", busy, err)
	}
}

func TestBudgetStopsAndResumesWithPersistentCounters(t *testing.T) {
	for _, limit := range []string{"max_assignments", "max_cost_micros", "seconds"} {
		t.Run(limit, func(t *testing.T) {
			r, h, path := setup(t)
			r.call("budget.set", obj{limit: 1})
			r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "a", "task": "one"}, {"key": "b", "task": "two", "depends_on": []string{"a"}}}})
			r.tick()
			w := r.worker(h.launches[0])
			m := w.take()
			w.bad("budget.set", obj{"clear": true})
			w.bad("usage.report", obj{"delivery": m["id"], "cost_micros": -1})
			w.bad("usage.report", obj{"delivery": "other", "cost_micros": 5})
			for range 2 {
				w.call("usage.report", obj{"delivery": m["id"], "cost_micros": 1, "input_tokens": 30})
			}
			w.bad("usage.report", obj{"delivery": m["id"], "cost_micros": 0})
			w.call("complete", obj{"summary": "ok"})
			if limit == "seconds" {
				time.Sleep(1100 * time.Millisecond)
			}
			r.b.Close()
			b, err := Open(path, h)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			r.b = b
			for range 3 {
				r.tick()
			}
			if n := len(events(r.call("receive", obj{"type": "budget.exhausted"}))); n != 1 {
				t.Fatalf("budget events=%d", n)
			}
			s := r.call("budget.status", nil)
			if s["assignments"] != float64(1) || s["reported_cost_micros"] != float64(1) || s["exhausted"] != limit {
				t.Fatal(s)
			}
			r.call("budget.set", obj{"clear": true})
			r.tick()
			s = r.call("budget.status", nil)
			if s["assignments"] != float64(2) || s["missing_cost"] != float64(1) || s["reported_cost_micros"] != float64(1) {
				t.Fatal(s)
			}
		})
	}
}

func TestBudgetParallelBound(t *testing.T) {
	for allowed := 1; allowed <= 6; allowed++ {
		r, h, _ := setup(t)
		r.call("budget.set", obj{"max_assignments": allowed})
		var tasks []obj
		for i := 0; i < 6; i++ {
			tasks = append(tasks, obj{"key": string(rune('a' + i)), "task": "inspect"})
		}
		r.call("delegate", obj{"agent": "pi", "count": 6, "tasks": tasks})
		r.tick()
		if len(h.launches) != allowed {
			t.Fatalf("%d workers launched for %d slots", len(h.launches), allowed)
		}
		for i, l := range h.launches {
			w := r.worker(l)
			w.take()
			w.call("complete", obj{"summary": "done", "usage": obj{"output_tokens": i + 1}})
		}
		status := r.call("budget.status", nil)
		teams, err := r.b.ListDashboard(t.Context())
		if err != nil || len(teams) != 1 {
			t.Fatal(teams, err)
		}
		snap, err := r.b.dashboardSnapshot(t.Context(), teams[0].ID, "")
		if err != nil || snap.Usage.Assignments != int64(allowed) || snap.Usage.MissingCost != int64(allowed) || snap.BudgetStop != "max_assignments" {
			t.Fatal(snap, err)
		}
		var sum int64
		for _, worker := range snap.Workers {
			sum += worker.Usage.Output
		}
		if sum != snap.Usage.Output || sum != int64(allowed*(allowed+1)/2) {
			t.Fatalf("worker usage sum %d, team %v", sum, snap.Usage)
		}
		if status["reported_output_tokens"] != float64(allowed*(allowed+1)/2) || status["missing_cost"] != float64(allowed) {
			t.Fatal(status)
		}
	}
}
