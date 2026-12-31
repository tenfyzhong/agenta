package bus

import (
	"fmt"
	"strings"
	"testing"
)

type loopFixture struct {
	gitDAGFixture
	job    obj
	writer Launch
}

func newLoop(t *testing.T, provider string, max int, manual bool) loopFixture {
	return newReviewPair(t, provider, "omp", max, manual)
}

func newReviewPair(t *testing.T, provider, reviewer string, max int, manual bool) loopFixture {
	f := newGitDAGRepo(t)
	r := f.owner
	policy := obj{"mode": "until_pass"}
	if max > 0 {
		policy["max_rounds"] = max
	}
	job := r.call("delegate", obj{
		"agent": provider, "mode": "write", "task_key": "api", "plan_ref": r.mappedPlan(),
		"review_loop": policy, "reviewer": obj{"agent": reviewer}, "review": manual,
	})
	if asJSON(job["review_loop"]) != asJSON(policy) || job["reviewer"].(obj)["provider"] != reviewer {
		t.Fatal(job)
	}
	r.tick()
	return loopFixture{f, job, f.host.launches[0]}
}

func (f loopFixture) info() obj { return f.owner.call("read", obj{"ref": f.job["task"]}) }

func (f loopFixture) submit(round int, content, evidence string) string {
	r := f.owner
	w := r.worker(f.writer)
	a := w.take()
	if round > 1 && a["feedback_ref"] == nil {
		r.t.Fatal("lost feedback", a)
	}
	w.readAssignment(a)
	w.call("plan.check", obj{"delivery": a["id"], "assessment": "checked"})
	dir := f.writer.Dir
	if round == 1 {
		gitDAGCommit(r.t, dir, "impl", content)
	} else {
		gitDAGFile(r.t, dir, "impl", content)
		gitDAGCommand(r.t, dir, "commit", "-as", "--amend", "-m", fmt.Sprintf("Update %d", round))
	}
	commit := gitDAGCommand(r.t, dir, "rev-parse", "HEAD")
	w.call("complete", obj{"delivery": a["id"], "summary": "candidate", "evidence": obj{"R1": evidence}})
	r.tick()
	return commit
}

func (f loopFixture) verdict(round int, commit, verdict string) {
	r := f.owner
	var launch Launch
	for _, l := range f.host.launches {
		if l.Member == f.job["reviewer"].(obj)["agent"] {
			launch = l
		}
	}
	if launch.Mode != "read" || launch.Dir == f.writer.Dir {
		r.t.Fatal("missing independent reviewer")
	}
	rev := r.worker(launch)
	a := rev.take()
	if a["review_commit"] != commit || a["review_base"] != f.base || a["review_round"] != float64(round) || (round > 1 && a["feedback_ref"] == nil) {
		r.t.Fatal(a)
	}
	rev.readAssignment(a)
	report := obj{"delivery": a["id"], "summary": "checked duplicates", "evidence": obj{"R1": "duplicate case"}, "verdict": verdict}
	rev.bad("complete", report)
	report["reviewed_commit"] = f.base
	rev.bad("complete", report)
	report["reviewed_commit"] = commit
	rev.call("complete", report)
	rev.bad("complete", report)
}

func TestReviewLoopUntilPass(t *testing.T) {
	f := newLoop(t, "pi", 0, false)
	r := f.owner
	if asJSON(f.info()["review_loop"]) != asJSON(f.job["review_loop"]) {
		t.Fatal("policy changed on read")
	}
	for round := 1; round <= 6; round++ {
		c := f.submit(round, fmt.Sprint(round), "tests")
		if got := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); got != f.base {
			t.Fatal("early integration", got)
		}
		if round < 6 {
			f.verdict(round, c, "gaps")
			r.bad("accept", obj{"task": f.job["task"]})
			if got := events(r.call("receive", nil)); len(got) != 0 {
				t.Fatal("unexpected root wake", got)
			}
		} else {
			f.verdict(round, c, "pass")
		}
		r.tick()
	}
	info := f.info()
	if info["state"] != "done" || len(info["review_history"].([]any)) != 6 || gitDAGCommand(t, f.root, "show", "HEAD:impl") != "6" {
		t.Fatal(info)
	}
	snap, err := r.b.dashboardSnapshot(t.Context(), f.job["team"].(string))
	if err != nil || !strings.Contains(asJSON(snap.Tasks[0]), "review_history") {
		t.Fatal(snap, err)
	}
	if r.take()["type"] != "task.result" {
		t.Fatal("expected integration")
	}
}

func TestReviewLoopPauseAndResume(t *testing.T) {
	for _, tc := range []struct {
		name       string
		limit      int
		contents   []string
		reviewLast bool
	}{
		{"budget", 1, []string{"a"}, true},
		{"oscillation", 0, []string{"a", "b", "a"}, false},
		{"unchanged", 0, []string{"a", "a"}, false},
		{"evidence", 0, []string{"a", "a"}, true},
		{"owner", 0, []string{"a"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoop(t, "pi", tc.limit, true)
			r := f.owner
			ctl := obj{"task": f.job["task"]}
			var commit string
			for i, v := range tc.contents {
				evidence := "tests"
				if tc.name == "evidence" && i > 0 {
					evidence = "new run"
				}
				commit = f.submit(i+1, v, evidence)
				if tc.name == "owner" {
					r.call("pause", ctl)
				}
				if tc.reviewLast || i < len(tc.contents)-1 {
					f.verdict(i+1, commit, "gaps")
				}
			}
			if r.take()["type"] != "task.review" || f.info()["review_paused"] != true {
				t.Fatal(f.info())
			}
			r.bad("accept", ctl)
			r.call("resume", ctl)
			n := len(tc.contents)
			if tc.reviewLast {
				n++
				commit = f.submit(n, "fixed", "tests")
			} else {
				r.tick()
			}
			f.verdict(n, commit, "pass")
			r.tick()
			if f.info()["state"] != "review" || r.take()["type"] != "task.review" {
				t.Fatal(f.info())
			}
			r.call("accept", ctl)
			r.tick()
			if f.info()["state"] != "done" {
				t.Fatal(f.info())
			}
		})
	}
}

func TestReviewLoopManualRestart(t *testing.T) {
	f := newLoop(t, "agy", 0, false)
	r := f.owner
	c := f.submit(1, "broken", "first")
	f.verdict(1, c, "gaps")
	restartManualWorker(t, r, &f.host.fakeHost, f.job["task"])
	r.worker(f.writer).bad("receive", nil)
	f.writer = f.host.launches[2]
	if f.writer.Dir != f.host.launches[0].Dir || f.info()["base"] != f.base {
		t.Fatal(f.info())
	}
	f.verdict(2, f.submit(2, "fixed", "corrected"), "pass")
	r.tick()
	if f.info()["state"] != "done" {
		t.Fatal(f.info())
	}
}

func TestReviewLoopManualReviewer(t *testing.T) {
	f := newReviewPair(t, "pi", "agy", 0, false)
	r := f.owner
	f.verdict(1, f.submit(1, "broken", "first"), "gaps")
	c := f.submit(2, "fixed", "updated")
	restartManualWorker(t, r, &f.host.fakeHost, f.info()["review_task"])
	r.worker(f.host.launches[1]).bad("receive", nil)
	f.verdict(2, c, "pass")
	r.tick()
	if f.info()["state"] != "done" {
		t.Fatal(f.info())
	}
}

func TestReviewLoopControl(t *testing.T) {
	for _, action := range []string{"cancel", "hold", "takeover", "pause-pass", "block", "offline", "dirty-restart", "retry-manual"} {
		t.Run(action, func(t *testing.T) {
			f := newLoop(t, "agy", 0, false)
			r := f.owner
			ctl := obj{"task": f.job["task"]}
			w := r.worker(f.writer)
			c := f.submit(1, "candidate", "tests")
			switch action {
			case "cancel", "block":
				rev := r.worker(f.host.launches[1])
				a := rev.take()
				if action == "block" {
					rev.call("block", obj{"delivery": a["id"], "text": "ambiguous spec"})
					if r.take()["type"] != "task.blocked" {
						t.Fatal(f.info())
					}
					r.call("retry", obj{"task": a["task"]})
					r.tick()
					f.verdict(1, c, "pass")
					r.tick()
					if f.info()["state"] != "done" {
						t.Fatal(f.info())
					}
					return
				}
				rev.readAssignment(a)
				r.call("cancel", ctl)
				rev.bad("complete", obj{"delivery": a["id"], "summary": "late", "verdict": "pass", "reviewed_commit": c, "evidence": obj{"R1": "ok"}})
			case "pause-pass":
				r.call("pause", ctl)
				f.verdict(1, c, "pass")
				r.tick()
				r.bad("accept", ctl)
				gitDAGFile(t, f.writer.Dir, "impl", "changed")
				r.bad("resume", ctl)
				gitDAGCommand(t, f.writer.Dir, "restore", "impl")
				r.call("resume", ctl)
				if f.info()["state"] != "pending_integration" {
					t.Fatal(f.info())
				}
				return
			case "takeover", "hold":
				if action == "hold" {
					w.call("hold", nil)
				} else {
					w.call("event", obj{"kind": "start", "turn": "human", "text": "inspect checkout"})
				}
				f.verdict(1, c, "gaps")
				if f.info()["review_paused"] != true || r.take()["type"] != "task.review" {
					t.Fatal(f.info())
				}
			case "offline", "dirty-restart":
				w.call("offline", nil)
				f.verdict(1, c, "gaps")
				if action == "dirty-restart" {
					gitDAGFile(t, f.writer.Dir, "impl", "changed")
				}
				r.tick()
				if action == "dirty-restart" {
					if f.info()["state"] != "blocked" || r.take()["type"] != "task.blocked" {
						t.Fatal(f.info())
					}
				} else if f.info()["state"] != "assigned" || f.info()["base"] != f.base {
					t.Fatal(f.info())
				}
			case "retry-manual":
				f.verdict(1, c, "gaps")
				a := w.take()
				w.call("block", obj{"delivery": a["id"], "text": "missing environment"})
				if r.take()["type"] != "task.blocked" {
					t.Fatal(f.info())
				}
				r.call("retry", ctl)
				restartManualWorker(t, r, &f.host.fakeHost, f.job["task"])
			}
			r.bad("accept", ctl)
			if gitDAGCommand(t, f.root, "rev-parse", "HEAD") != f.base {
				t.Fatal("premature integration")
			}
		})
	}
}

func TestReviewLoopDependencyRefresh(t *testing.T) {
	for _, stage := range []string{"review", "correction"} {
		t.Run(stage, func(t *testing.T) {
			repo := newGitDAGRepo(t)
			r := repo.owner
			source := r.call("delegate", obj{"agent": "pi", "task": "inspect"})
			r.tick()
			reader := r.worker(repo.host.launches[0])
			reader.take()
			reader.call("complete", obj{"summary": "original"})
			r.take()
			job := r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": r.mappedPlan(), "tasks": []obj{{"key": "api", "depends_on": []any{source["task"]}}}, "review_loop": obj{"mode": "until_pass"}, "reviewer": obj{"agent": "omp"}})
			r.tick()
			f := loopFixture{repo, job, repo.host.launches[1]}
			c := f.submit(1, "a", "first")
			if stage == "correction" {
				f.verdict(1, c, "gaps")
			}
			r.call("publish", obj{"task": source["task"], "text": "revised"})
			if f.info()["hold"] != true {
				t.Fatal("missing hold")
			}
			r.call("refresh", obj{"task": job["task"]})
			if stage == "review" {
				if msg := r.worker(repo.host.launches[2]).take(); msg["type"] != "task.cancel" {
					t.Fatal(msg)
				}
			}
			r.tick()
			if got := f.info(); got["base"] != repo.base || got["state"] != "assigned" {
				t.Fatal("refresh changed correction base", got["base"], repo.base, got["state"])
			}
			next := f.submit(2, "b", "new input")
			if gitDAGCommand(t, repo.root, "rev-parse", "HEAD") != repo.base {
				t.Fatal("integrated unreviewed work")
			}
			f.verdict(2, next, "pass")
			r.tick()
			if f.info()["state"] != "done" {
				t.Fatal(f.info())
			}
		})
	}
}

func TestReviewLoopSelection(t *testing.T) {
	r, _, _ := setup(t)
	plan := r.mappedPlan()
	for _, policy := range []obj{{}, {"mode": "forever"}, {"mode": "until_pass", "max_rounds": -1}, {"mode": "until_pass", "max_rounds": 0}, {"mode": "until_pass", "history": []string{"fake"}}} {
		r.bad("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "task_key": "api", "review_loop": policy})
	}
	r.bad("delegate", obj{"agent": "pi", "task": "read", "review_loop": obj{"mode": "until_pass"}})
	r.bad("delegate", obj{"agent": "pi", "task": "write", "mode": "write", "plan_ref": r.approved("no sources"), "reviewer": obj{"agent": "agy"}})
	r.bad("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "task_key": "api", "reviewer": obj{"agent": "agy", "mode": "write"}})
	job := r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "task_key": "api", "reviewer": obj{"agent": "agy"}})
	r.bad("delegate", obj{"queue": job["queue"], "plan_ref": plan, "task_key": "api", "reviewer": obj{"agent": "codex"}})
}
