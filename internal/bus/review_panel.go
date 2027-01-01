package bus

// Managed single-reviewer writes without a loop retain the original
// completion contract. Panels and loops always name the inspected SHA.
func (target *task) requiresReviewCommit() bool {
	return target != nil && (target.Loop != nil || len(target.ReviewTasks) > 1)
}

type reviewPanelStatus struct {
	Settled        bool
	NeedsAttention bool
	FirstReport    string
	FirstGaps      string
}

func (t *team) inspectReviewPanel(tasks []string, candidateRef string) reviewPanelStatus {
	status := reviewPanelStatus{Settled: len(tasks) > 0}
	for _, taskID := range tasks {
		j := t.task(taskID)
		switch {
		case j == nil || j.Hold || j.State == "blocked" || j.State == "failed" || j.State == "cancelled" ||
			j.State == "awaiting_plan" || j.State == "awaiting_result":
			status.Settled = false
			status.NeedsAttention = true
		case j.State != "done":
			status.Settled = false
		case j.Result.Ref == "" || candidateRef != "" && j.ReviewRef != candidateRef ||
			j.Verdict != "pass" && j.Verdict != "gaps":
			status.Settled = false
			status.NeedsAttention = true
		default:
			if status.FirstReport == "" {
				status.FirstReport = j.Result.Ref
			}
			if status.FirstGaps == "" && j.Verdict == "gaps" {
				status.FirstGaps = j.Result.Ref
			}
		}
	}
	return status
}
