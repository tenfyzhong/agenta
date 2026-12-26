package bus

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
)

type planProblem struct {
	Code         string   `json:"error"`
	Message      string   `json:"message"`
	Instructions []string `json:"instructions"`
}

// The socket transports errors as text. Keep the tool error machine-readable
// across MCP, the CLI and the native extensions without a second schema.
func (p *planProblem) Error() string {
	data, _ := json.Marshal(p)
	return string(data)
}

func planError(code, message string, instructions ...string) error {
	return &planProblem{Code: code, Message: message, Instructions: instructions}
}

func missingPlan() error {
	return planError("plan_required", "Write tasks require a shared implementation plan.",
		"Summarize the agreed solution, design decisions, constraints and acceptance criteria as Markdown. See help with topic plan.",
		"Ask the user to review a draft from plan.create. The team root can record consent with plan.approve.",
		"Retry delegate with the approved plan_ref, or include the already agreed plan as the root.")
}

func requireApproved(v *planVersion) error {
	if v.State == "approved" {
		return nil
	}
	if v.State == "superseded" {
		return planError("plan_superseded", "This plan version is no longer current.",
			"Use plan.history with plan_ref to select the current approved version.")
	}
	return planError("plan_review_required", "The plan is a draft.",
		"Show this version to the user. Only after explicit user agreement may the team root call plan.approve with this plan_ref.",
		"Retry with the approved plan_ref.")
}

// A later approval does not revoke previously authorized assignments.
// Check the snapshot on dispatch and delivery, including queues restored
// from versions of Agenta that did not require a plan for writes.
func (tx *transaction) checkTaskPlan(j *task) error {
	if j.PlanRef == "" {
		if j.Mode == "write" {
			return planError("plan_required", "The saved write task has no plan.",
				"Use plan.apply with an approved plan_ref and retry the blocked task.")
		}
		return nil
	}
	if _, err := tx.readPlan(j.PlanRef); err != nil {
		return err
	}
	if v := tx.PlanVersions[j.PlanRef]; j.Mode == "write" && v.ApprovedBy == "" {
		return requireApproved(v)
	}
	return nil
}

// A queue identifies workers, not their instructions. Only an active parent
// task supplies an implicit plan, even when a worker is reused.
func (tx *transaction) preparePlan(mode string, body, ref *string) (string, error) {
	if body != nil && ref != nil {
		return "", errors.New("specify plan or plan_ref, not both")
	}
	if body != nil {
		if mode == "write" && tx.me.Parent != "" {
			return "", planError("plan_review_required", "Only the team root can submit an agreed write plan.",
				"Inherit the current task's plan or supply an approved plan_ref.")
		}
		v, err := tx.stagePlan(*body, nil)
		if err != nil {
			return "", err
		}
		if mode == "write" {
			tx.approvePlan(v)
		}
		return v.Ref, nil
	}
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
	if _, err := tx.readPlan(*ref); err != nil {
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
	if method == "plan.create" {
		var p struct{ Plan string }
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		return tx.stagePlan(p.Plan, nil)
	}
	var p struct {
		planReference
		Plan string
	}
	if method == "plan.approve" {
		if err := decode(raw, &p.planReference); err != nil {
			return nil, err
		}
	} else if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if _, err := tx.readPlan(p.Ref); err != nil {
		return nil, err
	}
	v := tx.PlanVersions[p.Ref]
	for _, next := range tx.PlanVersions {
		if next.ID == v.ID && next.Version > v.Version {
			return nil, planError("plan_conflict", "The plan has a newer revision.",
				"Use plan.history, read the latest version and review it before retrying.")
		}
	}
	if method == "plan.revise" {
		return tx.stagePlan(p.Plan, v)
	}
	tx.approvePlan(v)
	return v, nil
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
	if _, err := tx.readPlan(ref); err != nil {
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
	switch j.State {
	case "waiting", "paused", "blocked", "failed":
		// Preserve the parent's scheduling decision and all dependencies.
	case "running", "assigned", "awaiting_plan":
		if err := tx.redeliver(j); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("apply a plan to queued, active, blocked or failed work")
	}
	j.PlanRef = ref
	tx.dirty = true
	return object{"task": j.ID, "state": j.State, "plan_ref": v.Ref, "plan_id": v.ID, "plan_version": v.Version}, nil
}
