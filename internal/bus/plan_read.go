package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

type planRead struct {
	SelfConfirmed bool
	Session       string
	Digest        string
	Next          int64
	ReadAt        int64
}

func (t *team) hasReadPlan(a *member, ref string) bool {
	progress, ok := a.PlanReads[ref]
	doc, exists := t.Documents[ref]
	return ok && exists && progress.ReadAt != 0 && progress.Digest == doc.Digest && progress.Session == a.Session
}

// Record only contiguous full pages. An arbitrary cursor remains useful for
// browsing an older version without counting the skipped pages as read.
func (tx *transaction) recordPlanRead(ref, view string, after, cursor int64) {
	a := tx.me
	if a.Parent == "" || view != "full" || tx.hasReadPlan(a, ref) {
		return
	}

	digest := tx.Documents[ref].Digest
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
	if len(tx.required(j)) == 0 || tx.hasReadAssignment(tx.me, j) {
		return nil
	}
	return callError("plan_read_required", "Read the entire assigned plan before reporting results.",
		"For each required ref use read with view full from the first page through every cursor, or read its local path then plan.confirm with ref and digest.",
		"Retry the report while the assignment is active. If the task is blocked, ask the parent to retry it.")
}

// Root sources remain mandatory for all assignments, including saved plans
// created before task-level selection. Independent reviewers see every source.
func (t *team) needsSource(j *task, ref string) bool {
	key := t.Documents[ref].Key
	return j.ReviewOf != "" || j.BranchReview != "" || t.PlanVersions[j.PlanRef].Files[markdown.GlobalSources+"/"+key+".md"] == ref ||
		slices.Contains(t.Documents[j.Assignment].SourceKeys, key)
}

func (t *team) references(j *task) map[string]string {
	if j.Discussion != "" {
		return t.discussionReferences(j)
	}
	if j.PlanRef == "" {
		return nil
	}
	index := make(map[string]string)
	for _, ref := range t.PlanVersions[j.PlanRef].Sources {
		if !t.needsSource(j, ref) {
			index[t.Documents[ref].Key] = ref
		}
	}
	return index
}

func (t *team) required(j *task) []string {
	if j.Discussion != "" {
		return t.discussionRequiredRefs(j)
	}
	var refs []string
	if j.activeHandoff() {
		refs = append(refs, j.HandoffRef)
		if saved := t.Documents[j.HandoffRef].Checkpoint; saved != nil && saved.Result != "" {
			refs = append(refs, saved.Result)
		}
	}
	if j.PlanRef == "" {
		if j.BranchReview != "" && j.Feedback != "" {
			refs = append(refs, j.Feedback)
		}
		return refs
	}
	refs = append(refs, j.PlanRef)
	if j.FileTask {
		refs = append(refs, j.Assignment)
		for _, key := range t.Documents[j.Assignment].Requires {
			refs = append(refs, t.PlanVersions[j.PlanRef].Files["sections/"+key+".md"])
		}
	}
	for _, ref := range t.PlanVersions[j.PlanRef].Sources {
		if t.needsSource(j, ref) {
			refs = append(refs, ref)
		}
	}
	if j.ReviewRef != "" {
		refs = append(refs, j.ReviewRef)
	}
	if j.Feedback != "" {
		refs = append(refs, j.Feedback)
	}
	refs = append(refs, j.PanelFeedback...)
	return refs
}

func (t *team) hasReadAssignment(a *member, j *task) bool {
	for _, ref := range t.required(j) {
		if !t.hasReadPlan(a, ref) {
			return false
		}
	}
	return true
}

func (tx *transaction) confirm(raw json.RawMessage) (object, error) {
	var p struct{ Ref, Digest string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(tx.me.Active)
	if j == nil || j.Worker != tx.me.ID || tx.me.Current != j.Message || !slices.Contains(tx.required(j), p.Ref) || p.Digest != tx.Documents[p.Ref].Digest {
		return nil, errors.New("confirm an assigned file with its exact digest")
	}
	if err := tx.verifyFiles([]string{p.Ref}); err != nil {
		return nil, err
	}
	if !tx.hasReadPlan(tx.me, p.Ref) {
		if tx.me.PlanReads == nil {
			tx.me.PlanReads = map[string]planRead{}
		}
		tx.me.PlanReads[p.Ref] = planRead{Digest: p.Digest, Session: tx.me.Session, ReadAt: time.Now().Unix(), SelfConfirmed: true}
		tx.dirty = true
	}
	return object{"ref": p.Ref, "self_confirmed": tx.me.PlanReads[p.Ref].SelfConfirmed}, nil
}
