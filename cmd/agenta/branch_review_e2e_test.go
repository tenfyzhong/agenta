package main

func testE2EBranchReviews(r *e2eClient) {
	base := r.repository()
	r.commit("tracked", "candidate")
	head := r.git("rev-parse", "HEAD")
	series := r.call("review.start", fields{
		"title": "Review Existing Branch", "base": base, "head": head,
		"criteria":  "Verify fallback behavior and regression coverage.",
		"reviewers": []fields{{"key": "behavior", "agent": "pi"}, {"key": "tests", "agent": "omp"}},
	})
	review := fields{"review": series["review"]}
	a, b := r.launch("pi"), r.launch("omp")
	for round := 1; round <= 2; round++ {
		first, second := a.take("task.assign", nil), b.take("task.assign", nil)
		a.check(first, fields{"review_commit": head, "review_base": base, "review_round": float64(round)})
		b.check(second, fields{"review_commit": head, "reviewer_key": "tests"})
		ar := fields{"delivery": first["id"], "summary": "Behavior reviewed", "reviewed_commit": head, "verdict": "pass"}
		if round == 1 {
			ar["verdict"] = "gaps"
			ar["findings"] = fields{"fallback": "Fallback is missing"}
		} else {
			confirmCoverage(a, first)
			confirmCoverage(b, second)
			ar["resolved_findings"] = fields{"fallback": "Fallback is present in the new candidate"}
		}
		a.call("complete", ar)
		b.call("complete", fields{"delivery": second["id"], "summary": "Tests reviewed", "reviewed_commit": head, "verdict": "pass"})
		r.take("task.result", first["task"])
		r.take("task.result", second["task"])
		if round == 1 {
			r.check(r.call("review.status", review), fields{"state": "gaps", "passed": false})
			r.commit("tracked", "corrected")
			head = r.git("rev-parse", "HEAD")
			r.check(r.call("review.status", review), fields{"state": "stale", "passed": false})
			r.call("review.submit", fields{"review": series["review"], "head": head})
		}
	}
	r.check(r.call("review.status", review), fields{"state": "pass", "head": head, "passed": true})
	r.check(r.call("review.close", review), fields{"state": "closed"})
}
