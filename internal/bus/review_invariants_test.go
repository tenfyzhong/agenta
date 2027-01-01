package bus

import (
	"fmt"
	"testing"
)

func TestReviewPanelsRequireAgreementOnCurrentCandidate(t *testing.T) {
	const panelSize = 3
	type outcome struct{ state, verdict string }
	outcomes := []outcome{{"done", "pass"}, {"done", "gaps"}, {"running", ""}, {"blocked", ""}, {"cancelled", ""}}
	permutations := 1
	for i := 0; i < panelSize; i++ {
		permutations *= len(outcomes)
	}
	const candidate = "current"
	for n := 0; n < permutations; n++ {
		for stale := -1; stale < panelSize; stale++ {
			allDone, hasGaps, requiresAttention := true, false, false
			series := &team{}
			writer := &task{Result: version{Ref: candidate}}
			slots := n
			for i := 0; i < panelSize; i++ {
				review := outcomes[slots%len(outcomes)]
				slots /= len(outcomes)
				requiresAttention = requiresAttention || review.state == "blocked" || review.state == "cancelled"
				allDone = allDone && review.state == "done"
				hasGaps = hasGaps || review.verdict == "gaps"
				taskID := fmt.Sprintf("reviewer%d", i)
				reviewed := candidate
				if i == stale {
					reviewed = "superseded"
				}
				series.Tasks = append(series.Tasks, &task{
					ID: taskID, State: review.state, Verdict: review.verdict, ReviewRef: reviewed,
					Result: version{Ref: fmt.Sprintf("report%d", i)},
				})
				writer.ReviewTasks = append(writer.ReviewTasks, taskID)
			}
			wantManaged := ""
			if allDone && stale == -1 {
				wantManaged = "pass"
				if hasGaps {
					wantManaged = "gaps"
				}
			}
			if got, _ := series.settledReview(writer); got != wantManaged {
				t.Fatalf("panel %d stale slot %d returned %q, want %q", n, stale, got, wantManaged)
			}
			wantBranch := "reviewing"
			switch {
			case hasGaps:
				wantBranch = "gaps"
			case allDone:
				wantBranch = "pass"
			case requiresAttention:
				wantBranch = "needs_attention"
			}
			// Standalone rounds each have unique tasks. ReviewRef belongs to
			// the managed writer and does not express this round's identity.
			if got := branchReviewState(series, branchReviewRound{Tasks: writer.ReviewTasks}); got != wantBranch {
				t.Fatalf("branch panel %d returned %q, want %q", n, got, wantBranch)
			}
		}
	}
}
