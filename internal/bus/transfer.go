package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tenfyzhong/agenta/internal/markdown"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

type taskCheckpoint struct {
	Execution, Worker, Plan, Result, Message string
	InputRevision                            int
	Dependencies                             []version
	Feedback                                 []string
	Git                                      *workspace.Transfer
}

type checkpointHost interface {
	CaptureTransfer(context.Context, string, string, string, string) (*workspace.Transfer, error)
}

func validateOutstanding(items []string) error {
	if len(items) > 32 {
		return errors.New("include at most 32 outstanding or unresolved items")
	}
	for _, item := range items {
		if len(item) > 1024 || strings.TrimSpace(item) == "" || strings.ContainsAny(item, "\r\n") || markdown.ValidateString(item) != nil {
			return errors.New("each outstanding or unresolved item must be a single line up to 1024 bytes")
		}
	}
	return nil
}

func (tx *transaction) transferable(j *task) error {
	if j == nil || j.Discussion != "" || j.ReviewOf != "" || j.BranchReview != "" || j.Execution == "" || j.Worker == "" {
		return errors.New("choose an existing worker execution outside a discussion or review assignment")
	}
	if j.Hold || j.inFrozenBatch() {
		return errors.New("resolve the task hold or integration before handing off work")
	}
	switch j.State {
	case "running", "awaiting_result", "awaiting_plan", "blocked", "failed", "review":
	default:
		return errors.New("hand off a running, blocked, failed or unintegrated review candidate")
	}
	for _, child := range tx.Tasks {
		if child.ParentTask == j.ID && child.ParentRun == j.Execution && child.State != "cancelled" {
			return errors.New("cancel or resolve nested writes before handing off their parent")
		}
	}
	return nil
}

func (tx *transaction) checkpoint(ctx context.Context, raw json.RawMessage) (object, error) {
	var p struct {
		Task, Execution, Summary, Verification string
		Outstanding                            []string
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(p.Task)
	if j == nil || (tx.me.ID != j.Owner && (tx.me.ID != j.Worker || tx.me.Active != j.ID || tx.me.Current != j.Message)) {
		return nil, errors.New("checkpoint requires the current worker or delegating parent")
	}
	if err := tx.transferable(j); err != nil {
		return nil, err
	}
	if p.Execution != j.Execution {
		return nil, errors.New("execution changed; read the task before checkpointing")
	}
	p.Summary = strings.TrimSpace(p.Summary)
	if p.Summary == "" || len(p.Summary) > 8192 || len(p.Verification) > 4096 {
		return nil, errors.New("include a summary of 1–8192 bytes and verification of at most 4096 bytes")
	}
	if err := validateOutstanding(p.Outstanding); err != nil {
		return nil, err
	}
	ref := id("f")
	saved := &taskCheckpoint{
		Execution: j.Execution, Worker: j.Worker, Plan: j.PlanRef, Result: j.Result.Ref,
		Message: j.Message, InputRevision: j.InputRevision, Dependencies: slices.Clone(j.Snapshot), Feedback: tx.transferFeedback(j),
	}
	var body strings.Builder
	fmt.Fprintf(&body, "# Task Checkpoint\n\n- Task: `%s`\n- Execution: `%s`\n- Worker: `%s`\n", j.ID, j.Execution, j.Worker)
	for _, pair := range [][2]string{
		{"Plan", j.PlanRef}, {"Delivery", j.Message}, {"Result", j.Result.Ref},
		{"Previous checkpoint", j.CheckpointRef},
	} {
		if pair[1] != "" {
			fmt.Fprintf(&body, "- %s: `%s`\n", pair[0], pair[1])
		}
	}
	for _, feedback := range saved.Feedback {
		fmt.Fprintf(&body, "- Review feedback: `%s`\n", feedback)
	}
	if len(saved.Dependencies) > 0 {
		body.WriteString("\n## Pinned Input Versions\n\n")
		for _, dep := range saved.Dependencies {
			fmt.Fprintf(&body, "- Task `%s`, ref `%s`", dep.Task, dep.Ref)
			if dep.Commit != "" {
				fmt.Fprintf(&body, ", commit `%s`", dep.Commit)
			}
			body.WriteByte('\n')
		}
	}
	fmt.Fprintf(&body, "\n## Progress\n\n%s\n", p.Summary)
	if p.Verification != "" {
		fmt.Fprintf(&body, "\n## Verification\n\n%s\n", p.Verification)
	}
	if len(p.Outstanding) > 0 {
		body.WriteString("\n## Outstanding\n\n")
		for _, item := range p.Outstanding {
			fmt.Fprintf(&body, "- %s\n", item)
		}
	}
	if err := markdown.ValidateString(body.String()); err != nil {
		return nil, err
	}
	if j.Mode == "write" {
		worker := tx.member(j.Worker)
		var run string
		err := tx.db.QueryRow("SELECT id FROM runs WHERE team=? AND worker=? ORDER BY rowid DESC LIMIT 1", tx.ID, j.Worker).Scan(&run)
		if worker == nil || worker.Dir == "" || (worker.Active != "" && worker.Active != j.ID) || err != nil || run != j.Execution {
			return nil, errors.New("the original write worktree is no longer dedicated to this execution")
		}
		host, ok := tx.host.(checkpointHost)
		if !ok {
			return nil, errors.New("the current host cannot capture write worktrees")
		}
		saved.Git, err = host.CaptureTransfer(ctx, tx.Root, worker.Dir, j.Base, ref)
		if err != nil {
			return nil, fmt.Errorf("capture write checkpoint: %w", err)
		}
		fmt.Fprintf(&body, "\n## Git Snapshot\n\n- Original base: `%s`\n- Snapshot commit: `%s`\n", saved.Git.Base, saved.Git.Commit)
	}
	d := document{Ref: ref, Kind: "task_checkpoint", Title: j.Title, Task: j.ID, Execution: j.Execution, Checkpoint: saved,
		Path: filepath.Join("checkpoints", tx.ID, j.ID, ref, "checkpoint.md")}
	tx.stage(d, body.String())
	j.CheckpointRef = ref
	return object{"task": j.ID, "ref": ref, "execution": j.Execution, "document": tx.describe(ref)}, nil
}

func (tx *transaction) transferFeedback(j *task) []string {
	var reports []string
	add := func(ref string) {
		if ref != "" && !slices.Contains(reports, ref) {
			reports = append(reports, ref)
		}
	}
	for _, reviewID := range j.reviewTaskIDs() {
		if review := tx.task(reviewID); review != nil && review.State == "done" {
			add(review.Result.Ref)
		}
	}
	add(j.Feedback)
	for _, ref := range j.PanelFeedback {
		add(ref)
	}
	return reports
}

func (tx *transaction) handoff(raw json.RawMessage) (object, error) {
	var p struct {
		workerRequest
		Task       string
		Checkpoint string `json:"checkpoint_ref"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(p.Task)
	if j == nil || j.Owner != tx.me.ID {
		return nil, errors.New("handoff requires the delegating parent")
	}
	if err := tx.transferable(j); err != nil {
		return nil, err
	}
	doc := tx.Documents[p.Checkpoint]
	c := doc.Checkpoint
	if p.Checkpoint != j.CheckpointRef || c == nil || doc.Task != j.ID || c.Worker != j.Worker ||
		c.Execution != j.Execution || c.Plan != j.PlanRef || c.Message != j.Message ||
		c.Result != j.Result.Ref || c.InputRevision != j.InputRevision || !slices.Equal(c.Feedback, tx.transferFeedback(j)) {
		return nil, errors.New("provide the latest checkpoint for the current execution and inputs")
	}
	if inputs, ready := tx.inputs(j); !ready || !slices.Equal(inputs, c.Dependencies) {
		return nil, errors.New("dependency versions changed; refresh before handing off work")
	}
	if _, err := tx.readDocBody(p.Checkpoint); err != nil {
		return nil, fmt.Errorf("verify checkpoint: %w", err)
	}
	if j.Mode == "write" && c.Git == nil {
		return nil, errors.New("write handoff requires a Git snapshot")
	}
	if p.Mode != "" && p.Mode != j.Mode {
		return nil, errors.New("handoff must preserve the task's execution mode")
	}
	p.Mode = j.Mode
	replacement, err := p.resolve(tx.Root)
	if err != nil {
		return nil, workerSelectionError(err)
	}
	if replacement.Mode != j.Mode {
		return nil, errors.New("replacement cannot change the task's execution mode")
	}
	original := tx.member(j.Worker)
	if original == nil {
		return nil, errors.New("original worker is missing")
	}
	ownerPaused := j.Loop != nil && j.Loop.OwnerPaused
	if err := tx.cancelTask(j); err != nil {
		return nil, err
	}
	if j.Mode == "write" && original.Active == "" && original.Online {
		// Keep the original checkout and its native session available for inspection.
		original.Held = true
	}
	replacement.ID, replacement.Parent, replacement.Queue = id("a"), tx.me.ID, id("q")
	replacement.Depth, replacement.Index = original.Depth, len(tx.Members)-1
	tx.Members = append(tx.Members, &replacement)
	j.HandoffRef, j.HandoffCompleted = p.Checkpoint, false
	j.Queue, j.State, j.Reason = replacement.Queue, "waiting", ""
	j.SchedulingRevision++
	j.Worker, j.Message, j.Execution = "", "", ""
	j.Verdict, j.Snapshot, j.Hold = "", slices.Clone(c.Dependencies), false
	j.resetCandidate("")
	if len(c.Feedback) > 0 {
		j.Feedback = c.Feedback[0]
		j.PanelFeedback = slices.Clone(c.Feedback[1:])
	}
	j.renewInputs()
	if j.Loop != nil {
		j.Loop.Writer = ""
		j.Loop.Dependencies = nil
		// Explicitly transferring the task starts a new execution while
		// keeping an owner-requested pause on automatic corrections.
		j.Loop.OwnerPaused, j.Loop.Paused = ownerPaused, ownerPaused
	}
	if tx.capacityUsed() > 6 {
		return nil, errors.New("team limit is six workers; retire an idle worker before handing off")
	}
	tx.dirty = true
	return object{"task": j.ID, "state": j.State, "agent": replacement.ID, "queue": replacement.Queue,
		"checkpoint_ref": p.Checkpoint, "revision": j.SchedulingRevision}, nil
}

// Keep the checkpoint reference after completion for read and audit. Only
// the unfinished transferred write uses it to prepare or verify a checkout.
func (j *task) activeHandoff() bool {
	return j.HandoffRef != "" && !j.HandoffCompleted && j.State != "done"
}

func (j *task) finishHandoff() {
	if j.HandoffRef != "" && j.State == "done" {
		j.HandoffCompleted = true
	}
}

func (j *task) queuedHandoff() bool {
	return j.activeHandoff() && (j.State == "waiting" || j.State == "preparing" || j.State == "paused")
}

func (t *team) handoffInputs(j *task) []version {
	// A handoff saved before pinned snapshots were persisted still has the
	// original input versions in the checkpoint.
	if j.activeHandoff() && j.Snapshot == nil {
		if saved := t.Documents[j.HandoffRef].Checkpoint; saved != nil {
			return saved.Dependencies
		}
	}
	return j.Snapshot
}

func (tx *transaction) refreshedInputs(j *task) ([]version, error) {
	inputs, ready := tx.inputs(j)
	if !ready {
		return nil, errors.New("dependencies are not ready")
	}
	// The immutable Git snapshot is rooted at the original prerequisite
	// commits. A report or artifact revision does not require changing it.
	if j.activeHandoff() && j.Mode == "write" && !slices.Equal(commits(inputs), commits(tx.handoffInputs(j))) {
		return nil, errors.New("handoff Git dependencies changed; preserve the checkpoint and redelegate from the updated base")
	}
	return inputs, nil
}

func (t *team) transferGit(j *task) *workspace.Transfer {
	if saved := t.Documents[j.HandoffRef].Checkpoint; j.activeHandoff() && saved != nil {
		return saved.Git
	}
	return nil
}

func init() {
	helpTopics["task.checkpoint"] = helpTopic{
		summary: "Save immutable progress for the current execution. For writes capture a separate Git snapshot without changing the source checkout.",
		fields: map[string]string{
			"task": "Task ID.", "execution": "Current execution ID from receive or read.", "summary": "Progress and decisions.",
			"verification": "Optional tests and evidence.", "outstanding": "Optional remaining items.",
		},
	}
	helpTopics["task.handoff"] = helpTopic{
		summary: "Reassign one task to a new provider or worker using its current checkpoint. The prior delivery is retired and write approval checks are carried forward.",
		fields: map[string]string{
			"task": "Task ID.", "checkpoint_ref": "Latest checkpoint for this execution.", "agent": "Target provider.",
			"worker": "Target worker template.", "role": "Target role.", "model": "Optional model override.", "effort": "Optional effort override.",
		},
	}
	guide := helpTopics["team"]
	guide.guidance = append(guide.guidance, "Use task.checkpoint and task.handoff to transfer work in progress to another provider while keeping the original task and review policy.")
	helpTopics["team"] = guide
}
