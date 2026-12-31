package main

import (
	"os"
	"path/filepath"
	"strings"
)

func testE2ETransfer(r *e2eClient) {
	base := r.repository()
	job := r.call("delegate", fields{
		"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": coveragePlan(r),
		"reviewer": fields{"agent": "agy"}, "review_loop": fields{"mode": "until_pass"},
	})
	original := r.launch("pi")
	assignment := original.take("task.assign", job["task"])
	original.write("tracked", "work after staging")
	original.git("add", "tracked")
	original.write("tracked", "work in progress")
	original.write("companion", "untracked fixture")
	before := original.git("status", "--porcelain=v1")
	saved := original.call("task.checkpoint", fields{
		"task": job["task"], "execution": assignment["execution"], "summary": "Preserved the working changes",
		"outstanding": []string{"Verify the companion fixture"},
	})
	r.call("task.handoff", fields{"task": job["task"], "checkpoint_ref": saved["ref"], "agent": "omp"})
	replacement := r.launch("omp")
	next := replacement.take("task.assign", job["task"])
	if replacement.dir == original.dir || original.git("status", "--porcelain=v1") != before || original.git("rev-parse", "HEAD") != base {
		r.t.Fatal("handoff modified the original worker checkout")
	}
	if replacement.git("show", "HEAD:tracked") != "work in progress" ||
		replacement.git("show", "HEAD:companion") != "untracked fixture" || replacement.git("rev-parse", "HEAD^") != base {
		r.t.Fatal("replacement did not receive the complete checkpoint")
	}
	if next["execution"] == assignment["execution"] {
		r.t.Fatal("handoff reused the previous execution")
	}
	original.reject("complete", fields{"delivery": assignment["id"], "summary": "late original report"}, "current delivery")
	confirmCoverage(replacement, next)
	replacement.call("plan.check", fields{"delivery": next["id"], "assessment": "Verified the plan and checkpoint"})
	evidence := fields{"R1": "Inspected tracked content and the companion file"}
	report := fields{"delivery": next["id"], "summary": "Finished the handed-off work", "evidence": evidence}
	replacement.reject("complete", report, "Signed-off-by")
	replacement.git("commit", "--amend", "--reset-author", "-s", "--no-edit")
	candidate := replacement.git("rev-parse", "HEAD")
	replacement.call("complete", report)
	reviewer := r.launch("agy")
	review := reviewer.take("task.assign", nil)
	reviewer.check(review, fields{"review_of": job["task"], "review_commit": candidate, "review_base": base})
	if r.git("rev-parse", "HEAD") != base {
		r.t.Fatal("previous execution bypassed independent review")
	}
	confirmCoverage(reviewer, review)
	reviewer.call("complete", fields{"delivery": review["id"], "summary": "Verified", "verdict": "pass", "reviewed_commit": candidate, "evidence": evidence})
	r.take("task.result", job["task"])
	if r.git("show", "HEAD:tracked") != "work in progress" {
		r.t.Fatal("reviewed replacement missing from integration")
	}

	discussion := r.call("discuss.start", fields{
		"title": "Decide Review Policy", "topic": "Document the review policy", "participants": []fields{{"key": "peer", "agent": "codex"}},
	})
	conclusion := r.call("discuss.conclude", fields{
		"discussion": discussion["discussion"], "decision": "Require independent review", "unresolved": []string{"Pick a timeout"},
	})
	draft := r.call("plan.prepare", fields{"from_discussion": discussion["discussion"]})
	directory := draft["directory"].(string)
	imported, err := os.ReadFile(draft["discussion_source"].(string))
	if err != nil || !strings.Contains(string(imported), "Require independent review") || !strings.Contains(string(imported), "Pick a timeout") {
		r.t.Fatalf("missing selected decision: %v %s", err, imported)
	}
	for path, text := range map[string]string{
		"plan.md": "# Review Policy", "sources/request.md": "Record the review policy.",
		"tasks/policy.md": "---\nkey: policy\nchecks:\n  - {id: R1, source: request, requirement: Record policy, acceptance: Document review}\n---\nRecord the review policy.",
	} {
		if err := os.WriteFile(filepath.Join(directory, path), []byte(text), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	plan := r.call("plan.create", fields{"draft_id": draft["draft_id"]})
	r.check(plan, fields{"state": "draft", "discussion_summary_ref": conclusion["summary_ref"]})
}
