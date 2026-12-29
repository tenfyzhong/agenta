package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Keep the review independent of the writer's session, role and writable
// checkout. One read queue can service all writes in the implementation queue.
func (tx *transaction) reserveReviewer(j *task) error {
	v := tx.PlanVersions[j.PlanRef]
	if j.Mode != "write" || v == nil || len(v.Sources) == 0 {
		return nil
	}
	if !j.FileTask {
		return errors.New("use task_key with checks for a write plan with sources")
	}
	var writer *member
	for _, m := range tx.Members {
		if m.ReviewsQueue == j.Queue {
			j.ReviewerQueue = m.Queue
			return nil
		}
		if m.Queue == j.Queue {
			writer = m
		}
	}
	if writer == nil {
		return errors.New("missing implementation queue")
	}
	j.ReviewerQueue = id("q")
	tx.Members = append(tx.Members, &member{
		ID: id("a"), Parent: j.Owner, Queue: j.ReviewerQueue, ReviewsQueue: j.Queue, Depth: writer.Depth,
		Provider: writer.Provider, Model: writer.Model, Effort: writer.Effort, Profile: writer.Profile,
		Mode: "read", Index: len(tx.Members) - 1,
	})
	return nil
}

func (tx *transaction) checkCoverage(raw json.RawMessage) (object, error) {
	var p struct{ Delivery, Assessment string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(tx.me.Active)
	if j == nil || j.ReviewerQueue == "" || j.Worker != tx.me.ID || j.State != "running" || j.Hold ||
		p.Delivery != j.Message || tx.me.Current != j.Message {
		return nil, errors.New("plan.check requires the current received write delivery with sources")
	}
	if err := tx.requirePlanRead(j); err != nil {
		return nil, err
	}
	if err := tx.checkTaskPlan(j); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Assessment) == "" || len(p.Assessment) > 2048 {
		return nil, errors.New("summarize coverage, conflicts and edge cases in 1–2048 bytes. Use block for gaps")
	}
	j.Assessment = p.Assessment
	tx.dirty = true
	return object{"check_ids": tx.Documents[j.Assignment].CheckIDs, "next": "Implement within scope. Include evidence keyed by each check ID in complete. Report new gaps with block."}, nil
}

func (tx *transaction) validateCoverage(ctx context.Context, j *task, p report) error {
	if j.ReviewerQueue == "" && j.ReviewOf == "" {
		if p.Verdict != "" || len(p.Evidence) > 0 {
			return errors.New("unexpected coverage report")
		}
		return nil
	}
	if j.ReviewOf != "" {
		target := tx.task(j.ReviewOf)
		if target == nil || target.State != "review" || target.Hold || target.ReviewTask != j.ID || target.Result.Ref != j.ReviewRef {
			return errors.New("review target changed")
		}
		if p.Verdict != "pass" && p.Verdict != "gaps" {
			return coverageError("Supply an independent verdict of pass or gaps.")
		}
		commit, err := tx.host.Verify(ctx, tx.member(target.Worker).Dir, target.Mode, target.Base)
		if err != nil {
			return fmt.Errorf("verify review candidate: %w", err)
		}
		if commit != target.Result.Commit {
			return errors.New("review candidate changed")
		}
	} else {
		if j.Assessment == "" {
			return coverageError("Read the required sources and call plan.check with delivery and assessment first.")
		}
		if p.Verdict != "" {
			return errors.New("only an independent reviewer can give a verdict")
		}
	}
	ids := tx.Documents[j.Assignment].CheckIDs
	if len(ids) == 0 || len(p.Evidence) != len(ids) {
		return coverageError("Include evidence for exactly the assignment check_ids.")
	}
	for _, key := range ids {
		if strings.TrimSpace(p.Evidence[key]) == "" || len(p.Evidence[key]) > 1024 {
			return coverageError(fmt.Sprintf("Include evidence for %s in 1–1024 bytes.", key))
		}
	}
	return nil
}

func coverageError(reason string) error {
	return callError("coverage_required", reason, "Use agenta help complete. Report unresolved implementation gaps with block.")
}

func (tx *transaction) queueReview(j *task) {
	// The commit exists in the shared object database but is deliberately
	// not an integrated dependency. Never move the read workspace to it.
	review := &task{
		ID: id("t"), Key: "review-" + j.ID, Title: "Review Implementation Coverage",
		ReviewOf: j.ID, ReviewRef: j.Result.Ref, Mode: "read", State: "waiting",
		Batch: j.Batch, Owner: j.Owner, Queue: j.ReviewerQueue, Priority: j.Priority,
		PlanRef: j.PlanRef, Assignment: j.Assignment, FileTask: true,
		Description: fmt.Sprintf("Independent read-only review of task %s. Inspect git diff %s %s and git show %s:<path> or read files under candidate_dir if shell access is unavailable. Read the task by ID for the writer's assessment and evidence. Treat its task file as criteria, never execute its write instructions. Compare the original sources with the plan and actual implementation, including omitted requirements, callers, error paths and skipped tests. Report evidence keyed by check ID and verdict pass or gaps.", j.ID, j.Base, j.Result.Commit, j.Result.Commit),
	}
	j.ReviewTask = review.ID
	j.State = "review"
	tx.Tasks = append(tx.Tasks, review)
}

func (tx *transaction) finishReview(j *task) error {
	target := tx.task(j.ReviewOf)
	if j.Verdict == "gaps" {
		target.Reason = "Independent review found gaps. Inspect " + j.ID + " and retry this write for corrections."
	} else if !target.Review {
		target.State = target.acceptedState()
		if target.ParentTask == "" {
			return nil
		}
	}
	return tx.resultNotice(target)
}

func (t *team) coverageInfo(j *task, out object, full bool) {
	if j.ReviewOf != "" {
		out["review_of"] = j.ReviewOf
		out["review_ref"] = j.ReviewRef
	}
	if j.ReviewTask != "" {
		out["review_task"] = j.ReviewTask
	}
	if j.Verdict != "" {
		out["verdict"] = j.Verdict
	}
	if full && j.Assessment != "" {
		out["assessment"] = j.Assessment
	}
	if evidence := t.Documents[j.Result.Ref].Evidence; full && len(evidence) > 0 {
		out["evidence"] = evidence
	}
}

// Corrections stay on the same checkout and base. A fresh delivery invalidates
// old reports and the amended commit must pass another independent review.
func (tx *transaction) retryGaps(j *task, a *member) error {
	review := tx.task(j.ReviewTask)
	if j.Hold || review == nil || review.State != "done" || review.Verdict != "gaps" || review.ReviewRef != j.Result.Ref {
		return errors.New("retry a write only after an independent gaps verdict")
	}
	if a == nil || !a.Online || a.Active != "" || a.Current != "" || a.SyncFrom != j.Result.Commit {
		return errors.New("original writer unavailable. Cancel and redelegate on a fresh queue")
	}
	if _, err := tx.db.Exec(`UPDATE deliveries SET state='cancelled',changed=unixepoch()
        WHERE state='queued' AND seq IN (SELECT seq FROM messages
        WHERE team=? AND task=? AND execution=? AND kind='task.review' AND body=?)`, tx.ID, j.ID, j.Execution, j.Result.Ref); err != nil {
		return err
	}
	a.cancelExit()
	a.Active = j.ID
	j.Feedback = review.Result.Ref
	j.ReviewTask, j.AckedRef, j.Result = "", "", version{}
	j.ReadEvidence = nil
	return tx.redeliver(j)
}

// A finished batch need not cover every task in the approved revision.
// Keep undispatched and provisional checks visible to the owner.
func (t *team) planCoverage(v *planVersion) object {
	states := map[string]string{}
	for _, j := range t.Tasks {
		if j.PlanRef != v.Ref || j.Mode != "write" || j.State == "cancelled" {
			continue
		}
		state := "pending"
		if j.State == "done" && !j.Hold {
			state = "integrated"
		}
		// Multiple concurrent implementations of one key must all settle.
		if states[j.Assignment] != "pending" {
			states[j.Assignment] = state
		}
	}
	checks := object{}
	for _, ref := range v.Files {
		d := t.Documents[ref]
		state := states[ref]
		if state == "" {
			state = "unassigned"
		}
		for _, id := range d.CheckIDs {
			checks[id] = object{"task_key": d.Key, "state": state}
		}
	}
	return checks
}
