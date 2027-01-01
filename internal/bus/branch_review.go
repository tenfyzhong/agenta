package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"unicode"

	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

func init() {
	complete := helpTopics["complete"]
	complete.fields["findings"] = "Branch reviews only. Map stable finding keys to descriptions of blocking defects."
	complete.fields["resolved_findings"] = "Branch reviews only. Map previously open finding keys to evidence of their resolution."
	helpTopics["review.start"] = helpTopic{
		summary: "Ask one or more read-only reviewers to inspect the current branch at an exact commit.",
		fields: map[string]string{
			"title":     "Public English review title, up to 72 characters.",
			"base":      "Full Git commit SHA of the baseline ancestor. Keep this fixed between rounds.",
			"head":      "Full Git commit SHA of the current clean branch HEAD.",
			"criteria":  "Acceptance criteria for every reviewer.",
			"plan_ref":  "Optional current plan revision containing project context.",
			"reviewers": "One to six independent reviewers with a unique key and agent, worker, or role. An optional focus specifies the aspects to review.",
		},
	}
	helpTopics["review.submit"] = helpTopic{
		summary: "Submit a new commit to the same reviewers after updating the reviewed branch.",
		fields:  map[string]string{"review": "Existing branch review ID.", "head": "Full commit SHA of the new clean branch HEAD."},
	}
	helpTopics["review.status"] = helpTopic{
		summary: "Show the current and historical review verdicts. A pass requires all reviewers and the same clean candidate.",
		fields:  map[string]string{"review": "Branch review ID.", "after": "Optional history cursor."},
	}
	helpTopics["review.close"] = helpTopic{
		summary: "Close a branch review and release its reviewers. Reports remain available.",
		fields:  map[string]string{"review": "Branch review ID."},
	}
}

type branchReview struct {
	ID, Title, Branch, Base, Criteria string
	PlanRef                           string
	Reviewers                         []branchReviewer
	Rounds                            []branchReviewRound
	Closed                            bool
}

type branchReviewer struct {
	Key, Focus, Queue, Member string
}

type branchReviewRound struct {
	Head  string   `json:"head"`
	Batch string   `json:"batch"`
	Tasks []string `json:"tasks"`
}

type branchReviewerRequest struct {
	workerRequest
	Key, Focus string
}

func (t *team) branchReview(id string) *branchReview {
	for _, review := range t.BranchReviews {
		if review.ID == id {
			return review
		}
	}
	return nil
}

func (r *branchReview) current() branchReviewRound {
	return r.Rounds[len(r.Rounds)-1]
}

func validReviewKey(key string) bool {
	if len(key) == 0 || len(key) > 64 {
		return false
	}
	for _, c := range key {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (tx *transaction) manageBranchReview(ctx context.Context, method string, raw json.RawMessage) (object, error) {
	if tx.me.Parent != "" || tx.mainConflict {
		return nil, errors.New("only the owning root session can manage a branch review")
	}
	if method == "review.start" {
		return tx.startBranchReview(ctx, raw)
	}
	var p struct {
		Review, Head string
		After        int
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	review := tx.branchReview(p.Review)
	if review == nil {
		return nil, errors.New("unknown branch review")
	}
	switch method {
	case "review.status":
		if p.Head != "" || p.After < 0 || p.After > len(review.Rounds) {
			return nil, errors.New("use the review ID and a valid history cursor")
		}
		return tx.branchReviewStatus(ctx, review, p.After), nil
	case "review.close":
		if p.Head != "" || p.After != 0 {
			return nil, errors.New("use only the review ID to close a branch review")
		}
		if err := tx.cancelUnfinishedReviewTasks(review.current()); err != nil {
			return nil, err
		}
		review.Closed = true
		tx.dirty = true
		return object{"review": review.ID, "state": "closed"}, nil
	case "review.submit":
		if review.Closed || p.After != 0 {
			return nil, errors.New("submission requires an open review and a new head")
		}
		if p.Head == review.current().Head {
			return nil, errors.New("submit a different candidate or retry the affected review task")
		}
		if _, err := workspace.CheckReviewCandidate(ctx, tx.Root, review.Branch, review.Base, p.Head); err != nil {
			return nil, err
		}
		if err := tx.cancelUnfinishedReviewTasks(review.current()); err != nil {
			return nil, err
		}
		return tx.queueBranchReview(review, p.Head)
	}
	return nil, errors.New("unknown branch review operation")
}

func (tx *transaction) startBranchReview(ctx context.Context, raw json.RawMessage) (object, error) {
	var p struct {
		Title, Base, Head, Criteria string
		PlanRef                     *string `json:"plan_ref"`
		Reviewers                   []branchReviewerRequest
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !delivery.ValidTitle(p.Title) {
		return nil, errors.New("supply a short public English title for the review")
	}
	if strings.TrimSpace(p.Criteria) == "" || len(p.Criteria) > 4096 || strings.ContainsRune(p.Criteria, 0) {
		return nil, errors.New("supply acceptance criteria in 1 to 4096 bytes")
	}
	if len(p.Reviewers) == 0 || len(p.Reviewers) > 6 {
		return nil, errors.New("choose one to six reviewers")
	}
	branch, err := workspace.CheckReviewCandidate(ctx, tx.Root, "", p.Base, p.Head)
	if err != nil {
		return nil, err
	}
	plan, err := tx.preparePlan("read", p.PlanRef)
	if err != nil {
		return nil, err
	}
	review := &branchReview{ID: id("br"), Title: p.Title, Branch: branch, Base: p.Base, Criteria: p.Criteria, PlanRef: plan}
	keys := make(map[string]bool, len(p.Reviewers))
	for _, request := range p.Reviewers {
		if !validReviewKey(request.Key) || keys[request.Key] {
			return nil, errors.New("use a unique key of up to 64 letters, digits, dashes or underscores for each reviewer")
		}
		keys[request.Key] = true
		if len(request.Focus) > 1024 || strings.IndexFunc(request.Focus, unicode.IsControl) >= 0 {
			return nil, errors.New("reviewer focus must be a single line of at most 1024 bytes")
		}
		worker, err := request.resolve(tx.Root)
		if err != nil {
			return nil, workerSelectionError(err)
		}
		if worker.Mode != "read" {
			return nil, errors.New("branch reviewers must be read-only")
		}
		worker.ID, worker.Queue, worker.Parent, worker.Depth = id("a"), id("q"), tx.me.ID, 1
		worker.Index = len(tx.Members) - 1
		tx.Members = append(tx.Members, &worker)
		review.Reviewers = append(review.Reviewers, branchReviewer{
			Key: request.Key, Focus: request.Focus, Queue: worker.Queue, Member: worker.ID,
		})
	}
	tx.BranchReviews = append(tx.BranchReviews, review)
	return tx.queueBranchReview(review, p.Head)
}

func (tx *transaction) cancelUnfinishedReviewTasks(round branchReviewRound) error {
	for _, taskID := range round.Tasks {
		if j := tx.task(taskID); j != nil && j.State != "done" && j.State != "cancelled" {
			if err := tx.cancelTask(j); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *transaction) queueBranchReview(review *branchReview, head string) (object, error) {
	round := branchReviewRound{Head: head, Batch: id("b")}
	number := len(review.Rounds) + 1
	tasks := make(map[string]string, len(review.Reviewers))
	for i, reviewer := range review.Reviewers {
		description := "Review the complete diff from review_base to review_commit. Inspect previous_commit when available and account for earlier findings. Report a pass or gaps for the submitted review_commit.\n\nAcceptance criteria\n\n" + review.Criteria
		if reviewer.Focus != "" {
			description += "\n\nReview focus\n\n" + reviewer.Focus
		}
		j := &task{
			ID: id("t"), Key: reviewer.Key, Title: review.Title, Description: description,
			Owner: tx.me.ID, Queue: reviewer.Queue, Mode: "read", State: "waiting", PlanRef: review.PlanRef, Batch: round.Batch,
			BranchReview: review.ID, BranchReviewRound: number, BranchReviewer: i,
		}
		if previous, _ := tx.lastBranchReviewResult(review, j); previous != nil {
			j.Feedback = previous.Result.Ref
		}
		if err := tx.bindTask(j, nil); err != nil {
			return nil, err
		}
		tx.Tasks = append(tx.Tasks, j)
		round.Tasks = append(round.Tasks, j.ID)
		tasks[reviewer.Key] = j.ID
	}
	review.Rounds = append(review.Rounds, round)
	if tx.capacityUsed() > 6 {
		return nil, errors.New("review would exceed the six-worker team limit")
	}
	tx.dirty = true
	cursor := tx.latestActorSeq(tx.me.ID)
	mode := tx.rootWakeMode()
	return object{
		"review": review.ID, "team": tx.ID, "batch": round.Batch, "tasks": tasks,
		"branch": review.Branch, "head": head, "base": review.Base, "round": number,
		"cursor": cursor, "wake_mode": mode, "watch_command": fmt.Sprintf("agenta wait --team %s --after %d", tx.ID, cursor),
		"next": rootDelegateNext(mode, tx.MainAgent, false) + " Check the panel verdict with agenta call review.status.",
	}, nil
}

func (t *team) lastBranchReviewResult(review *branchReview, j *task) (*task, string) {
	for n := j.BranchReviewRound - 2; n >= 0; n-- {
		round := review.Rounds[n]
		previous := t.task(round.Tasks[j.BranchReviewer])
		if previous != nil && previous.State == "done" && previous.Result.Ref != "" {
			return previous, round.Head
		}
	}
	return nil, ""
}

func branchReviewState(t *team, round branchReviewRound) string {
	status := t.inspectReviewPanel(round.Tasks, "")
	switch {
	case status.FirstGaps != "":
		return "gaps"
	case status.Settled:
		return "pass"
	case status.NeedsAttention:
		return "needs_attention"
	default:
		return "reviewing"
	}
}

func (tx *transaction) branchReviewStatus(ctx context.Context, review *branchReview, after int) object {
	current := review.current()
	verdict := branchReviewState(tx.team, current)
	state := verdict
	reason := ""
	if review.Closed {
		state = "closed"
	} else if _, err := workspace.CheckReviewCandidate(ctx, tx.Root, review.Branch, review.Base, current.Head); err != nil {
		state, reason = "stale", err.Error()
	}
	describe := func(round branchReviewRound, n int, full bool) object {
		reports := make([]object, 0, len(round.Tasks))
		for i, taskID := range round.Tasks {
			j := tx.task(taskID)
			reviewer := review.Reviewers[i]
			report := object{
				"key": reviewer.Key, "member": reviewer.Member, "task": taskID, "state": j.State,
				"verdict": j.Verdict, "report_ref": j.Result.Ref, "reason": j.Reason,
			}
			if full {
				report["findings"], report["resolved_findings"] = j.BranchFindings, j.BranchResolved
			}
			reports = append(reports, report)
		}
		return object{"round": n, "head": round.Head, "batch": round.Batch, "verdict": branchReviewState(tx.team, round), "reviewers": reports}
	}
	const pageSize = 20
	end := min(len(review.Rounds), after+pageSize)
	history := make([]object, 0, end-after)
	for i := after; i < end; i++ {
		history = append(history, describe(review.Rounds[i], i+1, false))
	}
	out := object{
		"review": review.ID, "state": state, "branch": review.Branch, "head": current.Head, "base": review.Base,
		"verdict": verdict, "passed": state == "pass", "round": len(review.Rounds), "batch": current.Batch,
		"current": describe(current, len(review.Rounds), true), "history": history,
	}
	if reason != "" {
		out["reason"] = reason
	}
	if end < len(review.Rounds) {
		out["cursor"] = end
	}
	return out
}

func (t *team) branchReviewAssignment(j *task, m *message) {
	review := t.branchReview(j.BranchReview)
	if review == nil {
		return
	}
	m.BranchReview = review.ID
	m.ReviewerKey = review.Reviewers[j.BranchReviewer].Key
	m.ReviewRound = j.BranchReviewRound
	m.ReviewBase, m.ReviewCommit = review.Base, review.Rounds[j.BranchReviewRound-1].Head
	if previous, head := t.lastBranchReviewResult(review, j); previous != nil {
		m.PreviousCommit = head
		m.ReviewFindings = maps.Clone(previous.BranchFindings)
	}
}

func (tx *transaction) activeBranchReview(j *task) (*branchReview, error) {
	review := tx.branchReview(j.BranchReview)
	if review == nil || review.Closed || j.BranchReviewRound != len(review.Rounds) || review.current().Tasks[j.BranchReviewer] != j.ID {
		return nil, errors.New("branch review candidate is no longer active")
	}
	return review, nil
}

func (tx *transaction) checkQueuedBranchReview(ctx context.Context, j *task) error {
	if j.BranchReview == "" {
		return nil
	}
	review, err := tx.activeBranchReview(j)
	if err != nil {
		return err
	}
	_, err = workspace.CheckReviewCandidate(ctx, tx.Root, review.Branch, review.Base, review.current().Head)
	return err
}

func (tx *transaction) validateBranchReview(ctx context.Context, j *task, p report) error {
	review, err := tx.activeBranchReview(j)
	if err != nil {
		return err
	}
	if review.current().Head != p.ReviewedCommit || p.Verdict != "pass" && p.Verdict != "gaps" {
		return coverageError("Supply a verdict of pass or gaps and reviewed_commit matching this review_commit.")
	}
	if p.Verdict == "gaps" && len(p.Findings) == 0 || p.Verdict == "pass" && len(p.Findings) != 0 {
		return coverageError("Use gaps when findings contains blocking defects, or pass when all findings are resolved.")
	}
	prior, _ := tx.lastBranchReviewResult(review, j)
	if err := validateReviewFindings(prior, p); err != nil {
		return err
	}
	_, err = workspace.CheckReviewCandidate(ctx, tx.Root, review.Branch, review.Base, p.ReviewedCommit)
	return err
}

func validateReviewFindings(prior *task, p report) error {
	const maxFindings = 64
	if len(p.Findings) > maxFindings || len(p.ResolvedFindings) > maxFindings {
		return coverageError("Supply up to 64 findings and up to 64 resolutions per reviewer.")
	}
	for key, finding := range p.Findings {
		if !validReviewKey(key) || strings.TrimSpace(finding) == "" || len(finding) > 1024 || strings.ContainsRune(finding, 0) {
			return coverageError("Each finding needs a stable key and a description of up to 1024 bytes.")
		}
	}
	for key, resolution := range p.ResolvedFindings {
		_, open := p.Findings[key]
		if prior == nil || prior.BranchFindings[key] == "" || open || strings.TrimSpace(resolution) == "" ||
			len(resolution) > 1024 || strings.ContainsRune(resolution, 0) {
			return coverageError("Use resolved_findings for previously open keys and include evidence for each resolution.")
		}
	}
	if prior != nil {
		for key := range prior.BranchFindings {
			if p.Findings[key] == "" && p.ResolvedFindings[key] == "" {
				return coverageError("Account for prior finding " + key + " in findings or resolved_findings.")
			}
		}
	}
	return nil
}
