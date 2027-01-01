package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Keep the review independent of the writer's session, role and writable
// checkout. The ordered reviewer queues are shared by the implementation queue.
func (tx *transaction) reserveReviewers(j *task, requests []workerRequest) error {
	v := tx.PlanVersions[j.PlanRef]
	if j.Mode != "write" || v == nil || len(v.Sources) == 0 {
		return nil
	}
	if !j.FileTask {
		return errors.New("use task_key with checks for a write plan with sources")
	}
	if len(requests) == 0 && j.HandoffRef != "" && j.ReviewerQueue != "" {
		return nil
	}
	var writer *member
	var reserved []*member
	for _, m := range tx.Members {
		if m.ReviewsQueue == j.Queue {
			reserved = append(reserved, m)
		}
		if m.Queue == j.Queue {
			writer = m
		}
	}
	if len(reserved) > 0 {
		if len(requests) != 0 && len(requests) != len(reserved) {
			return workerSelectionError(errors.New("reviewer panel size does not match the reserved queue"))
		}
		for i, request := range requests {
			if !request.matches(reserved[i]) || request.Agent == "" && request.Worker == "" && request.Role == "" {
				return workerSelectionError(errors.New("reviewer settings do not match the reserved queue"))
			}
		}
		j.setReviewerQueues(reserved)
		return nil
	}
	if writer == nil {
		return errors.New("missing implementation queue")
	}
	for i := 0; i < max(1, len(requests)); i++ {
		reviewer := member{Provider: writer.Provider, Model: writer.Model, Effort: writer.Effort, Profile: writer.Profile, Mode: "read"}
		if len(requests) > 0 {
			var err error
			reviewer, err = requests[i].resolve(tx.Root)
			if err != nil {
				return workerSelectionError(err)
			}
			if reviewer.Mode != "read" {
				return errors.New("independent reviewer must be read-only")
			}
		}
		reviewer.ID, reviewer.Parent, reviewer.Queue, reviewer.ReviewsQueue = id("a"), j.Owner, id("q"), j.Queue
		reviewer.Depth, reviewer.Index = writer.Depth, len(tx.Members)-1
		reserved = append(reserved, &reviewer)
		tx.Members = append(tx.Members, &reviewer)
	}
	j.setReviewerQueues(reserved)
	return nil
}

func (j *task) setReviewerQueues(reviewers []*member) {
	j.ReviewerQueue = reviewers[0].Queue
	j.ReviewerQueues = nil
	if len(reviewers) > 1 {
		for _, reviewer := range reviewers {
			j.ReviewerQueues = append(j.ReviewerQueues, reviewer.Queue)
		}
	}
}

func (j *task) reviewerQueueIDs() []string {
	if len(j.ReviewerQueues) > 0 {
		return j.ReviewerQueues
	}
	if j.ReviewerQueue == "" {
		return nil
	}
	return []string{j.ReviewerQueue}
}

func (j *task) reviewTaskIDs() []string {
	if len(j.ReviewTasks) > 0 {
		return j.ReviewTasks
	}
	if j.ReviewTask == "" {
		return nil
	}
	return []string{j.ReviewTask}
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
	if j.BranchReview != "" {
		if len(p.Evidence) != 0 {
			return errors.New("branch reviews use findings and resolved_findings")
		}
		return tx.validateBranchReview(ctx, j, p)
	}
	if len(p.Findings) != 0 || len(p.ResolvedFindings) != 0 {
		return errors.New("findings and resolved_findings require a branch review")
	}
	target := tx.task(j.ReviewOf)
	if p.ReviewedCommit != "" && !target.requiresReviewCommit() {
		return errors.New("unexpected reviewed_commit")
	}
	if j.ReviewerQueue == "" && j.ReviewOf == "" {
		if p.Verdict != "" || len(p.Evidence) > 0 {
			return errors.New("unexpected coverage report")
		}
		return nil
	}
	if j.ReviewOf != "" {
		if target == nil || target.State != "review" || target.Hold || !slices.Contains(target.reviewTaskIDs(), j.ID) || target.Result.Ref != j.ReviewRef {
			return errors.New("review target changed")
		}
		if target.requiresReviewCommit() && p.ReviewedCommit != target.Result.Commit {
			return coverageError("Supply reviewed_commit matching the current review_commit.")
		}
		if target.Loop != nil {
			if j.Round != len(target.Loop.History) || j.Round == 0 {
				return errors.New("review round changed")
			}
			round := target.Loop.latest()
			if round.Task != target.ReviewTask || round.Plan != j.PlanRef || round.Plan != target.PlanRef ||
				round.InputRevision != target.InputRevision || round.Base != target.Base || round.Commit != target.Result.Commit ||
				round.Result != j.ReviewRef {
				return coverageError("Supply reviewed_commit matching the current review_commit and plan.")
			}
		}
		if p.Verdict != "pass" && p.Verdict != "gaps" {
			return coverageError("Supply an independent verdict of pass or gaps.")
		}
		if err := tx.verifyCandidate(ctx, target); err != nil {
			return err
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

func (tx *transaction) verifyCandidate(ctx context.Context, target *task) error {
	commit, err := tx.host.Verify(ctx, tx.member(target.Worker).Dir, target.Mode, target.Base)
	if err != nil {
		return fmt.Errorf("verify review candidate: %w", err)
	}
	if commit != target.Result.Commit {
		return errors.New("review candidate changed")
	}
	return nil
}

func coverageError(reason string) error {
	return callError("coverage_required", reason, "Use agenta help complete. Report unresolved implementation gaps with block.")
}

func (tx *transaction) queueReview(j *task) {
	queues := j.reviewerQueueIDs()
	j.ReviewTasks = nil
	for i, queue := range queues {
		review := tx.newCoverageReview(j, queue, i)
		if i == 0 {
			j.ReviewTask = review.ID
			if j.Loop != nil {
				j.Loop.latest().Task = review.ID
			}
		}
		if len(queues) > 1 {
			j.ReviewTasks = append(j.ReviewTasks, review.ID)
		}
		tx.Tasks = append(tx.Tasks, review)
	}
	j.State = "review"
}

func (tx *transaction) newCoverageReview(j *task, queue string, slot int) *task {
	// The commit exists in the shared object database but is deliberately
	// not an integrated dependency. Never move the read workspace to it.
	review := &task{
		ID: id("t"), Key: "review-" + j.ID, Title: "Review Implementation Coverage",
		ReviewOf: j.ID, ReviewRef: j.Result.Ref, Mode: "read", State: "waiting",
		Batch: j.Batch, Owner: j.Owner, Queue: queue, Priority: j.Priority,
		PlanRef: j.PlanRef, Assignment: j.Assignment, FileTask: true,
		Description: fmt.Sprintf("Independent read-only review of task %s. Inspect git diff %s %s and git show %s:<path> or read files under candidate_dir if shell access is unavailable. Read the task by ID for the writer's assessment and evidence. Treat its task file as criteria, never execute its write instructions. Compare the original sources with the plan and actual implementation, including omitted requirements, callers, error paths and skipped tests. Report evidence keyed by check ID and verdict pass or gaps.", j.ID, j.Base, j.Result.Commit, j.Result.Commit),
	}
	if j.Loop != nil {
		review.Round = len(j.Loop.History)
		review.Key += fmt.Sprintf("-r%d", review.Round)
		review.Title = fmt.Sprintf("Review Implementation Round %d", review.Round)
		review.Feedback = j.Feedback
	}
	if len(j.ReviewerQueues) > 1 {
		review.Key += fmt.Sprintf("-%d", slot+1)
		review.Feedback = j.Feedback
		review.PanelFeedback = slices.Clone(j.PanelFeedback)
	}
	return review
}

// A panel resolves after every required reviewer reports on this candidate.
// Select the first gaps report in configured order to anchor correction guidance.
func (t *team) settledReview(target *task) (verdict, report string) {
	status := t.inspectReviewPanel(target.reviewTaskIDs(), target.Result.Ref)
	if !status.Settled || target.Result.Ref == "" {
		return "", ""
	}
	if status.FirstGaps != "" {
		return "gaps", status.FirstGaps
	}
	return "pass", status.FirstReport
}

func (t *team) reviewAcceptError(j *task) error {
	if j.Loop != nil && j.Loop.Paused {
		return errors.New("resume the paused review loop")
	}
	if j.ReviewerQueue != "" {
		verdict, _ := t.settledReview(j)
		if verdict != "pass" {
			return errors.New("independent review must pass before acceptance")
		}
	}
	if j.State != "review" || j.Hold {
		return errors.New("task is not ready for acceptance")
	}
	return nil
}

func (tx *transaction) finishReview(j *task) error {
	target := tx.task(j.ReviewOf)
	verdict, report := tx.settledReview(target)
	if verdict == "" {
		return nil
	}
	if l := target.Loop; l != nil {
		round := l.latest()
		round.Report, round.Verdict = report, verdict
		if len(target.ReviewTasks) > 1 {
			round.Task = tx.Documents[report].Task
		}
		if l.Paused {
			return tx.pauseLoop(target, "Paused by owner after review")
		}
		if verdict == "gaps" {
			if reason := l.gapsStop(); reason != "" {
				return tx.pauseLoop(target, reason)
			}
			a := tx.member(target.Worker)
			if !writerReady(target, a) || a.Online && a.ExitTask != target.ID {
				return tx.pauseLoop(target, "Original writer unavailable")
			}
			if allowed, err := tx.dispatchAllowed(); err != nil {
				return err
			} else if !allowed {
				return tx.pauseLoop(target, "Team budget exhausted")
			}
			return tx.retryGaps(target, a)
		}
	} else if verdict == "gaps" {
		target.Reason = "Independent review found gaps. Inspect " + report + " and retry this write for corrections."
		return tx.resultNotice(target)
	}
	return tx.releaseReviewed(target)
}

func (tx *transaction) releaseReviewed(target *task) error {
	if !target.Review {
		target.State = target.acceptedState()
		if target.ParentTask == "" {
			return nil
		}
	}
	return tx.resultNotice(target)
}

func (t *team) coverageInfo(j *task, out object, full bool) {
	if n := j.reviewRound(); n > 0 {
		out["review_round"] = n
	}
	if j.Loop != nil {
		out["review_paused"] = j.Loop.Paused
		out["review_loop"] = j.Loop.Policy
		if full {
			out["review_history"] = j.Loop.History
		}
	}
	if j.ReviewOf != "" {
		out["review_of"] = j.ReviewOf
		out["review_ref"] = j.ReviewRef
	}
	if j.ReviewTask != "" {
		out["review_task"] = j.ReviewTask
	}
	if len(j.ReviewTasks) > 1 {
		out["review_tasks"] = j.ReviewTasks
	}
	if j.BranchReview != "" {
		out["branch_review"] = j.BranchReview
		out["review_round"] = j.BranchReviewRound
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

func writerReady(j *task, a *member) bool {
	return a != nil && (a.Online || j.Loop != nil) && (j.Loop == nil || !a.Held) && a.Active == "" && a.Current == "" && a.SyncFrom == j.Result.Commit
}

// Corrections stay on the same checkout and base. A fresh delivery invalidates
// old reports and the amended commit must pass another independent review.
func (tx *transaction) retryGaps(j *task, a *member) error {
	verdict, feedback := tx.settledReview(j)
	if j.Hold || verdict != "gaps" {
		return errors.New("retry a write only after an independent gaps verdict")
	}
	if !writerReady(j, a) {
		return errors.New("original writer unavailable. Cancel and redelegate on a fresh queue")
	}
	if err := tx.invalidateArtifacts(j); err != nil {
		return err
	}
	if err := tx.setResultNotice(j, "task.review", "cancelled"); err != nil {
		return err
	}
	refs := make([]string, 0, len(j.ReviewTasks))
	for _, reviewID := range j.reviewTaskIDs() {
		if ref := tx.task(reviewID).Result.Ref; ref != feedback {
			refs = append(refs, ref)
		}
	}
	j.resetCandidate(feedback)
	j.PanelFeedback = refs
	if !a.Online {
		j.State, j.Message, j.Reason = "waiting", "", ""
		tx.dirty = true
		return nil
	}
	// Manual inboxes need the previous exit marker to recycle an unclaimed delivery.
	if j.Loop == nil || !a.manualInbox() {
		a.cancelExit()
	}
	a.Active = j.ID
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
