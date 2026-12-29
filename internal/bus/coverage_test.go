package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mappedTask = `---
key: api
title: Implement API
checks:
  - id: R1
    source: request
    requirement: Keep the cursor stable
    acceptance: Test duplicate timestamps
---
Implement the approved API.
`

func (r client) mappedDraft(body string) any {
	r.t.Helper()
	draft := r.call("plan.prepare", nil)
	dir := draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md": "Search plan", "tasks/api.md": body,
		"sources/request.md": strings.Repeat("original request\n", 500),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	return draft["draft_id"]
}

func (r client) mappedPlan() any {
	r.t.Helper()
	v := r.call("plan.create", obj{"draft_id": r.mappedDraft(mappedTask)})
	r.call("plan.approve", obj{"plan_ref": v["plan_ref"]})
	return v["plan_ref"]
}

func TestCoverageMapping(t *testing.T) {
	r, h, _ := setup(t)
	for _, body := range []string{
		"---\nkey: api\n---\nwork",
		strings.Replace(mappedTask, "source: request", "source: lost", 1),
		strings.Replace(mappedTask, "Test duplicate timestamps", " ", 1),
		strings.Replace(mappedTask, "Keep the cursor stable", " ", 1),
		strings.Replace(mappedTask, "id: R1", "id: ../bad", 1),
		strings.Replace(mappedTask, "\n---\nImplement", "\n  - {id: R1, source: request, requirement: x, acceptance: y}\n---\nImplement", 1),
	} {
		r.bad("plan.create", obj{"draft_id": r.mappedDraft(body)})
	}
	ref := r.mappedPlan()
	r.bad("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": ref, "task": "skip checks"})
	r.call("delegate", obj{"agent": "pi", "plan_ref": ref, "task_key": "api"})
	r.tick()
	w := r.worker(h.launches[0])
	a := w.take()
	docs := a["required"].([]any)
	if len(docs) != 3 || docs[2].(obj)["kind"] != "source" || strings.Contains(asJSON(a), "original request") {
		t.Fatal(a)
	}
	for _, doc := range docs[:2] {
		readFullPlan(w, doc.(obj)["ref"])
	}
	source := docs[2].(obj)
	w.call("read", obj{"ref": source["ref"], "view": "full"})
	requireUnreadPlan(t, w, a["id"])
	if got := readFullPlan(w, source["ref"]); got != strings.Repeat("original request\n", 500) {
		t.Fatal("source mismatch")
	}
	if err := os.WriteFile(source["path"].(string), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	w.bad("complete", obj{"summary": "changed"})
}

func (w client) readAssignment(a obj) {
	w.t.Helper()
	for _, doc := range a["required"].([]any) {
		readFullPlan(w, doc.(obj)["ref"])
	}
}

func TestCoverageReview(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		manual  bool
	}{{"pass", false}, {"pass", true}, {"gaps", false}} {
		t.Run(tc.verdict, func(t *testing.T) {
			r, h, _ := setup(t)
			job := r.call("delegate", obj{"agent": "pi", "plan_ref": r.mappedPlan(), "task_key": "api", "mode": "write", "review": tc.manual})
			r.tick()
			if len(h.launches) != 1 || !strings.Contains(h.launches[0].Prompt, "plan.check") {
				t.Fatal(h.launches)
			}
			w := r.worker(h.launches[0])
			a := w.take()
			check := obj{"delivery": a["id"], "assessment": "Checked callers, duplicate timestamps and error paths"}
			w.bad("plan.check", check)
			w.readAssignment(a)
			report := obj{"summary": "implemented", "evidence": obj{"R1": "TestDuplicateTimestamp passed"}}
			w.bad("complete", report)
			w.bad("plan.check", obj{"delivery": "stale", "assessment": "no gaps"})
			w.call("plan.check", check)
			w.bad("complete", obj{"summary": "missing evidence"})
			w.bad("complete", obj{"summary": "wrong evidence", "evidence": obj{"unknown": "passed"}})
			res := w.call("complete", report)
			if res["status"] != "review" {
				t.Fatal(res)
			}
			r.bad("accept", obj{"task": job["task"]})
			r.tick()
			if len(h.launches) != 2 || h.launches[1].Mode != "read" || h.launches[1].Member == h.launches[0].Member {
				t.Fatal(h.launches)
			}
			rev := r.worker(h.launches[1])
			m := rev.take()
			if m["review_of"] != job["task"] || !strings.Contains(asJSON(m), "verified") || len(m["required"].([]any)) != 4 {
				t.Fatal(m)
			}
			audit := obj{"summary": "independent review", "evidence": obj{"R1": "compared API and tests"}, "verdict": tc.verdict}
			rev.bad("complete", audit)
			rev.readAssignment(m)
			rev.bad("complete", report)
			rev.call("complete", audit)
			if tc.verdict == "gaps" {
				r.bad("accept", obj{"task": job["task"]})
			} else if tc.manual {
				r.call("accept", obj{"task": job["task"]})
			}
			r.tick()
			got := r.call("collect", obj{"batch": job["batch"]})
			want := float64(2)
			if tc.verdict == "gaps" {
				want = 1
			}
			if got["completed"] != want || len(h.launches) != 2 || !strings.Contains(asJSON(got), tc.verdict) {
				t.Fatal(got)
			}
			if !strings.Contains(asJSON(r.call("read", obj{"ref": job["task"]})), "TestDuplicateTimestamp") {
				t.Fatal("missing evidence")
			}
		})
	}
}

func TestCoverageGuidance(t *testing.T) {
	for topic, parts := range map[string][]string{
		"plan":       {"sources/scoped/", "sources/reference/", "uses", "checks", "acceptance", "independent"},
		"plan.check": {"assessment", "delivery"},
		"complete":   {"evidence", "verdict"},
	} {
		raw := string(decodeHelp(t, asJSON(obj{"topic": topic}), &obj{}))
		for _, part := range parts {
			if !strings.Contains(raw, part) {
				t.Errorf("missing %s from %s", part, topic)
			}
		}
	}
}

func TestCoverageGitReviewAndCorrections(t *testing.T) {
	f := newGitDAGRepo(t)
	r := f.owner
	ref := r.mappedPlan()
	job := r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": ref, "task_key": "api"})
	r.tick()
	l := f.host.launches[0]
	w := r.worker(l)
	var rev client
	var prior, original any
	for _, verdict := range []string{"gaps", "pass"} {
		m := w.take()
		w.readAssignment(m)
		if prior != nil && (len(m["required"].([]any)) != 4 || !strings.Contains(asJSON(m), prior.(string))) {
			t.Fatal("missing review feedback")
		}
		w.bad("complete", obj{"delivery": m["id"], "summary": "missing assessment", "evidence": obj{"R1": "test"}})
		w.call("plan.check", obj{"delivery": m["id"], "assessment": "checked callers and sorted duplicates"})
		if prior == nil {
			gitDAGCommit(t, l.Dir, "api.txt", "first")
		} else {
			gitDAGFile(t, l.Dir, "api.txt", "corrected")
			gitDAGCommand(t, l.Dir, "commit", "-as", "--amend", "--no-edit")
		}
		commit := gitDAGCommand(t, l.Dir, "rev-parse", "HEAD")
		resultRef := w.call("complete", obj{"delivery": m["id"], "summary": "implemented", "evidence": obj{"R1": "duplicate test " + verdict}})["ref"]
		if prior == nil {
			original = resultRef
		}
		r.tick()
		if head := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); head != f.base {
			t.Fatal("integrated before review")
		}
		rev = r.worker(f.host.launches[1])
		review := rev.take()
		if !strings.Contains(asJSON(review), commit) || review["candidate_dir"] != l.Dir {
			t.Fatal("missing candidate commit or read path")
		}
		rev.readAssignment(review)
		r.bad("publish", obj{"task": job["task"], "text": "replace"})
		gitDAGFile(t, l.Dir, "api.txt", "changed during review")
		rev.bad("complete", obj{"delivery": review["id"], "summary": "stale candidate", "verdict": "pass", "evidence": obj{"R1": "stale"}})
		gitDAGCommand(t, l.Dir, "restore", "api.txt")
		result := rev.call("complete", obj{"delivery": review["id"], "summary": "check duplicates", "verdict": verdict, "evidence": obj{"R1": "duplicate timestamps inspected"}})
		prior = result["ref"]
		if verdict == "gaps" {
			r.bad("accept", obj{"task": job["task"]})
			r.call("retry", obj{"task": job["task"]})
			r.tick()
		}
	}
	r.tick()
	if !strings.Contains(asJSON(r.call("read", obj{"ref": original})), "duplicate test gaps") {
		t.Fatal("original evidence lost after amendment")
	}
	if got := gitDAGCommand(t, f.root, "show", "HEAD:api.txt"); got != "corrected" {
		t.Fatal(got)
	}
	if n := gitDAGCommand(t, f.root, "rev-list", "--count", f.base+"..HEAD"); n != "1" {
		t.Fatal(n)
	}
}

func TestCoverageRevisionAndReviewCancellation(t *testing.T) {
	r, h, _ := setup(t)
	ref := r.mappedPlan()
	r.bad("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": ref, "task_key": "api", "count": 6})
	job := r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": ref, "task_key": "api"})
	r.tick()
	w := r.worker(h.launches[0])
	old := w.take()
	w.readAssignment(old)
	w.call("plan.check", obj{"delivery": old["id"], "assessment": "inspected v1"})
	newer := r.call("plan.revise", obj{"plan_ref": ref, "draft_id": r.mappedDraft(strings.Replace(mappedTask, "R1", "R2", 1))})["plan_ref"]
	r.call("plan.approve", obj{"plan_ref": newer})
	r.call("plan.apply", obj{"task": job["task"], "plan_ref": newer})
	m := w.take()
	w.readAssignment(m)
	report := obj{"summary": "ok", "delivery": m["id"], "evidence": obj{"R2": "new regression"}}
	w.bad("complete", report)
	w.call("plan.check", obj{"delivery": m["id"], "assessment": "inspected v2"})
	w.call("complete", report)
	r.tick()
	rev := r.worker(h.launches[1])
	a := rev.take()
	rev.readAssignment(a)
	r.bad("cancel", obj{"task": a["task"]})
	r.call("cancel", obj{"task": job["task"]})
	rev.bad("complete", obj{"summary": "late", "verdict": "pass", "evidence": obj{"R2": "too late"}})
	if r.call("read", obj{"ref": a["task"]})["state"] != "cancelled" {
		t.Fatal("review still active")
	}
}

func TestCoverageTracksUndispatchedChecks(t *testing.T) {
	r, h, _ := setup(t)
	draft := r.call("plan.prepare", nil)
	dir := draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":            "API rollout",
		"sources/request.md": "stable pagination and UI",
		"tasks/api.md":       mappedTask,
		"tasks/ui.md":        strings.NewReplacer("key: api", "key: ui", "R1", "R2", "Implement API", "Implement UI").Replace(mappedTask),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ref := r.call("plan.create", obj{"draft_id": draft["draft_id"]})["plan_ref"]
	r.call("plan.approve", obj{"plan_ref": ref})
	check := func(api string) {
		t.Helper()
		got := r.call("read", obj{"ref": ref})["coverage"]
		if asJSON(got) != asJSON(obj{"R1": obj{"task_key": "api", "state": api}, "R2": obj{"task_key": "ui", "state": "unassigned"}}) {
			t.Fatalf("coverage: %v", got)
		}
	}
	check("unassigned")
	r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": ref, "task_key": "api"})
	check("pending")
	r.tick()
	w := r.worker(h.launches[0])
	m := w.take()
	w.readAssignment(m)
	w.call("plan.check", obj{"delivery": m["id"], "assessment": "boundaries and callers"})
	w.call("complete", obj{"summary": "ok", "evidence": obj{"R1": "passed"}})
	check("pending")
	r.tick()
	rev := r.worker(h.launches[1])
	rev.readAssignment(rev.take())
	rev.call("complete", obj{"summary": "matches", "verdict": "pass", "evidence": obj{"R1": "checked"}})
	check("pending")
	r.tick()
	check("integrated")
}
