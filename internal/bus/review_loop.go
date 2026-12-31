package bus

import (
	"context"
	"errors"
	"maps"

	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

// Keep client-supplied options separate from durable broker state.
type reviewPolicy struct {
	Mode      string `json:"mode"`
	MaxRounds *int   `json:"max_rounds,omitempty"`
}

type reviewLoop struct {
	Policy      reviewPolicy
	WindowStart int
	Paused      bool
	History     []board.ReviewRound
}

func (j *task) reviewRound() int {
	if j.Loop == nil {
		return j.Round
	}
	n := len(j.Loop.History)
	if j.Result.Ref == "" {
		n++
	}
	return n
}

func (l *reviewLoop) latest() *board.ReviewRound {
	return &l.History[len(l.History)-1]
}

// A correction belongs to the original checkout even across manual-inbox
// retirement, a failed launch or a retry on a multi-worker queue.
func (j *task) correction() *board.ReviewRound {
	if j.Loop == nil || j.Feedback == "" || j.Result.Ref != "" {
		return nil
	}
	return j.Loop.latest()
}

// Preparation returns the checkout tip. A correction amends that tip, so the
// base stays at its original parent on both relaunch and dependency refresh.
func (j *task) preparedBase(a *member, dir, head string) (string, error) {
	prev := j.correction()
	if prev == nil {
		return head, nil
	}
	if a.ID != prev.Writer || head != prev.Commit || dir != a.Dir || j.Base != prev.Base {
		return "", errors.New("reviewed checkout changed before correction")
	}
	return prev.Base, nil
}

func (j *task) resetCandidate(feedback string) {
	j.Feedback = feedback
	j.Result, j.AckedRef, j.ReadEvidence = version{}, "", nil
	j.Assessment, j.ReviewTask = "", ""
}

func (tx *transaction) submitCandidate(ctx context.Context, j *task) error {
	if l := j.Loop; l != nil {
		tree, err := workspace.CommitTree(ctx, tx.member(j.Worker).Dir, j.Result.Commit)
		if err != nil {
			return err
		}
		candidate := board.ReviewRound{
			Writer: j.Worker, Plan: j.PlanRef, InputRevision: j.InputRevision,
			Base: j.Base, Commit: j.Result.Commit, Tree: tree, Result: j.Result.Ref,
		}
		reason := tx.progressStop(l, candidate)
		l.History = append(l.History, candidate)
		j.State = "review"
		if reason != "" {
			return tx.pauseLoop(j, reason)
		}
	}
	tx.queueReview(j)
	return nil
}

func sameCandidateContent(a, b board.ReviewRound) bool {
	return a.Plan == b.Plan && a.InputRevision == b.InputRevision && a.Base == b.Base && a.Tree == b.Tree
}

// Permit one evidence-only correction for the immediate predecessor. Changing
// the message or sign-off alone never counts as progress.
func (tx *transaction) progressStop(l *reviewLoop, next board.ReviewRound) string {
	if l.Paused {
		return "Paused by owner before review"
	}
	for i, old := range l.History {
		if !sameCandidateContent(old, next) {
			continue
		}
		if i != len(l.History)-1 {
			return "Candidate returned to a previous tree"
		}
		if maps.Equal(tx.Documents[old.Result].Evidence, tx.Documents[next.Result].Evidence) {
			return "No change to code or check evidence"
		}
	}
	return ""
}

func (l *reviewLoop) exhausted() bool {
	limit := l.Policy.MaxRounds
	return limit != nil && len(l.History)-l.WindowStart >= *limit
}

func (l *reviewLoop) gapsStop() string {
	n := len(l.History)
	if l.exhausted() {
		return "Review round budget exhausted"
	}
	if n > 1 {
		if sameCandidateContent(l.History[n-2], l.History[n-1]) {
			return "Evidence-only review still found gaps"
		}
	}
	return ""
}

func (tx *transaction) pauseLoop(j *task, reason string) error {
	j.Loop.Paused = true
	j.Reason = reason + ". Inspect review_history and resume the write when ready."
	return tx.resultNotice(j)
}

// Pause only at handoffs. Never interrupt an active worker or discard its report.
func (tx *transaction) resumeLoop(ctx context.Context, j *task) error {
	l := j.Loop
	if !l.Paused || j.Hold {
		return errors.New("review loop is not resumable")
	}
	l.Paused = false
	if j.State != "review" {
		return nil
	}
	rev := tx.task(j.ReviewTask)
	if rev != nil && rev.State != "done" {
		return nil
	}
	if err := tx.verifyCandidate(ctx, j); err != nil {
		return err
	}
	if err := tx.setResultNotice(j, "task.review", "cancelled"); err != nil {
		return err
	}
	j.Reason = ""
	if rev == nil {
		tx.queueReview(j)
		return nil
	}
	if rev.Verdict == "pass" {
		return tx.releaseReviewed(j)
	}
	if l.exhausted() {
		l.WindowStart = len(l.History)
	}
	return tx.retryGaps(j, tx.member(j.Worker))
}
