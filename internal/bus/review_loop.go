package bus

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

// Keep client-supplied options separate from durable broker state.
type reviewPolicy struct {
	Mode      string `json:"mode"`
	MaxRounds *int   `json:"max_rounds,omitempty"`
}

type reviewLoop struct {
	Policy       reviewPolicy
	WindowStart  int
	Paused       bool
	OwnerPaused  bool
	Writer       string
	Dependencies []string
	History      []board.ReviewRound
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

// Pin the first prepared checkout through redelivery, including an interrupted
// first submission. A clean, signed amendment can be submitted for fresh review
// but can never inherit a previous verdict.
func (j *task) pinnedWriter() string {
	if j.Loop == nil || j.State == "cancelled" || j.State == "done" || j.State == "pending_integration" {
		return ""
	}
	return j.Loop.Writer
}

func (tx *transaction) preparedBase(ctx context.Context, j *task, a *member, dir, head string, deps []string) (string, error) {
	if saved := tx.transferGit(j); saved != nil {
		if head != saved.Commit {
			commit, err := tx.host.Verify(ctx, dir, j.Mode, saved.Base)
			if err != nil || commit != head {
				return "", errors.New("handoff checkout no longer matches the checkpoint or a signed amendment on its base")
			}
		}
		if j.Loop != nil {
			j.Loop.Writer, j.Loop.Dependencies = a.ID, deps
		}
		return saved.Base, nil
	}
	if j.Loop == nil {
		return head, nil
	}
	l := j.Loop
	base := head
	if writer := j.pinnedWriter(); writer != "" {
		if writer != a.ID || a.Dir != dir {
			return "", errors.New("review checkout changed worker or directory")
		}
		base = j.Base
		// Prepare has already checked the new prerequisites against HEAD.
		// A prerequisite change alone permits moving to the recorded branch's
		// current tip, with exactly one replacement candidate above it.
		if !slices.Equal(l.Dependencies, deps) {
			branch, tip, err := tx.host.Target(ctx, tx.Root)
			if err != nil {
				return "", err
			}
			if branch != j.TargetBranch {
				return "", errors.New("review target branch changed")
			}
			base = tip
		}
		if head != base || j.correction() != nil {
			commit, err := tx.host.Verify(ctx, dir, j.Mode, base)
			if err != nil {
				return "", err
			}
			if commit != head {
				return "", errors.New("review checkout changed during preparation")
			}
		}
	}
	l.Writer, l.Dependencies = a.ID, deps
	return base, nil
}

// A new input invalidates the automatic stopping window, never the owner's pause.
func (j *task) renewInputs() {
	j.InputRevision++
	if l := j.Loop; l != nil {
		l.Paused = l.OwnerPaused
		l.WindowStart = len(l.History)
	}
}

func (j *task) resetCandidate(feedback string) {
	j.Feedback = feedback
	j.Result, j.AckedRef, j.ReadEvidence = version{}, "", nil
	j.Assessment, j.ReviewTask = "", ""
	j.ReviewTasks, j.PanelFeedback = nil, nil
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
	l.Paused, l.OwnerPaused = false, false
	if j.State != "review" {
		return nil
	}
	verdict, _ := tx.settledReview(j)
	if len(j.reviewTaskIDs()) > 0 && verdict == "" {
		return nil
	}
	if err := tx.verifyCandidate(ctx, j); err != nil {
		return err
	}
	if err := tx.setResultNotice(j, "task.review", "cancelled"); err != nil {
		return err
	}
	j.Reason = ""
	if len(j.reviewTaskIDs()) == 0 {
		tx.queueReview(j)
		return nil
	}
	if verdict == "pass" {
		return tx.releaseReviewed(j)
	}
	if l.exhausted() {
		l.WindowStart = len(l.History)
	}
	return tx.retryGaps(j, tx.member(j.Worker))
}

// Round history is append-only except for the current round's review and verdict.
func (l *reviewLoop) changedFrom(old *reviewLoop) bool {
	return old == nil || l.Paused != old.Paused || len(l.History) != len(old.History) ||
		len(l.History) > 0 && *l.latest() != *old.latest()
}
