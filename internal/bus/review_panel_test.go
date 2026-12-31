package bus

import (
	"fmt"
	"strings"
	"testing"
)

func TestReviewCommitHelpAndDelivery(t *testing.T) {
	text := helpTopics["complete"].fields["reviewed_commit"]
	for _, want := range []string{"until_pass", "panel", "branch"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s requirement in %q", want, text)
		}
	}
}

func TestManagedReviewPanelRequiresAllReviewerPasses(t *testing.T) {
	for _, mode := range []string{"manual", "automatic"} {
		for _, gapFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/gapFirst=%t", mode, gapFirst), func(t *testing.T) {
				f := newGitDAGRepo(t)
				r := f.owner
				params := obj{
					"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": r.mappedPlan(),
					"reviewers": []obj{{"agent": "omp"}, {"agent": "opencode"}},
				}
				if mode == "automatic" {
					params["review_loop"] = obj{"mode": "until_pass"}
				} else {
					params["review"] = true
				}
				job := r.call("delegate", params)
				r.tick()
				writer := f.host.launches[0]
				loop := loopFixture{f, job, writer}
				roundOne := loop.submit(1, "original", "test one")
				if len(f.host.launches) != 3 {
					t.Fatalf("expected writer and two reviewers, got %v", f.host.launches)
				}
				for _, l := range f.host.launches[1:] {
					if !strings.Contains(l.Prompt, "Return reviewed_commit equal to review_commit") {
						t.Fatalf("reviewer missing current-commit instructions: %q", l.Prompt)
					}
				}
				reviewers := []client{r.worker(f.host.launches[1]), r.worker(f.host.launches[2])}
				for round := 1; round <= 2; round++ {
					head := roundOne
					if round == 2 {
						head = loop.submit(2, "corrected", "test two")
					}
					assignments := []obj{reviewers[0].take(), reviewers[1].take()}
					for i, worker := range reviewers {
						a := assignments[i]
						worker.readAssignment(a)
						if a["review_base"] != f.base || a["review_commit"] != head {
							t.Fatalf("wrong review candidate: %v", a)
						}
						worker.bad("complete", obj{"delivery": a["id"], "verdict": "pass", "summary": "No SHA", "evidence": obj{"R1": "Checked"}})
						verdict := "pass"
						if round == 1 && (i == 0) == gapFirst {
							verdict = "gaps"
						}
						worker.call("complete", obj{"delivery": a["id"], "reviewed_commit": head, "verdict": verdict, "summary": "Report", "evidence": obj{"R1": "Checked the candidate"}})
						r.tick()
						if i == 0 {
							r.bad("accept", obj{"task": job["task"]})
							if loop.info()["state"] != "review" {
								t.Fatal("a single verdict advanced the review panel")
							}
						}
					}
					if round == 1 {
						r.bad("accept", obj{"task": job["task"]})
						if mode == "manual" {
							r.call("retry", obj{"task": job["task"]})
							if got := loop.info()["state"]; got == "review" {
								t.Fatal("a settled gaps panel could not be retried")
							}
						}
					}
				}
				if mode == "manual" {
					r.call("accept", obj{"task": job["task"]})
					r.tick()
				}
				if got := gitDAGCommand(t, f.root, "show", "HEAD:impl"); got != "corrected" {
					t.Fatalf("the final reviewed candidate was not integrated: %q", got)
				}
			})
		}
	}
}
