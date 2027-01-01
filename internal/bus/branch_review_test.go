package bus

import (
	"strings"
	"testing"
)

func branchReviewParams(base, head string) obj {
	return obj{
		"title": "Review Existing Branch", "base": base, "head": head,
		"criteria": "Confirm the feature and verify coverage.",
		"reviewers": []obj{
			{"key": "correctness", "agent": "agy", "focus": "Check behavior"},
			{"key": "coverage", "agent": "pi", "focus": "Check tests"},
		},
	}
}

func TestBranchReviewJointRounds(t *testing.T) {
	f := newGitDAGRepo(t)
	r := f.owner
	head := gitDAGCommit(t, f.root, "feature.txt", "initial\n")
	first := r.call("review.start", branchReviewParams(f.base, head))
	series := obj{"review": first["review"]}
	status := func(want string, valid bool) {
		t.Helper()
		got := r.call("review.status", series)
		if got["state"] != want || got["passed"] != valid {
			t.Fatalf("status = %v, want state %q and passed %v", got, want, valid)
		}
	}
	r.tick()
	if len(f.host.launches) != 2 {
		t.Fatalf("want two reviewer launches, got %v", f.host.launches)
	}
	a, b := r.worker(f.host.launches[0]), r.worker(f.host.launches[1])
	ma, mb := a.take(), b.take()
	if ma["review_commit"] != head || ma["review_base"] != f.base || ma["mode"] != "read" ||
		ma["branch_review"] != first["review"] || ma["reviewer_key"] != "correctness" || mb["reviewer_key"] != "coverage" {
		t.Fatalf("incorrect assignments: %v, %v", ma, mb)
	}
	status("reviewing", false)
	a.bad("review.status", series)
	a.bad("complete", obj{"delivery": ma["id"], "summary": "Unbound", "verdict": "pass", "reviewed_commit": f.base})
	a.bad("complete", obj{"delivery": ma["id"], "summary": "Missing findings", "verdict": "gaps", "reviewed_commit": head})
	a.call("complete", obj{"delivery": ma["id"], "summary": "Missing fallback", "verdict": "gaps", "reviewed_commit": head,
		"findings": obj{"fallback": "Empty input bypasses fallback."}})
	status("gaps", false)
	b.call("complete", obj{"delivery": mb["id"], "summary": "Coverage checked", "verdict": "pass", "reviewed_commit": head})
	status("gaps", false)
	r.bad("review.submit", obj{"review": first["review"], "head": head})
	next := gitDAGCommit(t, f.root, "feature.txt", "fixed\n")
	r.call("review.submit", obj{"review": first["review"], "head": next})
	r.tick()
	ma2, mb2 := a.take(), b.take()
	if ma2["previous_commit"] != head || ma2["review_commit"] != next || mb2["review_commit"] != next ||
		ma2["review_findings"].(obj)["fallback"] != "Empty input bypasses fallback." {
		t.Fatalf("missing prior context or wrong candidate: %v, %v", ma2, mb2)
	}
	if ma2["feedback_ref"] == nil || mb2["feedback_ref"] == nil || ma2["task"] == ma["task"] {
		t.Fatalf("expected feedback refs and distinct deliveries for new candidate: %v, %v", ma2, mb2)
	}
	a.call("read", obj{"ref": ma2["feedback_ref"], "view": "full"})
	b.call("read", obj{"ref": mb2["feedback_ref"], "view": "full"})
	a.bad("complete", obj{"delivery": ma["id"], "summary": "Old task", "verdict": "pass", "reviewed_commit": next})
	a.bad("complete", obj{"delivery": ma2["id"], "summary": "Silently dropped issue", "verdict": "pass", "reviewed_commit": next})
	a.call("complete", obj{"delivery": ma2["id"], "summary": "Fixed", "verdict": "pass", "reviewed_commit": next,
		"resolved_findings": obj{"fallback": "Empty input now runs the fallback."}})
	status("reviewing", false)
	b.call("complete", obj{"delivery": mb2["id"], "summary": "Passed", "verdict": "pass", "reviewed_commit": next})
	status("pass", true)
	gitDAGFile(t, f.root, "scratch.txt", "untracked")
	status("stale", false)
	gitDAGCommand(t, f.root, "clean", "-f", "--", "scratch.txt")
	gitDAGCommit(t, f.root, "feature.txt", "another candidate\n")
	status("stale", false)
}

func TestBranchReviewRequiresCurrentCleanCandidate(t *testing.T) {
	f := newGitDAGRepo(t)
	r := f.owner
	head := gitDAGCommit(t, f.root, "feature.txt", "initial\n")
	for _, test := range []struct{ base, head string }{
		{"HEAD^", head}, {f.base[:8], head}, {f.base, "HEAD"}, {f.base, f.base}, {head, head},
	} {
		r.bad("review.start", branchReviewParams(test.base, test.head))
	}
	gitDAGFile(t, f.root, "base.txt", "dirty")
	r.bad("review.start", branchReviewParams(f.base, head))
	gitDAGCommand(t, f.root, "restore", "--", "base.txt")
	one := branchReviewParams(f.base, head)
	one["reviewers"] = []obj{{"key": "primary", "agent": "pi"}}
	review := r.call("review.start", one)
	r.tick()
	worker := r.worker(f.host.launches[0])
	assign := worker.take()
	newHead := gitDAGCommit(t, f.root, "feature.txt", "changed\n")
	_, err := worker.run("complete", obj{"delivery": assign["id"], "summary": "Old candidate", "verdict": "pass", "reviewed_commit": head})
	if err == nil || !strings.Contains(err.Error(), "candidate") {
		t.Fatalf("stale verdict error = %v", err)
	}
	r.call("review.submit", obj{"review": review["review"], "head": newHead})
	if got := r.call("review.status", obj{"review": review["review"]}); got["head"] != newHead || got["passed"] != false {
		t.Fatalf("replacement candidate was not queued: %v", got)
	}
}

func TestBranchReviewChecksCandidateBeforeLaunchingQueuedWork(t *testing.T) {
	f := newGitDAGRepo(t)
	r := f.owner
	head := gitDAGCommit(t, f.root, "feature.txt", "original\n")
	first := r.call("review.start", branchReviewParams(f.base, head))
	gitDAGCommit(t, f.root, "feature.txt", "changed before dispatch\n")
	r.tick()
	if len(f.host.launches) != 0 {
		t.Fatal("worker launched for a superseded candidate")
	}
	got := r.call("review.status", obj{"review": first["review"]})
	if got["state"] != "stale" || got["passed"] != false {
		t.Fatalf("unexpected status for superseded review: %v", got)
	}
}
