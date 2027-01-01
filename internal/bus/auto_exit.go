package bus

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/origin"
)

type workerClose struct {
	Session, Block string
	Member         string `json:",omitempty"`
	RetryAfter     int64
	CleanupOnly    bool `json:",omitempty"`
}

type cleanupDelay struct {
	until    time.Time
	retained bool
	recheck  string
}

func (a *member) cancelExit() {
	a.ExitTask, a.ExitAfter, a.ExitInboxSeq = "", 0, 0
}

func (a *member) manualInbox() bool {
	switch a.Provider {
	case "agy", "antigravity", "claude":
		return true
	}
	return false
}

// supportsResume reports whether an offline worker pane can resume the same
// upstream conversation/session ID on its next launch.
func (a *member) supportsResume() bool {
	switch a.Provider {
	case "agy", "antigravity", "claude":
		return true
	}
	return false
}

func validMemberResumeSession(provider, session string) bool {
	if session == "" || len(session) > 128 || strings.HasPrefix(session, "-") {
		return false
	}
	switch provider {
	case "claude":
		return origin.IsNativeID(session)
	case "agy", "antigravity":
		for _, r := range session {
			if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '-' || r == '_') {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (a *member) clearResume(clearReads bool) {
	a.ResumeSession = ""
	a.ResumeBlock = ""
	if clearReads {
		a.PlanReads = nil
	}
}

func (a *member) eligibleResumeSession() string {
	if a == nil || a.Online || a.SessionClosed || a.ResumeSession == "" || a.ResumeBlock != "" {
		return ""
	}
	if !a.supportsResume() || !validMemberResumeSession(a.Provider, a.ResumeSession) {
		return ""
	}
	return a.ResumeSession
}

func (tx *transaction) canPreserveResume(a *member) bool {
	return a != nil && a.supportsResume() && !a.TakenOver && !a.SessionClosed && validMemberResumeSession(a.Provider, a.Session)
}

// needsFreshLaunchForFollowUp reports whether an online worker cannot be woken
// automatically for another delivery and must hand off queued work by recycling
// its idle pane (while still honoring Held, TakenOver, and unread mail).
func (a *member) needsFreshLaunchForFollowUp() bool {
	return a.manualInbox() || (a.Provider == "codex" && a.Session == "")
}

// unconfirmedFirstNativeDelivery reports whether a native-hook worker
// (codex or claude) was freshly launched and has never bound a session,
// never confirmed a turn, and never accepted any assignment via receive or a
// matching start hook. Positive tracking ensures pre-upgrade panes default false.
func (a *member) unconfirmedFirstNativeDelivery() bool {
	return a != nil && a.nativeHooks() && a.UnclaimedLaunch && a.Session == "" && a.TurnDelivery == ""
}

// A manual inbox will never drain itself after the worker's last turn.
// Only the owner's still-queued questions from this assignment can expire,
// and only after the owner explicitly acknowledges the submitted result.
func (tx *transaction) exitQuestions(a *member, j *task) ([]string, error) {
	if !a.manualInbox() {
		return nil, nil
	}
	if j.State != "done" || j.Result.Ref == "" || j.AckedRef != j.Result.Ref || j.Worker != a.ID {
		return nil, nil
	}
	through := a.ExitInboxSeq
	if j.Mode == "read" {
		// Read results are announced in the submission transaction. The
		// first notice still marks that boundary after the owner revises it.
		if err := tx.db.QueryRow(`SELECT coalesce(min(seq)-1,0) FROM messages
			WHERE team=? AND task=? AND execution=? AND kind='task.result'`,
			tx.ID, j.ID, j.Execution).Scan(&through); err != nil {
			return nil, err
		}
	}
	rows, err := tx.db.Query(`SELECT m.id FROM deliveries d JOIN messages m USING(seq)
		WHERE d.actor=? AND d.state='queued' AND m.team=? AND m.sender=? AND m.task=? AND m.kind='message.question'
		AND m.seq>(SELECT seq FROM messages WHERE id=?) AND m.seq<=?`,
		a.ID, tx.ID, j.Owner, j.ID, j.Message, through)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Give the final hook time to return and the scheduler a chance to reuse
// the session. Recheck ownership and the inbox before revoking the token.
func (tx *transaction) retireIfIdle(b *Broker, a *member) error {
	if a.ExitTask == "" {
		return nil
	}
	j := tx.task(a.ExitTask)
	if j == nil || a.Parent == "" || !a.Online ||
		a.Busy || a.Held || a.TakenOver || a.Starting || a.Current != "" ||
		a.Block == "" || a.Block == tx.OriginBlock || tx.RexSession == "" {
		return nil
	}
	// Keep a push-capable reviewer in context while the writer addresses gaps.
	// Manual inboxes instead consume the persisted feedback on a fresh launch.
	if j.Round > 0 && j.Verdict == "gaps" && !a.manualInbox() {
		if target := tx.task(j.ReviewOf); target != nil && target.correction() != nil && target.Feedback == j.Result.Ref && !target.finished() {
			return nil
		}
	}
	// After refresh the same task can be on hold on a different worker.
	if j.Worker == a.ID && j.Hold {
		return nil
	}
	// Keep discussion participants online while the discussion remains open
	// (running, blocked, awaiting_reply, converged, or max_rounds). Push-capable
	// providers stay in-pane across rounds and follow-ups; manualInbox providers
	// stay open while idle and only recycle with --resume when a successor turn
	// is actually assigned (a.Active != ""). Workers retire cleanly once
	// discuss.conclude or discuss.cancel closes the discussion.
	if (a.Active == "" || !a.needsFreshLaunchForFollowUp()) && tx.memberInOpenDiscussion(a.ID) {
		return nil
	}
	if j.BranchReview != "" && !a.needsFreshLaunchForFollowUp() {
		review := tx.branchReview(j.BranchReview)
		if review != nil && !review.Closed && branchReviewState(tx.team, review.current()) != "pass" {
			return nil
		}
	}
	// Only recycle unfinished work for a handoff, never for idle cleanup.
	if j.State != "done" && j.State != "cancelled" {
		pendingWrite := j.State == "pending_integration" && !j.inFrozenBatch()
		readReview := j.Mode == "read" && j.State == "review"
		// Refresh detaches the previous result from this worker. The task
		// can even be its own successor, with a new assignment below.
		requeued := j.Worker != a.ID || j.ID == a.Active
		if a.Active == "" || !(pendingWrite || readReview || requeued) {
			return nil
		}
	}
	// Only a cancellation of this process's unclaimed launch (or a queued
	// handoff on a native pane whose first delivery was never confirmed) can
	// skip turn confirmation. Successor handoffs still wait for the 3-second
	// grace window below and honor Held, TakenOver, and unread mail.
	cancelledLaunch := j.State == "cancelled" && j.Worker == a.ID &&
		j.Message != "" && j.Message == a.FirstDelivery && a.TurnDelivery == "" && a.UnclaimedLaunch
	unclaimedNativeHandoff := a.unconfirmedFirstNativeDelivery() && a.Active != ""
	closedDiscussionIdle := j.Discussion != "" && a.SessionClosed && !tx.memberInOpenDiscussion(a.ID) && a.Active == ""
	if a.nativeHooks() && a.Turn == "" && !cancelledLaunch && !unclaimedNativeHandoff && !closedDiscussionIdle {
		if j.State == "cancelled" {
			if !a.firstClaudeDelivery() {
				return nil
			}
		} else if a.TurnDelivery == "" || a.isFollowUp(a.TurnDelivery) {
			return nil
		}
	}
	for _, child := range tx.Tasks {
		// Provisional children wait for this very execution to pass review.
		// Only its own unclaimed redelivery can carry them across a restart.
		if a.Active == j.ID && j.Loop != nil && child.ParentTask == j.ID && child.ParentRun == j.Execution && child.State == "pending_integration" && !child.Hold {
			continue
		}
		if child.Owner == a.ID && !child.finished() {
			return nil
		}
	}
	// A worker that cannot auto-wake cannot start another turn on its own.
	// Allow the user to claim the successor in place before recycling the pane.
	var successor *task
	if a.Active != "" {
		successor = tx.task(a.Active)
		if !a.needsFreshLaunchForFollowUp() || successor == nil || successor.Worker != a.ID ||
			successor.State != "assigned" || successor.Hold {
			return nil
		}
		if queued, err := tx.queuedAssignment(a, successor); err != nil || !queued {
			return err
		}
	}
	var unread int
	if err := tx.db.QueryRow(`SELECT count(*) FROM deliveries
		WHERE actor=? AND state IN (`+unreadStates+`)`, a.ID).Scan(&unread); err != nil {
		return err
	}
	var questions []string
	if successor != nil {
		unread--
		// A task continuation carries its exact reply in the new assignment.
		// Keep the original reply in the inbox for ordinary reads.
		reply, err := tx.unreadContinuationReply(successor)
		if err != nil {
			return err
		}
		if reply {
			unread--
		}
	}
	if unread > 0 {
		var err error
		questions, err = tx.exitQuestions(a, j)
		if err != nil || len(questions) != unread {
			return err
		}
	}
	if (successor != nil || !cancelledLaunch) && a.ExitAfter == 0 {
		a.ExitAfter = time.Now().Add(3 * time.Second).UnixMilli()
		tx.dirty = true
	}
	if delay := time.Until(time.UnixMilli(a.ExitAfter)); delay > 0 {
		b.scheduleWake("exit:"+a.ID, delay)
		return nil
	}
	for _, id := range questions {
		if err := tx.setState(id, "cancelled"); err != nil {
			return err
		}
	}
	if successor != nil {
		// Revalidate the checkout and dependency snapshot on fresh launch.
		// Revocation and withdrawal commit together, fencing late receipts.
		if err := tx.setState(successor.Message, "cancelled"); err != nil {
			return err
		}
		successor.State, successor.Message = "waiting", ""
		if successor.retainedReplyWorker() == "" {
			successor.Worker = ""
			if !successor.activeHandoff() {
				successor.Snapshot = nil
			}
		}
		a.Active = ""
	}
	// Persist the exact pane with the offline transition. A later assignment
	// can safely start a new process even if Rex is temporarily unavailable.
	// Bind any resume candidate to the retiring pane until closeRetired confirms
	// the old process has actually exited (never resume while the old pane may
	// still be running or moved).
	var resumeSession, resumeBlock string
	var resumeReads map[string]planRead
	if tx.canPreserveResume(a) {
		resumeSession = a.Session
		resumeBlock = a.Block
		resumeReads = a.PlanReads
	}
	if err := tx.markOffline(a); err != nil {
		return err
	}
	if resumeSession != "" {
		a.ResumeSession = resumeSession
		a.ResumeBlock = resumeBlock
		a.PlanReads = resumeReads
	}
	if tx.PendingCloses == nil {
		tx.PendingCloses = make(map[string]workerClose)
	}
	tx.PendingCloses[a.Block] = workerClose{Session: tx.RexSession, Block: a.Block, Member: a.ID}
	return nil
}

// Called under the scheduler's tick lock, so a new worker cannot start
// between the last-worker check and the Rex session inspection.
func (b *Broker) sessionToClean(t *team) (string, []string) {
	if len(t.Discussions) > 0 {
		delete(b.cleanupRetry, t.ID)
		return "", nil
	}
	if t.SessionCleanupAt == 0 || t.RexSession == "" || len(t.PendingCloses) != 0 {
		delete(b.cleanupRetry, t.ID)
		return "", nil
	}
	if time.Now().Before(b.cleanupRetry[t.ID].until) {
		return "", nil
	}
	var workers []string
	for _, m := range t.Members {
		if m.Parent == "" {
			continue
		}
		if m.Online || m.Starting {
			delete(b.cleanupRetry, t.ID)
			return "", nil
		}
		if m.Block != "" {
			workers = append(workers, m.Block)
		}
	}
	return t.RexSession, workers
}

func (b *Broker) cleanupSession(ctx context.Context, team, session string, workers []string) error {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	recheck := b.cleanupRetry[team].recheck == session
	var gone bool
	var err error
	if recheck {
		gone, err = b.host.DestroyEmptySession(bounded, session)
	} else {
		gone, err = b.host.CleanupSession(bounded, session, team, workers)
	}
	cancel()
	if b.cleanupRetry == nil {
		b.cleanupRetry = make(map[string]cleanupDelay)
	}
	// The desktop client closes the selected session when its last tab
	// exits. Give it the first chance without blocking other teams.
	if err == nil && !recheck && !gone {
		b.cleanupRetry[team] = cleanupDelay{until: time.Now().Add(time.Second), recheck: session}
		b.scheduleWake("cleanup:"+team, time.Second)
		return nil
	}
	if err != nil {
		retained := errors.Is(err, rex.ErrWorkerRunning)
		if !retained {
			log.Printf("clean up team session %s: %v", session, err)
		}
		// Leave the persisted cleanup marker for a later daemon. Retry on
		// the regular liveness tick without extending the idle deadline.
		b.cleanupRetry[team] = cleanupDelay{until: time.Now().Add(15 * time.Second), retained: retained}
		return nil
	}
	delete(b.cleanupRetry, team)
	return b.update(ctx, team, func(tx *transaction) error {
		tx.SessionCleanupAt = 0
		if gone {
			tx.RexSession, tx.Anchor = "", ""
		}
		tx.dirty = true
		return nil
	})
}

func (b *Broker) flushPendingCloses(ctx context.Context, team string) error {
	var closing []workerClose
	err := b.update(ctx, team, func(tx *transaction) error {
		now := time.Now().Unix()
		for _, pane := range tx.PendingCloses {
			if pane.RetryAfter <= now {
				closing = append(closing, pane)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, pane := range closing {
		if err := b.closeRetired(ctx, team, pane); err != nil {
			return err
		}
	}
	return nil
}

func (b *Broker) closeRetired(ctx context.Context, team string, pane workerClose) error {
	// Write-ahead single-use close claim: persist CleanupOnly=true BEFORE
	// invoking Rex so even if CloseWorker and the post-close DB update both
	// fail (e.g. context cancellation or transient SQLite write error), a
	// subsequent Tick in the same broker can NEVER re-enable ResumeSession.
	var exists, canRelease bool
	if err := b.update(ctx, team, func(tx *transaction) error {
		current, ok := tx.PendingCloses[pane.Block]
		if !ok {
			return nil
		}
		exists = true
		canRelease = !current.CleanupOnly
		if !current.CleanupOnly {
			current.CleanupOnly = true
			tx.PendingCloses[pane.Block] = current
			tx.dirty = true
		}
		pane = current
		return nil
	}); err != nil {
		return err
	}
	if !exists {
		return nil
	}

	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := b.host.CloseWorker(bounded, pane.Session, pane.Block)
	cancel()
	return b.update(ctx, team, func(tx *transaction) error {
		releaseResume := func(confirmed bool) {
			for _, m := range tx.Members {
				if m.ResumeBlock != pane.Block {
					continue
				}
				if confirmed {
					m.ResumeBlock = ""
				} else {
					m.clearResume(true)
				}
			}
		}
		if errors.Is(err, rex.ErrWorkerMoved) {
			// The pane no longer belongs to this session. Never chase it and
			// never resume its session from another process.
			delete(tx.PendingCloses, pane.Block)
			releaseResume(false)
		} else if err != nil {
			log.Printf("close completed worker %s: %v", pane.Block, err)
			// The worker identity was already revoked before the first close, so
			// any later human input in that pane is unobservable. Atomically
			// revoke the resume candidate and read ledger now; keep PendingCloses
			// solely for eventual pane cleanup.
			releaseResume(false)
			// Retry on the regular liveness probe, without spinning on notifications.
			pane.CleanupOnly = true
			pane.RetryAfter = time.Now().Add(15 * time.Second).Unix()
			tx.PendingCloses[pane.Block] = pane
		} else {
			delete(tx.PendingCloses, pane.Block)
			releaseResume(canRelease)
		}
		tx.dirty = true
		return nil
	})
}
