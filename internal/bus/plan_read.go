package bus

import "time"

type planRead struct {
	Session string
	Digest  string
	Next    int64
	ReadAt  int64
}

func (t *team) hasReadPlan(a *member, ref string) bool {
	progress, ok := a.PlanReads[ref]
	digest, exists := t.Plans[ref]
	return ok && exists && progress.ReadAt != 0 && progress.Digest == digest && progress.Session == a.Session
}

// Record only contiguous full pages. An arbitrary cursor remains useful for
// browsing an older version without counting the skipped pages as read.
func (tx *transaction) recordPlanRead(ref, view string, after, cursor int64) {
	a := tx.me
	if a.Parent == "" || view != "full" || tx.hasReadPlan(a, ref) {
		return
	}

	digest := tx.Plans[ref]
	progress := a.PlanReads[ref]
	if progress.Digest != digest || progress.Session != a.Session {
		progress = planRead{Digest: digest, Session: a.Session}
	}
	if after != progress.Next {
		return
	}

	progress.Next = cursor
	if cursor == 0 {
		progress.ReadAt = time.Now().Unix()
	}
	if a.PlanReads == nil {
		a.PlanReads = make(map[string]planRead)
	}
	a.PlanReads[ref] = progress
	tx.dirty = true
}

func (tx *transaction) requirePlanRead(j *task) error {
	if j.PlanRef == "" || tx.hasReadPlan(tx.me, j.PlanRef) {
		return nil
	}
	return callError("plan_read_required", "Read the entire assigned plan before reporting results.",
		"Call read with view full and ref set to the assignment's plan_ref. Follow each cursor from the first page.",
		"Retry the report while the assignment is active. If the task is blocked, ask the parent to retry it.")
}
