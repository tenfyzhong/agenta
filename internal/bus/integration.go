package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

var errChildrenPending = errors.New("wait for child writes and accept reviewed results before completing")

func (t *team) childrenReady(parent *task) bool {
	for _, child := range t.Tasks {
		if child.ParentTask != parent.ID || child.ParentRun != parent.Execution || child.State == "cancelled" {
			continue
		}
		if child.Hold || child.State != "pending_integration" && child.State != "done" {
			return false
		}
	}
	return true
}

// Keep the verified result immutable. Descendants and ancestry checks use
// the equivalent commit on the root branch after a rebase.
func (j *task) effectiveCommit() string {
	if j.AppliedCommit != "" {
		return j.AppliedCommit
	}
	return j.Result.Commit
}

func (j *task) inFrozenBatch() bool {
	return j.State == "integrating" || j.State == "integration_blocked" ||
		j.State == "pending_integration" && j.IntegrationBatch != ""
}

func (j *task) acceptedState() string {
	if j.Mode == "write" {
		return "pending_integration"
	}
	return "done"
}

func (tx *transaction) resultNotice(j *task) error {
	kind := "task.result"
	if j.Mode == "write" && j.State == "review" {
		kind = "task.review"
	}
	_, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: kind, Text: j.Result.Ref})
	return err
}

// An accepted nested result is provisional until its exact parent execution
// is accepted too. Never pull a cancelled or superseded run into the root.
func (t *team) readyForIntegration(j *task) bool {
	if j.State != "pending_integration" || j.Hold || !t.childrenReady(j) {
		return false
	}
	if j.ParentTask == "" {
		owner := t.member(j.Owner)
		return owner != nil && owner.Parent == ""
	}
	parent := t.task(j.ParentTask)
	return parent != nil && parent.Worker == j.Owner && parent.Execution == j.ParentRun &&
		parent.TargetBranch == j.TargetBranch && parent.TargetBase == j.TargetBase &&
		parent.State == "pending_integration" && !parent.Hold && t.childrenReady(parent)
}

type integration struct {
	gate                   *verificationGate
	id, root, branch, base string
	commits                []string
}

// Drain a wave only after active workers have finished. In particular,
// advancing the root HEAD would invalidate an in-flight read baseline.
func (tx *transaction) reserveIntegration() integration {
	var group integration
	// Recover or continue an existing batch before admitting new writes.
	// A paused rebase must keep its target tip and its exact commit list.
	var reserved string
	for _, j := range tx.Tasks {
		switch j.State {
		case "running", "preparing", "assigned", awaitingPeerReply, "awaiting_result", "awaiting_plan", "awaiting_children", "stale", "integrating":
			return integration{}
		case "integration_blocked":
			if j.Conflict != nil {
				return integration{}
			}
		case "pending_integration":
			if reserved == "" && j.IntegrationBatch != "" {
				reserved = j.IntegrationBatch
			}
		}
	}
	var tasks []*task
	for _, j := range tx.Tasks {
		if j.IntegrationBatch != reserved || !tx.readyForIntegration(j) {
			continue
		}
		if group.id == "" {
			group = integration{id: reserved, root: tx.Root, branch: j.TargetBranch, base: j.TargetBase}
			if group.id == "" {
				group.id = id("i")
			}
		}
		if j.TargetBranch == group.branch && j.TargetBase == group.base {
			tasks = append(tasks, j)
			group.commits = append(group.commits, j.Result.Commit)
		}
	}
	for _, j := range tasks {
		if j.Gate != nil {
			group.gate = j.Gate
		}
	}
	if reserved == "" && (group.gate != nil || tx.VerifyIntegration) {
		group.gate = &verificationGate{}
	}
	for _, j := range tasks {
		j.Gate = group.gate
		j.State, j.IntegrationBatch = "integrating", group.id
		tx.dirty = true
	}
	return group
}

func (g integration) validate(result workspace.Integration) error {
	if result.Head == "" || result.Conflict != nil {
		return errors.New("incomplete rebase result")
	}
	for _, commit := range g.commits {
		if result.Applied[commit] == "" {
			return fmt.Errorf("missing rebased commit for %s", commit)
		}
	}
	return nil
}

func (tx *transaction) blockIntegration(j *task, conflict *workspace.Conflict, cause error) error {
	j.State, j.Reason = "integration_blocked", short(cause.Error(), 640)
	// A target guard can fail before Git even inspects the paused checkout.
	if conflict != nil {
		j.Conflict = conflict
	}
	if j.ParentTask != "" {
		return nil
	}
	kind := "task.integration_blocked"
	instruction := "Correct the reported issue and call integrate with this task ID."
	if errors.Is(cause, workspace.ErrVerificationRequired) {
		instruction = "Test verification_gate.head in verification_gate.dir. Report the exact batch, head, verdict and evidence via integration.verify."
	}
	if conflict != nil {
		kind = "task.rebase_conflict"
		instruction = "Resolve this batch in conflict.dir. Inspect base, ours (rebased root) and theirs (worker). Preserve both intents, test and stage only conflict.files. Do not commit or run rebase. Call integrate once with this task ID, then receive until all tasks finish."
	}
	_, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: kind, Text: instruction + " " + j.Reason})
	return err
}

// Git and SQLite cannot commit together. Keep the frozen batch durable
// while Git runs outside the database transaction. On restart the same
// verified commits can be safely checked again against the pinned branch.
func (b *Broker) integrateReady(ctx context.Context, key string) error {
	for {
		var group integration
		if err := b.update(ctx, key, func(tx *transaction) error {
			group = tx.reserveIntegration()
			return nil
		}); err != nil || group.id == "" {
			return err
		}
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		result, rebaseErr := group.integrate(bounded, b.host)
		cancel()
		if rebaseErr == nil {
			rebaseErr = group.validate(result)
		}
		if err := b.update(ctx, key, func(tx *transaction) error {
			for _, j := range tx.Tasks {
				if j.IntegrationBatch != group.id || j.State != "integrating" {
					continue
				}
				tx.dirty = true
				if rebaseErr != nil {
					if result.Verification != nil {
						j.Conflict = nil
						if j.Gate == nil || j.Gate.Verification != *result.Verification {
							j.Gate = &verificationGate{Verification: *result.Verification}
						}
					} else if j.Gate != nil {
						j.Gate = &verificationGate{}
					}
					if err := tx.blockIntegration(j, result.Conflict, rebaseErr); err != nil {
						return err
					}
					continue
				}
				j.State, j.Reason, j.IntegrationHead = "done", "", result.Head
				j.finishHandoff()
				j.Conflict, j.AppliedCommit = nil, result.Applied[j.Result.Commit]
				if a := tx.member(j.Worker); a != nil && a.SyncFrom == j.Result.Commit {
					a.SyncBranch, a.SyncTo = j.TargetBranch, j.AppliedCommit
				}
				if j.ParentTask == "" {
					if err := tx.resultNotice(j); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
}

// Filtered receives can leave an unread notice on another task in the
// same batch. Never direct the root back to an obsolete conflict checkout.
func (tx *transaction) retireIntegrationNotice(j *task) error {
	if j.State != "integration_blocked" || j.ParentTask != "" {
		return nil
	}
	_, err := tx.db.Exec(`UPDATE deliveries SET state='cancelled',changed=unixepoch()
		WHERE state='queued' AND seq IN (SELECT seq FROM messages
		WHERE team=? AND task=? AND execution=? AND kind IN ('task.integration_blocked','task.rebase_conflict'))`, tx.ID, j.ID, j.Execution)
	return err
}

// A retry resumes the saved commit list. Cancellation changes that list, so
// keep the old checkout on the cancelled task and rebase survivors afresh.
func (tx *transaction) resumeBatch(batch string, changed bool) error {
	for _, j := range tx.Tasks {
		if j.IntegrationBatch != batch || j.State != "integration_blocked" {
			continue
		}
		if j.Hold && !changed {
			return fmt.Errorf("task %s has stale dependencies", j.ID)
		}
		if err := tx.retireIntegrationNotice(j); err != nil {
			return err
		}
		if changed {
			if j.Gate != nil {
				j.Gate = &verificationGate{}
			}
			j.IntegrationBatch, j.Conflict = "", nil
		}
		j.State, j.Reason = "pending_integration", ""
	}
	return nil
}

func (tx *transaction) retryIntegration(ctx context.Context, j *task, commit string) error {
	if tx.me.Parent != "" || j.Mode != "write" || j.Hold || j.Result.Commit == "" ||
		commit != "" && commit != j.Result.Commit {
		return errors.New("integrate requires the root and the original verified write result")
	}
	switch j.State {
	case "done":
		return tx.host.Contains(ctx, tx.Root, j.TargetBranch, j.TargetBase, j.effectiveCommit())
	case "pending_integration":
		return nil
	case "integration_blocked":
		return tx.resumeBatch(j.IntegrationBatch, false)
	default:
		return errors.New("accept reviewed results before integration")
	}
}
