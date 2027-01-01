package bus

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/delivery"
)

func (j *task) recordAssignmentRef(msgID string) {
	if msgID == "" || j.Assignment == "" || j.ReviewOf != "" {
		return
	}
	if j.AssignmentRefs == nil {
		j.AssignmentRefs = make(map[string]string)
	}
	if _, exists := j.AssignmentRefs[msgID]; exists {
		return
	}
	j.AssignmentRefs[msgID] = j.Assignment
}

func (j *task) finished() bool {
	return dashboardFinal(j.State) && !(j.State == "done" && j.Hold)
}

func (tx *transaction) failTask(j *task, a *member, state, reason string) error {
	if err := tx.withdrawQuestionWait(j); err != nil {
		return err
	}
	if err := tx.cancelChildren(j); err != nil {
		return err
	}
	j.State = state
	j.Reason = short(reason, 640)
	if j.Message != "" {
		if err := tx.cancelUnread(j.Message); err != nil {
			return err
		}
	}
	if a.Active == j.ID {
		a.cancelExit()
		a.Active = ""
	}
	if a.Current == j.Message {
		a.releaseDelivery()
	}
	if j.Discussion != "" {
		return tx.onDiscussionTurnFailed(j, state, j.Reason)
	}
	_, err := tx.emit(message{From: a.ID, To: j.Owner, Kind: "task." + state, Text: j.Reason, Task: j.ID, Execution: j.Execution})
	return err
}

const staleDependencyReason = "dependency changed. Review and refresh the snapshot"

func (tx *transaction) publish(j *task, text, commit string, p report) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("provide nonempty text")
	}
	ref, err := tx.stageReport(j, text, p)
	if err != nil {
		return err
	}
	_, err = tx.db.Exec("INSERT INTO results VALUES(?,?,?,?,?,?,?,unixepoch())", ref, tx.ID, j.ID, j.Execution, tx.me.ID, short(text, 480), commit)
	if err != nil {
		return err
	}
	j.Result = version{Task: j.ID, Ref: ref, Summary: short(text, 480), Verification: p.Verification, Commit: commit}
	tx.dirty = true
	return tx.holdDependents(j.ID, ref, func(v version) bool { return v.Artifact == "" })
}
func (tx *transaction) finish(ctx context.Context, text string, p report) (any, error) {
	a := tx.me
	if a.Current == "" {
		return nil, errors.New("no current delivery. Call receive first")
	}
	m, err := tx.message(a.Current)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("missing result text")
	}
	if m.State != "acknowledged" {
		return nil, errors.New("read the current delivery before completing")
	}
	if m.Kind != "task.assign" {
		if p.ResultRef != "" {
			return nil, errors.New("result_ref requires a task assignment")
		}
		a.releaseDelivery()
		tx.dirty = true
		if m.Kind == "message.question" || m.Kind == "decision.request" {
			var answer message
			answer, err = tx.emit(message{From: a.ID, To: m.From, Task: m.Task, Execution: m.Execution,
				Kind: m.replyKind(), Reply: m.ID, Thread: m.Thread, Text: text, Depth: m.Depth + 1})
			if err == nil {
				err = tx.answerQuestion(answer, false)
			}
		}
		return object{"status": "answered"}, err
	}
	j := tx.task(m.Task)
	if j == nil || j.Execution != m.Execution || j.Message != m.ID || j.Worker != a.ID || (j.State != "running" && j.State != "awaiting_result" && j.State != "awaiting_plan" && j.State != "awaiting_children") {
		return nil, errors.New("inactive execution")
	}
	if j.Hold {
		return nil, errors.New("dependency changed. Ask the parent to refresh the snapshot")
	}
	if err := tx.checkTaskPlan(j); err != nil {
		return nil, err
	}
	if err := tx.requirePlanRead(j); err != nil {
		return nil, err
	}
	if err := tx.validateCoverage(ctx, j, p); err != nil {
		return nil, err
	}
	if err := tx.validateDiscussionTurn(j, p); err != nil {
		return nil, err
	}
	if !tx.childrenReady(j) {
		return nil, errChildrenPending
	}
	commit, err := tx.host.Verify(ctx, a.Dir, j.Mode, j.Base)
	if err != nil {
		return nil, err
	}
	if j.Mode == "write" && commit == "" {
		return nil, errors.New("missing verified worker commit")
	}
	if err = tx.publish(j, text, commit, p); err != nil {
		return nil, err
	}
	j.ReplyWait = ""
	if j.State != "running" {
		if err := tx.retireFailureNotices(j); err != nil {
			return nil, err
		}
	}
	j.ReadEvidence = map[string]string{}
	for _, ref := range tx.required(j) {
		method := "paged"
		if a.PlanReads[ref].SelfConfirmed {
			method = "self_confirmed"
		}
		j.ReadEvidence[ref] = method
	}
	j.State = j.acceptedState()
	j.Verdict = p.Verdict
	if j.BranchReview != "" {
		j.BranchFindings, j.BranchResolved = p.Findings, p.ResolvedFindings
	}
	j.Stance = p.Stance
	// A worker can produce several pending results in one batch. Only its
	// latest verified tip may be moved when the checkout is reused.
	a.SyncFrom = commit
	j.Reason = ""
	if j.Review {
		j.State = "review"
	}
	j.finishHandoff()
	a.Active = ""
	a.UnclaimedLaunch = false
	a.releaseDelivery()
	a.ExitTask = j.ID
	if j.Mode == "write" {
		// Integration can delay the result notice past a new follow-up.
		a.ExitInboxSeq = tx.latestActorSeq(a.ID)
	}
	if j.ReviewerQueue != "" {
		err = tx.submitCandidate(ctx, j)
	} else if j.Round > 0 {
		// Automatic review results stay in the batch without waking the parent.
		err = tx.finishReview(j)
	} else if j.Discussion != "" {
		err = tx.advanceDiscussion(j)
	} else if j.State != "pending_integration" || j.ParentTask != "" {
		err = tx.resultNotice(j)
		if err == nil && j.ReviewOf != "" {
			err = tx.finishReview(j)
		}
	}
	return object{"task": j.ID, "ref": j.Result.Ref, "status": j.State,
		"next": "Result recorded. End this turn so Agenta can handle delivery and worker cleanup."}, err
}

type hookEvent struct {
	ContinuationActive                  bool `json:"continuation_active,omitempty"`
	Manual                              bool `json:"manual,omitempty"`
	Kind, Session, Turn, Text, Delivery string
}

// Only the first delivery can safely accept a legacy report without an ID.
// Older persisted workers have no known first delivery, so require an ID.
func (a *member) isFollowUp(delivery string) bool {
	return delivery != "" && delivery != a.FirstDelivery
}

func (a *member) checkReportDelivery(id, resultRef string) error {
	if id != "" && id != a.Current {
		return errors.New("report does not match the current delivery")
	}
	// stageReport verifies the draft's delivery, execution and input version.
	if id == "" && resultRef == "" && a.isFollowUp(a.Current) {
		return errors.New("include delivery using the message ID from the prompt or receive event for this work")
	}
	return nil
}

func (tx *transaction) worker(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	a := tx.me
	if method == "hold" || method == "release" || method == "handback" {
		var args struct{ Agent string }
		if err := decode(raw, &args); err != nil {
			return nil, err
		}
		if args.Agent != "" {
			a = tx.member(args.Agent)
			if a == nil || a.Parent != tx.me.ID {
				return nil, errors.New("only the parent can control another worker")
			}
		}
		if a.Parent == "" {
			return nil, errors.New("specify a worker")
		}
		if method == "handback" {
			return tx.handback(a)
		}
		a.Held = method == "hold"
		a.ExitAfter = 0
		tx.dirty = true
		return object{"agent": a.ID, "held": a.Held}, nil
	}
	if a.Parent == "" {
		return nil, errors.New("only a worker can perform this operation")
	}
	if method == "complete" {
		var result report
		if err := decode(raw, &result); err != nil {
			return nil, err
		}
		if len(result.Summary) > 2048 || len(result.Verification) > 1024 {
			return nil, errors.New("use result.prepare for long reports")
		}
		if err := a.checkReportDelivery(result.Delivery, result.ResultRef); err != nil {
			return nil, err
		}
		if result.Usage != nil {
			if err := tx.recordUsage(a.Current, *result.Usage); err != nil {
				return nil, err
			}
		}
		return tx.finish(ctx, result.Summary, result)
	}
	var p hookEvent
	if e := decode(raw, &p); e != nil {
		return nil, e
	}
	if p.Delivery != "" && method != "block" && method != "fail" {
		return nil, errors.New("delivery is only valid on worker reports")
	}
	ok := object{"status": "ok"}
	switch method {
	case "next":
		if a.TakenOver && !p.Manual {
			return object{"prompt": "", "taken_over": true}, nil
		}
		m, err := tx.pending(a)
		if errors.Is(err, sql.ErrNoRows) {
			return object{"prompt": ""}, nil
		}
		if err != nil {
			return nil, err
		}
		if m.Kind == "task.assign" {
			a.UnclaimedLaunch = false
			a.cancelExit()
		}
		a.Current = m.ID
		return object{"prompt": tx.prompt(m)}, tx.setState(m.ID, "delivering")

	case "block", "fail":
		if err := a.checkReportDelivery(p.Delivery, ""); err != nil {
			return nil, err
		}
		if p.Text == "" {
			return nil, errors.New("reason text is required")
		}
		j := tx.task(a.Active)
		if j == nil || a.Current != j.Message {
			return nil, errors.New("no active task")
		}
		state := "blocked"
		if method == "fail" {
			state = "failed"
		}
		a.UnclaimedLaunch = false
		return ok, tx.failTask(j, a, state, p.Text)
	case "offline":
		p.Kind = "exit"
	}
	ignored := object{"status": "ignored"}
	native := method == "event" && a.nativeHooks()
	if a.Session != "" && a.Session != p.Session && (native || p.Session != "") {
		return ignored, nil
	}
	// A temporary native session can end before the worker is identified.
	// Process exits from the wrapper or Rex use offline directly.
	if native && a.Session == "" && (p.Kind == "exit" || p.Kind == "interrupt") {
		return ignored, nil
	}
	if p.Kind == "start" {
		id, _ := delivery.Parse(p.Text)
		if native && !a.acceptsNativeStart(p, id) {
			if a.Session == "" && id == "" && !a.EndedTurns[p.Turn] {
				// Protect an unbound native pane on evidence of manual user
				// input without binding an unverified session or granting
				// delivery authority.
				if !a.TakenOver || a.ExitTask != "" || a.ExitAfter != 0 {
					a.TakenOver = true
					a.cancelExit()
					tx.dirty = true
				}
			}
			return ignored, nil
		}
		staleCancelled := false
		if id != "" && id != a.Current {
			if m, err := tx.message(id); err == nil && m.To == a.ID && m.State == "cancelled" {
				staleCancelled = true
			}
		}
		if staleCancelled && (a.Current != "" || a.Busy) {
			// Fence a delayed cancelled delivery so it can never clobber an
			// already-claimed or running replacement turn.
			return ignored, nil
		}
		if id != "" && a.Current == "" && a.ExitTask != "" {
			if j := tx.task(a.ExitTask); j != nil && j.State == "cancelled" && j.Message == id {
				// A late launch hook is not a manual takeover.
				return ignored, nil
			}
		}
		a.ExitAfter = 0
		if !staleCancelled && (a.Current == "" || id == "") {
			// A manual turn takes ownership of the interactive session, even
			// while a previous assignment sits in awaiting_plan/awaiting_result.
			a.TakenOver = true
			a.cancelExit()
		}
		if p.Session != "" && a.Session != p.Session && (!native || id != "") {
			if a.ResumeSession == "" || p.Session != a.ResumeSession {
				a.PlanReads = nil
			}
			a.Session = p.Session
			a.ResumeSession = ""
		}
		a.Online = true
		a.Busy = true
		a.TurnEndAfter = 0
		a.Turn = p.Turn
		a.TurnDelivery = ""
		tx.dirty = true
		if a.Current != "" && id == a.Current {
			a.TurnDelivery = a.Current
			a.UnclaimedLaunch = false
			j := tx.task(a.Active)
			if j != nil && j.Message == id {
				if err := tx.confirmDelivery(j); err != nil {
					return nil, err
				}
			}
			m, e := tx.message(a.Current)
			if e != nil {
				return nil, e
			}
			if m.State != "acknowledged" {
				return ok, tx.setState(a.Current, "delivered")
			}
		}
		return ok, nil
	}
	if p.Kind == "delivery_failed" {
		target := cmp.Or(p.Delivery, p.Turn)
		if a.Current == "" || (target != "" && target != a.Current) {
			return ignored, nil
		}
		m, err := tx.message(a.Current)
		if err != nil {
			return nil, err
		}
		if m.State != "delivering" {
			return ignored, nil
		}
		if err := tx.setState(m.ID, "uncertain"); err != nil {
			return nil, err
		}
		reason := strings.TrimSpace(p.Text)
		if reason == "" {
			reason = uncertainDeliveryReason
		} else {
			reason = short(uncertainSubmitPrefix+reason+". Inspect the worker and retry only if the prompt was not received.", 640)
		}
		if j := tx.task(m.Task); m.Kind == "task.assign" && j != nil && j.Message == m.ID && j.State == "assigned" {
			return tx.awaitResult(j, reason)
		}
		a.Current = ""
		tx.dirty = true
		return ok, nil
	}
	if p.Turn != "" && a.Turn != "" && p.Turn != a.Turn {
		return ignored, nil
	}
	if native && (p.Kind == "stop" || p.Kind == "interrupt") {
		if result, err := tx.checkNativeEnd(a, p); result != nil || err != nil {
			return result, err
		}
	}
	if a.Busy && a.Current == "" && a.Active == "" && a.TurnDelivery != "" &&
		(p.Kind == "stop" || p.Kind == "interrupt") && a.matchesCancelledTurn(p) {
		if j := tx.task(a.ExitTask); j != nil && j.State == "cancelled" && j.Message == a.TurnDelivery {
			// Once that exact turn ends, its stop request must not reach
			// another assignment. A held worker still stays online.
			if err := tx.updateQueuedNotice(j, a.ID, "task.cancel", "", "cancelled"); err != nil {
				return nil, err
			}
		}
	}
	switch p.Kind {
	case "takeover":
		if p.Turn == "" || p.Turn != a.Turn {
			return ignored, nil
		}
		a.TakenOver = true
		a.cancelExit()
		tx.dirty = true
		return ok, nil
	case "stop":
		if !a.Busy {
			return ignored, nil
		}
		a.Busy = false
		tx.dirty = true
		if a.Current == "" || a.TurnDelivery != a.Current {
			return ok, nil
		}
		if strings.TrimSpace(p.Text) == "" {
			if j := tx.task(a.Active); j != nil && j.Message == a.Current {
				if (a.Provider == "agy" || a.Provider == "antigravity") && !p.ContinuationActive && a.RetryDelivery != a.Current {
					a.Busy = true
					a.RetryDelivery = a.Current
					return object{"status": "continue"}, nil
				}
				return tx.awaitResult(j, "No visible final response. Complete the current delivery or retry it.")
			}
			return object{"status": "awaiting_result"}, nil
		}
		res, e := tx.finish(ctx, p.Text, report{})
		if e != nil {
			// Preserve a failed handoff for inspection and an explicit retry.
			m, err := tx.message(a.Current)
			if err != nil {
				return nil, err
			}
			if j := tx.task(a.Active); j != nil && m.Kind == "task.assign" {
				if errors.Is(e, errChildrenPending) {
					j.State, j.Reason = "awaiting_children", e.Error()
					if j.Discussion != "" {
						return object{"status": "blocked", "reason": j.Reason}, tx.onDiscussionTurnFailed(j, j.State, j.Reason)
					}
					_, err := tx.emit(message{From: a.ID, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "task.blocked", Text: j.Reason})
					return object{"status": "blocked", "reason": j.Reason}, err
				}
				var problem *callProblem
				if errors.As(e, &problem) && (problem.Code == "plan_read_required" || problem.Code == "coverage_required" || problem.Code == "stance_required") {
					// Preserve the acknowledged assignment and its Git base. The
					// worker may already have committed before this stop hook.
					j.State, j.Reason = "awaiting_plan", problem.Error()
					if j.Discussion != "" {
						return object{"status": "blocked", "reason": j.Reason}, tx.onDiscussionTurnFailed(j, j.State, j.Reason)
					}
					_, err := tx.emit(message{From: a.ID, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "task.blocked", Text: j.Reason})
					return object{"status": "blocked", "reason": j.Reason}, err
				}
				if !j.Hold {
					return object{"status": "blocked", "reason": e.Error()}, tx.failTask(j, a, "blocked", e.Error())
				}
				j.State = "stale"
			}
			a.Current = ""
			if _, err = tx.emit(message{From: a.ID, To: m.From, Task: m.Task, Execution: m.Execution, Kind: "task.blocked", Text: short(e.Error(), 400)}); err != nil {
				return nil, err
			}
			return object{"status": "blocked", "reason": e.Error()}, nil
		}
		return res, nil
	case "interrupt", "exit":
		wasBusy := a.Busy
		a.Busy = false
		tx.dirty = true
		if p.Kind == "exit" {
			var resumeSession, resumeBlock string
			var resumeReads map[string]planRead
			if !wasBusy && a.Active == "" && tx.canPreserveResume(a) {
				resumeSession = a.Session
				if a.Block != "" {
					if _, pending := tx.PendingCloses[a.Block]; pending {
						resumeBlock = a.Block
					}
				}
				resumeReads = a.PlanReads
			}
			if err := tx.markOffline(a); err != nil {
				return nil, err
			}
			if resumeSession != "" {
				a.ResumeSession = resumeSession
				a.ResumeBlock = resumeBlock
				a.PlanReads = resumeReads
			}
		}
		if j := tx.task(a.Active); j != nil {
			if p.Kind == "interrupt" && j.State == awaitingPeerReply {
				if a.Current != "" {
					return tx.unreportedEnd(a, "interrupted while waiting for a reply")
				}
				return ok, nil
			}
			if p.Kind == "interrupt" && j.State == "assigned" && j.Message != a.Current {
				// An interrupted old turn cannot cancel its queued replacement.
				if a.Current != "" {
					return tx.unreportedEnd(a, "interrupted")
				}
				return ok, nil
			}
			return ok, tx.failTask(j, a, "blocked", "worker "+p.Kind)
		}
		if a.Current != "" {
			mid := a.Current
			a.Current = ""
			return ok, tx.setState(mid, "uncertain")
		}
		return ok, nil
	}
	return ignored, nil
}

// A failed or interrupted Start may have delivered the ticket to a process.
// Revoke it before exposing a retry, even if the task already ended.
func (tx *transaction) failLaunch(a *member, reason string) error {
	a.Starting, a.Busy = false, false
	a.Current, a.TurnDelivery, a.Block = "", "", ""
	if err := tx.markOffline(a); err != nil {
		return err
	}
	if j := tx.task(a.Active); j != nil {
		return tx.failTask(j, a, "blocked", reason)
	}
	return nil
}

func (tx *transaction) markOffline(a *member) error {
	a.cancelExit()
	a.Online = false
	if len(tx.Discussions) == 0 {
		tx.SessionCleanupAt = time.Now().UnixMilli()
	} else {
		tx.SessionCleanupAt = 0
	}
	if a.Block != "" && tx.Anchor == a.Block {
		tx.Anchor = ""
		for _, peer := range tx.Members {
			if peer.Online && peer.Block != "" {
				tx.Anchor = peer.Block
			}
		}
	}
	a.Session, a.Turn, a.TurnDelivery = "", "", ""
	a.ResumeSession, a.ResumeBlock = "", ""
	a.SessionClosed = false
	a.UnclaimedLaunch = false
	a.LaunchUncertain, a.PaneProofHash = false, ""
	a.TakenOver = false
	a.InputWait = nil
	a.TurnEndAfter = 0
	a.EndedTurns = nil
	a.PlanReads = nil
	tx.dirty = true
	return tx.revokeWorker(a)
}

func (tx *transaction) revokeWorker(a *member) error {
	_, err := tx.db.Exec("DELETE FROM identities WHERE actor=?", a.ID)
	return err
}

// Redelivery keeps the execution, worktree, Git base and dependency snapshot.
// Retire the old message so a late native stop cannot publish the wrong turn.
func (tx *transaction) redeliver(j *task) error {
	if allowed, err := tx.dispatchAllowed(); err != nil {
		return err
	} else if !allowed {
		return errors.New("team budget exhausted, check budget.status before retrying")
	}
	a := tx.member(j.Worker)
	if a == nil || a.Active != j.ID {
		return errors.New("inactive execution")
	}
	if err := tx.cancelUnread(j.Message); err != nil {
		return err
	}
	if err := tx.retireFailureNotices(j); err != nil {
		return err
	}
	if a.Current == j.Message {
		// An explicit retry resolves the ambiguous end of this delivery.
		if j.State == "awaiting_result" && a.TurnDelivery == a.Current && a.TurnEndAfter != 0 {
			a.settleUnconfirmedTurn()
		}
		a.Current = ""
	}
	m, err := tx.emit(message{From: j.Owner, To: a.ID, Task: j.ID, Execution: j.Execution, Kind: "task.assign", Text: j.Description})
	if err != nil {
		return err
	}
	j.recordAssignmentRef(m.ID)
	if !j.Hold {
		j.Reason = ""
	}
	j.Assessment = ""
	j.Message, j.State = m.ID, "assigned"
	if (j.Loop != nil || j.Round > 0) && a.manualInbox() && !a.TakenOver {
		a.ExitTask = j.ID
	}
	return nil
}

func (tx *transaction) cancelChildren(parent *task) error {
	for _, reviewID := range parent.reviewTaskIDs() {
		if review := tx.task(reviewID); review != nil && review.State != "done" && review.State != "cancelled" {
			if err := tx.cancelTask(review); err != nil {
				return err
			}
		}
	}
	for _, child := range tx.Tasks {
		if child.ParentTask == parent.ID && child.ParentRun == parent.Execution && child.State != "done" && child.State != "cancelled" {
			if err := tx.cancelTask(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// Both retry and supersession release the old blocked delivery. The normal
// grace period still protects a busy worker or a human takeover.
func (j *task) releaseBlockedSession(a *member) {
	if (j.Loop != nil || j.Round > 0 || j.BranchReview != "") && (j.State == "blocked" || j.State == "failed") &&
		a != nil && a.Online && a.manualInbox() && !a.TakenOver && a.Active == "" && a.Current == "" {
		a.ExitTask = j.ID
	}
}

func (tx *transaction) cancelTask(j *task) error {
	if j.State == "done" || j.State == "cancelled" || j.State == "integrating" || j.State == "pending_integration" && j.IntegrationBatch != "" {
		return errors.New("task is closed or integrating")
	}
	waitingReply := j.State == awaitingPeerReply
	if err := tx.withdrawQuestionWait(j); err != nil {
		return err
	}
	if err := tx.invalidateArtifacts(j); err != nil {
		return err
	}
	if err := tx.cancelChildren(j); err != nil {
		return err
	}
	if err := tx.retireIntegrationNotice(j); err != nil {
		return err
	}
	if err := tx.retireFailureNotices(j); err != nil {
		return err
	}
	if err := tx.retireResultNotices(j); err != nil {
		return err
	}
	if err := tx.updateQueuedNotice(j, j.Worker, "context.updated", "", "cancelled"); err != nil {
		return err
	}
	a := tx.member(j.Worker)
	j.releaseBlockedSession(a)
	if j.Loop != nil {
		j.Loop.Paused, j.Loop.OwnerPaused = false, false
	}
	if a.hasUnconfirmedLaunch(j) {
		j.State = "cancelled"
		return tx.releaseUnconfirmedLaunch(j, a)
	}
	assigned := j.State == "assigned"
	j.State = "cancelled"
	if a == nil || a.Active != j.ID {
		return nil
	}
	unclaimed := assigned && a.Starting && !a.Busy && !a.Held && a.Current == j.Message
	queued := false
	if assigned && a.Current != j.Message {
		var err error
		if queued, err = tx.queuedAssignment(a, j); err != nil {
			return err
		}
	}
	a.Active = ""
	if a.Current == j.Message {
		a.Current = ""
	}
	if j.Message != "" {
		if err := tx.cancelUnread(j.Message); err != nil {
			return err
		}
	}
	if waitingReply {
		a.ExitTask = j.ID
		if !a.Busy || a.TurnDelivery != j.Message {
			return nil
		}
	}
	if queued {
		// Nothing reached the worker. A stop request would target its next turn.
		return nil
	}
	if unclaimed {
		// No turn has received the assignment. Retire the pane when Start
		// supplies its ID without queuing a cancellation for a later turn.
		a.ExitTask = j.ID
		return nil
	}
	if a.Busy && a.TurnDelivery == j.Message && j.Message != "" {
		a.ExitTask = j.ID
	}
	_, err := tx.emit(message{From: j.Owner, To: a.ID, Task: j.ID, Execution: j.Execution, Kind: "task.cancel", Text: "Stop at the next safe boundary."})
	return err
}

func (tx *transaction) control(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p struct{ Task, Text, Commit string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(p.Task)
	if j == nil || j.Owner != tx.me.ID {
		return nil, errors.New("operation requires the delegating parent")
	}
	a := tx.member(j.Worker)
	switch method {
	case "cancel":
		if j.BranchReview != "" {
			return nil, errors.New("use review.close to stop a branch review")
		}
		if j.ReviewOf != "" {
			return nil, errors.New("cancel the implementation task to cancel its review")
		}
		if j.Discussion != "" {
			return nil, errors.New("use discuss.cancel or discuss.conclude to stop a discussion")
		}
		if j.inFrozenBatch() && tx.me.Parent != "" {
			return nil, errors.New("only the root can cancel a blocked integration")
		}
		if err := tx.cancelTask(j); err != nil {
			return nil, err
		}
		if j.IntegrationBatch != "" {
			if err := tx.resumeBatch(j.IntegrationBatch, true); err != nil {
				return nil, err
			}
		}
	case "retry":
		if err := tx.invalidateArtifacts(j); err != nil {
			return nil, err
		}
		j.releaseBlockedSession(a)
		if j.Loop != nil && j.Loop.Paused && j.State == "review" {
			return nil, errors.New("resume the paused review loop")
		}
		if j.State == "review" && len(j.reviewTaskIDs()) != 0 {
			if err := tx.retryGaps(j, a); err != nil {
				return nil, err
			}
			break
		}
		if j.State == "awaiting_children" && !tx.childrenReady(j) {
			return nil, errChildrenPending
		}
		if j.State == "awaiting_result" || j.State == "awaiting_plan" || j.State == "awaiting_children" {
			if a != nil && a.needsFreshLaunchForFollowUp() && j.State != "awaiting_children" &&
				(j.Discussion != "" || a.unconfirmedFirstNativeDelivery()) {
				// Workers that cannot auto-wake (manualInbox discussion turns
				// or an unconfirmed first native launch on Codex/Claude) hand
				// off retried work by cancelling the old delivery and recycling
				// the idle pane cleanly (honoring Held, TakenOver, and unread mail).
				if err := tx.cancelUnread(j.Message); err != nil {
					return nil, err
				}
				if err := tx.retireFailureNotices(j); err != nil {
					return nil, err
				}
				if err := tx.withdrawQuestionWait(j); err != nil {
					return nil, err
				}
				if a.Active == j.ID {
					a.Active = ""
				}
				if a.Current == j.Message {
					if j.State == "awaiting_result" && a.TurnDelivery == a.Current && a.TurnEndAfter != 0 {
						a.settleUnconfirmedTurn()
					}
					a.Current = ""
				}
				if a.Online && !a.TakenOver {
					a.ExitTask = j.ID
				}
				j.State = "waiting"
				j.Assessment = ""
				j.Reason = ""
				j.Worker = ""
				j.Message = ""
				j.Hold = false
				if !j.activeHandoff() {
					j.Snapshot = nil
				}
				if j.Discussion != "" {
					tx.onDiscussionTurnRetried(j)
				}
				if tx.capacityUsed() > 6 {
					return nil, errors.New("team limit is six workers")
				}
				break
			}
			if err := tx.redeliver(j); err != nil {
				return nil, err
			}
			if j.Discussion != "" {
				tx.onDiscussionTurnRetried(j)
			}
			if tx.capacityUsed() > 6 {
				return nil, errors.New("team limit is six workers")
			}
			break
		}
		if a.hasUnconfirmedLaunch(j) {
			if err := tx.releaseUnconfirmedLaunch(j, a); err != nil {
				return nil, err
			}
		} else if j.State != "blocked" && j.State != "failed" {
			return nil, errors.New("only blocked or failed tasks can be retried")
		}
		if err := tx.retireFailureNotices(j); err != nil {
			return nil, err
		}
		if a != nil && !a.Online && a.Session == "" {
			a.clearResume(true)
		}
		if a != nil && a.Online && a.needsFreshLaunchForFollowUp() && a.Active == "" && !a.TakenOver {
			// Hand off retried work on a worker that cannot auto-wake by
			// recycling its idle pane once the replacement assignment is queued
			// (retireIfIdle still honors Held, TakenOver, and unread mail).
			a.ExitTask = j.ID
		}
		j.State = "waiting"
		j.Assessment = ""
		j.Reason = ""
		j.Worker = ""
		j.Message = ""
		j.Hold = false
		if !j.activeHandoff() {
			j.Snapshot = nil
		}
		if j.Discussion != "" {
			tx.onDiscussionTurnRetried(j)
		}
		if tx.capacityUsed() > 6 {
			return nil, errors.New("team limit is six workers")
		}
	case "pause":
		if j.Loop != nil && (j.State == "review" || j.State == "running" || j.State == "assigned" || j.State == "preparing") {
			if verdict, _ := tx.settledReview(j); verdict != "" {
				return nil, errors.New("review already settled")
			}
			j.Loop.Paused, j.Loop.OwnerPaused = true, true
			break
		}
		if j.State != "waiting" {
			return nil, errors.New("only queued tasks can be paused")
		}
		j.State = "paused"
	case "resume":
		if j.Loop != nil && j.Loop.Paused && j.State != "paused" {
			if err := tx.resumeLoop(ctx, j); err != nil {
				return nil, err
			}
			break
		}
		if j.State != "paused" {
			return nil, errors.New("task is not paused")
		}
		j.State = "waiting"
	case "accept":
		if err := tx.reviewAcceptError(j); err != nil {
			return nil, err
		}
		if j.Loop != nil || len(j.ReviewTasks) > 1 {
			if err := tx.verifyCandidate(ctx, j); err != nil {
				return nil, err
			}
		}
		if err := tx.setResultNotice(j, "task.review", "cancelled"); err != nil {
			return nil, err
		}
		j.State = j.acceptedState()
		j.finishHandoff()
	case "refresh":
		if err := tx.updateQueuedNotice(j, j.Owner, "task.blocked", staleDependencyReason, "cancelled"); err != nil {
			return nil, err
		}
		if err := tx.updateQueuedNotice(j, j.Worker, "context.updated", "", "cancelled"); err != nil {
			return nil, err
		}
		if j.Hold && j.queuedHandoff() {
			if j.State == "preparing" {
				return nil, errors.New("wait for handoff preparation to finish before refreshing")
			}
			updated, err := tx.refreshedInputs(j)
			if err != nil {
				return nil, err
			}
			j.Snapshot = updated
			j.renewInputs()
			j.Hold, j.Reason = false, ""
			break
		}
		if j.Hold && (j.State == "done" || j.State == "review" || j.State == "integration_blocked" || j.State == "pending_integration") {
			if err := tx.requeueCandidate(j); err != nil {
				return nil, err
			}
			break
		}
		if !j.Hold || a == nil || a.Active != j.ID {
			return nil, errors.New("no active stale task")
		}
		updated, err := tx.refreshedInputs(j)
		if err != nil {
			return nil, err
		}
		dir, head, e := tx.host.Prepare(ctx, Launch{Root: tx.Root, Member: a.ID, Team: tx.ID, Mode: j.Mode}, commits(updated))
		if e != nil {
			return nil, e
		}
		base, e := tx.preparedBase(ctx, j, a, dir, head, commits(updated))
		if e != nil {
			return nil, e
		}
		j.Base = base
		snapshot, e := json.Marshal(updated)
		if e != nil {
			return nil, e
		}
		if _, e = tx.db.Exec("UPDATE runs SET snapshot=?,base=? WHERE id=? AND team=?", snapshot, base, j.Execution, tx.ID); e != nil {
			return nil, e
		}
		j.Snapshot = updated
		j.renewInputs()
		j.Assessment = ""
		j.Hold = false
		j.Reason = ""
		if j.State == "stale" || j.State == awaitingPeerReply {
			if err := tx.withdrawQuestionWait(j); err != nil {
				return nil, err
			}
			if e := tx.redeliver(j); e != nil {
				return nil, e
			}
			break
		}
		if j.State == "assigned" {
			// An unoffered assignment loads the new snapshot on receipt.
			// A separate note would keep an idle manual inbox open forever.
			queued, err := tx.queuedAssignment(a, j)
			if err != nil {
				return nil, err
			}
			if queued {
				break
			}
		}
		if _, e = tx.emit(message{From: tx.me.ID, To: a.ID, Task: j.ID, Kind: "message.send", Text: "Review the updated task context before delivery."}); e != nil {
			return nil, e
		}
	case "integrate":
		if p.Text != "" {
			return nil, errors.New("use publish to revise result text")
		}
		if err := tx.retryIntegration(ctx, j, p.Commit); err != nil {
			return nil, err
		}
	case "publish":
		if j.BranchReview != "" {
			return nil, errors.New("branch review reports are immutable")
		}
		if j.Discussion != "" {
			return nil, errors.New("discussion turns are immutable; use discuss.continue with guidance instead")
		}
		if j.ReviewOf != "" || j.ReviewerQueue != "" {
			return nil, errors.New("coverage evidence is pinned to its reviewed result")
		}
		if j.State != "done" && j.State != "review" {
			return nil, errors.New("only completed work can be revised")
		}
		if p.Commit == "" {
			p.Commit = j.Result.Commit
		}
		if p.Commit != j.Result.Commit {
			if j.State != "done" || j.Mode != "write" || j.Hold || tx.me.Parent != "" {
				return nil, errors.New("only the root can revise an integrated write commit")
			}
			if err := tx.host.Contains(ctx, tx.Root, j.TargetBranch, j.TargetBase, p.Commit); err != nil {
				return nil, err
			}
			j.AppliedCommit = p.Commit
		}
		if err := tx.retireResultNotices(j); err != nil {
			return nil, err
		}
		if err := tx.publish(j, p.Text, p.Commit, report{}); err != nil {
			return nil, err
		}
		if j.State == "review" {
			if err := tx.resultNotice(j); err != nil {
				return nil, err
			}
		}
	}
	tx.dirty = true
	return object{"task": j.ID, "state": j.State, "ref": j.Result.Ref}, nil
}

// Retire notices and superseded review work together. Unintegrated candidates
// stay on the same checkout so the next review still covers the full diff.
func (tx *transaction) requeueCandidate(j *task) error {
	j.finishHandoff()
	if j.activeHandoff() && j.Hold {
		updated, err := tx.refreshedInputs(j)
		if err != nil {
			return err
		}
		j.Snapshot = updated
	}
	if err := tx.retireResultNotices(j); err != nil {
		return err
	}
	if err := tx.cancelChildren(j); err != nil {
		return err
	}
	if err := tx.retireIntegrationNotice(j); err != nil {
		return err
	}
	j.IntegrationHead, j.IntegrationBatch, j.AppliedCommit = "", "", ""
	var feedback string
	if j.Loop != nil {
		j.renewInputs()
		if j.State == "done" {
			j.Loop.Writer = ""
			j.Loop.Dependencies = nil
		} else {
			// The review may not have finished. In that case give the writer
			// its own superseded report as context for the new inputs.
			feedback = j.Loop.latest().Report
			if feedback == "" {
				feedback = j.Result.Ref
			}
		}
	}
	j.resetCandidate(feedback)
	j.Conflict = nil
	j.State = "waiting"
	j.Hold = false
	j.Reason = ""
	j.Worker = ""
	j.Message = ""
	if !j.activeHandoff() {
		j.Snapshot = nil
	}
	return nil
}
