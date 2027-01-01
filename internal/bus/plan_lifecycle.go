package bus

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
)

func missingPlan() error {
	return callError("plan_required", "Write tasks require a shared implementation plan.",
		"Summarize the agreed solution, design decisions, constraints and acceptance criteria as Markdown. See agenta help plan.",
		"Ask the user to review a draft from plan.create. The team root can record consent with plan.approve.",
		"Retry delegate with the approved plan_ref.")
}

func requireApproved(v *planVersion) error {
	if v.State == "approved" {
		return nil
	}
	if v.State == "superseded" {
		return callError("plan_superseded", "This plan version is no longer current.",
			"Use plan.history with plan_ref to select the current approved version.")
	}
	return callError("plan_review_required", "The plan is a draft.",
		"Show this version to the user. Only after explicit user agreement may the team root call plan.approve with this plan_ref.",
		"Retry with the approved plan_ref.")
}

// A later approval does not revoke previously authorized assignments.
// Recheck the exact assignment on dispatch and before publication.
func (tx *transaction) checkTaskPlan(j *task) error {
	if !j.FileTask {
		if err := tx.verifyFiles([]string{j.Assignment}); err != nil {
			return err
		}
	}
	if j.PlanRef == "" {
		if j.Mode == "write" {
			return callError("plan_required", "The saved write task has no plan.",
				"Use plan.apply with an approved plan_ref and retry the blocked task.")
		}
		if j.Discussion != "" || j.BranchReview != "" || j.HandoffRef != "" {
			return tx.verifyFiles(tx.required(j))
		}
		return nil
	}
	if tx.PlanVersions[j.PlanRef] == nil {
		return errors.New("unknown plan reference")
	}
	if err := tx.verifyFiles(tx.required(j)); err != nil {
		return err
	}
	if v := tx.PlanVersions[j.PlanRef]; j.Mode == "write" && v.ApprovedBy == "" {
		return requireApproved(v)
	}
	return nil
}

// A queue identifies workers, not their instructions. Only an active parent
// task supplies an implicit plan, even when a worker is reused.
func (tx *transaction) preparePlan(mode string, ref *string) (string, error) {
	var inherited string
	if parent := tx.task(tx.me.Active); parent != nil && parent.State == "running" && parent.Worker == tx.me.ID {
		inherited = parent.PlanRef
	}
	if ref == nil {
		if inherited == "" {
			if mode == "write" {
				return "", missingPlan()
			}
			return "", nil
		}
		ref = &inherited
	}
	if err := tx.checkPlan(*ref); err != nil {
		return "", err
	}
	v := tx.PlanVersions[*ref]
	// A pinned task can finish on the version approved when it started,
	// including work it delegates after a newer approval.
	if mode == "write" && (*ref != inherited || v.ApprovedBy == "") {
		if err := requireApproved(v); err != nil {
			return "", err
		}
	}
	return *ref, nil
}

type planReference struct {
	Ref string `json:"plan_ref"`
}

func (tx *transaction) managePlan(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "plan.list":
		var p struct{ After int64 }
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		return tx.planPage("", p.After)
	case "plan.history":
		var p struct {
			planReference
			After int64
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		v := tx.PlanVersions[p.Ref]
		if v == nil {
			return nil, errors.New("unknown plan reference")
		}
		return tx.planPage(v.ID, p.After)
	case "plan.apply":
		var p struct {
			planReference
			Task string
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		return tx.applyPlan(p.Task, p.Ref)
	}
	if tx.me.Parent != "" {
		return nil, errors.New("only the team root can create, revise or approve a plan")
	}
	if method == "plan.prepare" {
		return tx.prepareDraft(false, raw)
	}
	if method == "plan.create" {
		var p struct {
			Draft string `json:"draft_id"`
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		return planGuidance(tx.stagePlan(p.Draft, nil))
	}
	var p struct {
		planReference
		Draft string `json:"draft_id"`
	}
	if method == "plan.approve" {
		if err := decode(raw, &p.planReference); err != nil {
			return nil, err
		}
	} else if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := tx.checkPlan(p.Ref); err != nil {
		return nil, err
	}
	v := tx.PlanVersions[p.Ref]
	for _, next := range tx.PlanVersions {
		if next.ID == v.ID && next.Version > v.Version {
			return nil, callError("plan_conflict", "The plan has a newer revision.",
				"Use plan.history, read the latest version and review it before retrying.")
		}
	}
	if method == "plan.revise" {
		return planGuidance(tx.stagePlan(p.Draft, v))
	}
	tx.approvePlan(v)
	return planGuidance(v, nil)
}

func planGuidance(v *planVersion, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	next := "Show the user this revision. After explicit approval, run agenta call plan.approve with plan_ref."
	if v.State == "approved" {
		next = "Run agenta call delegate with this plan_ref and a task key. See agenta help team for a batch."
	}
	return struct {
		*planVersion
		Next string `json:"next"`
	}{v, next}, nil
}

func (t *team) planPage(planID string, after int64) (object, error) {
	if after < 0 {
		return nil, errors.New("invalid cursor")
	}
	versions := make([]*planVersion, 0)
	key := "versions"
	if planID == "" {
		key = "plans"
		heads := map[string]*planVersion{}
		for _, v := range t.PlanVersions {
			if head := heads[v.ID]; head == nil || head.Version < v.Version {
				heads[v.ID] = v
			}
		}
		for _, v := range heads {
			versions = append(versions, v)
		}
		slices.SortFunc(versions, func(a, b *planVersion) int { return cmp.Compare(a.ID, b.ID) })
	} else {
		for _, v := range t.PlanVersions {
			if v.ID == planID {
				versions = append(versions, v)
			}
		}
		slices.SortFunc(versions, func(a, b *planVersion) int { return cmp.Compare(a.Version, b.Version) })
	}
	start := min(after, int64(len(versions)))
	end := min(start+20, int64(len(versions)))
	out := object{key: versions[start:end]}
	if end < int64(len(versions)) {
		out["cursor"] = end
	}
	return out, nil
}

func (tx *transaction) applyPlan(taskID, ref string) (object, error) {
	j := tx.task(taskID)
	if j == nil || j.Owner != tx.me.ID {
		return nil, errors.New("operation requires the delegating parent")
	}
	if j.ReviewOf != "" {
		return nil, errors.New("review uses the implementation plan revision")
	}
	if j.BranchReview != "" {
		return nil, errors.New("branch review plan and criteria are fixed for the series")
	}
	if j.Discussion != "" {
		return nil, errors.New("use discuss.continue with plan_ref to update a discussion's plan")
	}
	if err := tx.checkPlan(ref); err != nil {
		return nil, err
	}
	v := tx.PlanVersions[ref]
	if err := requireApproved(v); err != nil {
		return nil, err
	}
	if j.PlanRef != "" {
		old := tx.PlanVersions[j.PlanRef]
		if old == nil || old.ID != v.ID || old.Version >= v.Version {
			return nil, errors.New("choose a newer approved version of the same plan")
		}
	}
	var activeRedeliver bool
	switch j.State {
	case "review":
		blocked := false
		for _, reviewID := range j.reviewTaskIDs() {
			if rev := tx.task(reviewID); rev != nil && rev.State == "blocked" {
				blocked = true
				break
			}
		}
		if j.Loop == nil || j.Hold || !blocked {
			return nil, errors.New("apply a revised plan only after the independent reviewer blocks")
		}
		if err := tx.requeueCandidate(j); err != nil {
			return nil, err
		}
	case "waiting", "paused", "blocked", "failed":
		// Preserve the parent's scheduling decision and all dependencies.
	case "running", "assigned", "awaiting_result", "awaiting_plan", awaitingPeerReply:
		activeRedeliver = true
	default:
		return nil, errors.New("apply a plan to queued, active, blocked or failed work")
	}
	if j.Mode == "write" && len(v.Sources) > 0 && !j.FileTask {
		return nil, errors.New("redelegate using a task_key with checks")
	}
	if j.ReviewerQueue != "" && len(v.Sources) == 0 {
		return nil, errors.New("cannot drop sources from an active mapped write")
	}
	if err := tx.invalidateArtifacts(j); err != nil {
		return nil, err
	}
	j.PlanRef = ref
	j.Assessment = ""
	if j.FileTask {
		if err := tx.bindTask(j, nil); err != nil {
			return nil, err
		}
	}
	if activeRedeliver {
		if err := tx.withdrawQuestionWait(j); err != nil {
			return nil, err
		}
		// Emit the replacement assignment only after j.Assignment is finalized
		// so the new message ID binds once to the new revision while older
		// messages retain their original AssignmentRefs unchanged.
		if err := tx.redeliver(j); err != nil {
			return nil, err
		}
	}
	tx.dirty = true
	if tx.capacityUsed() > 6 {
		return nil, errors.New("reserve a worker slot for independent review")
	}
	return object{"task": j.ID, "state": j.State, "plan_ref": v.Ref, "plan_id": v.ID, "plan_version": v.Version}, nil
}
