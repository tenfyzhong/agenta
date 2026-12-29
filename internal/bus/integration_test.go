package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type integrationHost struct {
	fakeHost
	branch   string
	batches  [][]string
	failure  error
	conflict *workspace.Conflict
	partial  bool
	prepared []Launch
	checked  []string
}

func (h *integrationHost) Target(context.Context, string) (string, string, error) {
	return h.branch, "initial", nil
}
func (h *integrationHost) Integrate(_ context.Context, dir, branch, base string, commits []string) (workspace.Integration, error) {
	if branch != "refs/heads/feature" || base != "initial" || dir == "" {
		return workspace.Integration{}, errors.New("lost the original rebase target")
	}
	h.batches = append(h.batches, slices.Clone(commits))
	applied := make(map[string]string)
	for _, c := range commits {
		if !h.partial || c == commits[0] {
			applied[c] = "rebased-" + c
		}
	}
	return workspace.Integration{Head: "rebased-head", Applied: applied, Conflict: h.conflict}, h.failure
}
func (h *integrationHost) Contains(_ context.Context, dir, branch, base, commit string) error {
	h.checked = append(h.checked, commit)
	if commit == "unrelated" {
		return errors.New("not an ancestor")
	}
	return nil
}
func (h *integrationHost) Verify(_ context.Context, dir, mode, base string) (string, error) {
	if mode == "read" {
		return "", nil
	}
	return "commit-" + dir, nil
}
func (h *integrationHost) Prepare(_ context.Context, l Launch, _ []string) (string, string, error) {
	h.prepared = append(h.prepared, l)
	return l.Member, "base", nil
}

func integrationSetup(t *testing.T) (client, *integrationHost, string) {
	root, _, db := setup(t)
	h := &integrationHost{branch: "refs/heads/feature"}
	root.b.host = h
	return root, h, db
}

func assignedWriter(root client, l Launch) client {
	w := root.worker(l)
	event := w.take()
	readFullPlan(w, event["plan_ref"])
	return w
}

func TestWriteReviewProtectsWorkerAndKeepsReviewSeparate(t *testing.T) {
	root, h, _ := integrationSetup(t)
	start := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "first", "plan_ref": root.approved("approved"), "review": true})
	if start["target_branch"] != "refs/heads/feature" || start["integration"] != "automatic" || start["strategy"] != "rebase" || !strings.Contains(start["next"].(string), "task.rebase_conflict") {
		t.Errorf("missing rebase instructions: %v", start)
	}
	root.tick()
	writer := assignedWriter(root, h.launches[0])
	writer.call("complete", obj{"summary": "verified"})
	root.call("delegate", obj{"queue": start["queue"], "plan_ref": start["plan_ref"], "task": "independent"})
	root.tick()
	if next := writer.call("next", nil); next["prompt"] != "" {
		t.Fatal("reused unreviewed commit", next)
	}
	if event := root.take(); event["type"] != "task.review" || event["text"] != "verified" {
		t.Fatal("lost review request", event)
	}
	root.call("accept", obj{"task": start["task"]})
	root.tick()
	if event := root.take(); event["type"] != "task.result" || event["task_state"] != "done" {
		t.Fatal(event)
	}
	if next := writer.call("next", nil); next["prompt"] == "" {
		t.Fatal("did not resume queue")
	}
}

func TestWriteWaveWaitsForAllAndRebasesBeforeSuccess(t *testing.T) {
	root, h, _ := integrationSetup(t)
	root.call("delegate", obj{"agent": "codex", "mode": "write", "count": 2, "plan_ref": root.approved("approved"), "tasks": []obj{
		{"key": "one", "task": "implement A"}, {"key": "two", "task": "implement B"},
	}})
	root.tick()
	first, second := h.launches[0], h.launches[1]
	a, b := assignedWriter(root, first), assignedWriter(root, second)
	if got := a.call("complete", obj{"summary": "verified A"}); got["status"] != "pending_integration" {
		t.Fatal("premature completion", got)
	}
	root.tick()
	if len(h.batches) != 0 || len(events(root.call("receive", nil))) != 0 {
		t.Fatal("partial completion leaked to root")
	}
	h.branch = "refs/heads/other"
	b.call("event", obj{"kind": "start", "text": second.Prompt, "turn": "t"})
	b.call("event", obj{"kind": "stop", "turn": "t", "text": "verified B"})
	root.tick()
	if len(h.batches) != 1 || !slices.Equal(h.batches[0], []string{"commit-" + first.Member, "commit-" + second.Member}) {
		t.Fatal(h.batches)
	}
	got := events(root.call("receive", nil))
	if len(got) != 2 {
		t.Fatal(got)
	}
	for _, v := range got {
		msg := v.(obj)
		task := root.call("read", obj{"ref": msg["task"]})
		if msg["type"] != "task.result" || msg["applied_commit"] == nil || msg["applied_commit"] != task["applied_commit"] || msg["integration_head"] != "rebased-head" || task["state"] != "done" || task["target_branch"] != "refs/heads/feature" {
			t.Fatal(msg, task)
		}
	}
	root.tick()
	if len(h.batches) != 1 {
		t.Fatal("repeated rebase")
	}
}

func TestReviewAndBlockedTargetRespectOriginalCommitAndRecovery(t *testing.T) {
	root, h, path := integrationSetup(t)
	resp := root.call("delegate", obj{"agent": "codex", "mode": "write", "task": "fix", "plan_ref": root.approved("approved"), "review": true})
	root.tick()
	w := assignedWriter(root, h.launches[0])
	w.call("complete", obj{"summary": "verified"})
	root.tick()
	p := obj{"task": resp["task"]}
	if len(h.batches) != 0 || root.take()["task_state"] != "review" {
		t.Fatal("missing review gate")
	}
	root.bad("integrate", p)
	root.bad("publish", obj{"task": resp["task"], "text": "bypass", "commit": "unrelated"})
	w.bad("accept", p)
	root.call("accept", p)
	h.failure = errors.New("dirty target")
	root.tick()
	task := root.call("read", obj{"ref": resp["task"]})
	if task["state"] != "integration_blocked" || !strings.Contains(task["reason"].(string), "dirty target") || root.take()["type"] != "task.integration_blocked" {
		t.Fatal(task)
	}
	root.bad("retry", p)
	root.bad("integrate", obj{"task": resp["task"], "commit": "unrelated"})
	root.tick()
	if len(h.batches) != 1 {
		t.Fatal("automatic retry loop")
	}
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	root.b = b
	h.failure = nil
	root.call("integrate", p)
	root.tick()
	if got := root.call("read", obj{"ref": resp["task"]}); got["state"] != "done" || got["integration_head"] != "rebased-head" || len(h.batches) != 2 || len(h.launches) != 1 || !slices.Equal(h.batches[0], h.batches[1]) {
		t.Fatal(got, h.batches)
	}
	root.bad("integrate", obj{"task": resp["task"], "commit": "unrelated"})
	root.bad("publish", obj{"task": resp["task"], "text": "replace", "commit": "unrelated"})
}

func completePair(root client, h *integrationHost, deps ...string) (Launch, Launch) {
	root.t.Helper()
	start := len(h.launches)
	root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": root.approved("approved"), "count": 2, "tasks": []obj{
		{"key": "a", "task": "first", "depends_on": deps}, {"key": "b", "task": "second"},
	}})
	root.tick()
	for _, l := range h.launches[start:] {
		assignedWriter(root, l).call("complete", obj{"summary": "verified"})
	}
	return h.launches[start], h.launches[start+1]
}

func (h *integrationHost) pauseRebase(root client, worker Launch) {
	root.t.Helper()
	h.failure = errors.New("conflict")
	h.conflict = &workspace.Conflict{Dir: "/isolated", Files: []string{"file.go"}, Commit: "commit-" + worker.Member}
	root.tick()
}

func TestRebaseConflictSurvivesRestartAndRetiresOldNotices(t *testing.T) {
	root, h, path := integrationSetup(t)
	first, second := completePair(root, h)
	h.pauseRebase(root, second)
	m := events(root.call("receive", obj{"task": first.Task}))[0].(obj)
	if m["type"] != "task.rebase_conflict" || m["integration_batch"] == nil || !strings.Contains(m["text"].(string), "stage only conflict.files") {
		t.Fatal("missing guidance", m)
	}
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	root.b = b
	root.tick()
	info := root.call("read", obj{"ref": second.Task})
	if len(h.batches) != 1 || info["integration_batch"] != m["integration_batch"] || asJSON(info["conflict"]) != asJSON(m["conflict"]) {
		t.Fatal("lost paused rebase across reopen", info, h.batches)
	}
	h.failure, h.conflict = nil, nil
	root.call("integrate", obj{"task": first.Task})
	root.tick()
	got := events(root.call("receive", nil))
	if len(got) != 2 || len(h.batches) != 2 || !slices.Equal(h.batches[0], h.batches[1]) {
		t.Fatal("received old conflict instructions after resolution", got, h.batches)
	}
	for _, e := range got {
		v := e.(obj)
		if v["type"] != "task.result" || v["conflict"] != nil || v["integration_batch"] != m["integration_batch"] {
			t.Fatal(v)
		}
	}
}

func TestDirtyTargetDoesNotLoseConflictLocation(t *testing.T) {
	root, h, _ := integrationSetup(t)
	first, second := completePair(root, h)
	h.pauseRebase(root, second)
	paused := root.call("read", obj{"ref": first.Task})
	h.failure, h.conflict = errors.New("target has uncommitted files"), nil
	root.call("integrate", obj{"task": first.Task})
	root.tick()
	blocked := root.call("read", obj{"ref": first.Task})
	if asJSON(blocked["conflict"]) != asJSON(paused["conflict"]) || blocked["reason"] != h.failure.Error() {
		t.Fatal("could not recover paused worktree after target guard", blocked)
	}
	for _, e := range events(root.call("receive", nil)) {
		if e.(obj)["type"] != "task.integration_blocked" {
			t.Fatal(e)
		}
	}
}

func TestIncompleteRebaseReceiptStopsWholeBatch(t *testing.T) {
	root, h, _ := integrationSetup(t)
	completePair(root, h)
	h.partial = true
	root.tick()
	for _, l := range h.launches {
		info := root.call("read", obj{"ref": l.Task})
		if info["state"] != "integration_blocked" || info["applied_commit"] != nil || !strings.Contains(info["reason"].(string), "missing rebased commit") {
			t.Fatal("published partial batch", info)
		}
	}
}

func TestBlockedBatchCannotLoseAReviewedDependency(t *testing.T) {
	root, h, _ := integrationSetup(t)
	input := root.call("delegate", obj{"agent": "pi", "task": "read inputs"})
	root.tick()
	reader := root.worker(h.launches[0])
	reader.take()
	reader.call("complete", obj{"summary": "prerequisite"})
	root.take()
	_, second := completePair(root, h, input["task"].(string))
	h.pauseRebase(root, second)
	root.bad("publish", obj{"task": input["task"], "text": "change frozen dependency"})
}

func TestCancelBlockedTaskRetiresConflictAndRebatchesRemainingWork(t *testing.T) {
	root, h, _ := integrationSetup(t)
	first, second := completePair(root, h)
	h.pauseRebase(root, second)
	initial := root.call("read", obj{"ref": first.Task})
	root.call("cancel", obj{"task": second.Task})
	h.failure, h.conflict = nil, nil
	root.tick()
	if len(h.batches) != 2 || !slices.Equal(h.batches[1], []string{"commit-" + first.Member}) {
		t.Fatalf("cancel retained an obsolete conflict batch: %+v", h.batches)
	}
	if m := root.take(); m["type"] != "task.result" || m["integration_batch"] == initial["integration_batch"] || m["conflict"] != nil {
		t.Fatal(m)
	}
	if info := root.call("read", obj{"ref": second.Task}); info["state"] != "cancelled" || info["conflict"] == nil {
		t.Fatal("lost preserved conflict worktree on cancellation", info)
	}
}

func TestPendingWriteCannotBeReusedAcrossTargets(t *testing.T) {
	root, h, _ := integrationSetup(t)
	work := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "first", "plan_ref": root.approved("approved")})
	root.call("delegate", obj{"agent": "pi", "task": "independent reader"})
	root.tick()
	writer := assignedWriter(root, h.launches[0])
	reader := root.worker(h.launches[1])
	reader.take()
	writer.call("complete", obj{"summary": "verified"})
	h.branch = "refs/heads/other"
	root.call("delegate", obj{"queue": work["queue"], "plan_ref": work["plan_ref"], "task": "on another target"})
	root.tick()
	if len(h.prepared) != 2 {
		t.Fatal("worker reused on another branch before rebase")
	}
}

func TestRebaseRetryReservesWorkerWhileReaderIsActive(t *testing.T) {
	root, h, _ := integrationSetup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "first", "plan_ref": root.approved("approved")})
	root.tick()
	writer := assignedWriter(root, h.launches[0])
	writer.call("complete", obj{"summary": "ready"})
	h.pauseRebase(root, h.launches[0])
	root.take()
	root.call("delegate", obj{"agent": "pi", "task": "independent reader"})
	root.tick()
	reader := root.worker(h.launches[1])
	reader.take()
	root.call("delegate", obj{"queue": job["queue"], "plan_ref": job["plan_ref"], "task": "next"})
	h.failure, h.conflict = nil, nil
	root.call("integrate", obj{"task": job["task"]})
	root.tick()
	if len(h.prepared) != 2 || len(h.batches) != 1 {
		t.Fatalf("reused a worker before its paused rebase could finish: attempts=%d batches=%v", len(h.prepared), h.batches)
	}
	reader.call("complete", obj{"summary": "read only"})
	root.tick()
	if len(h.prepared) != 3 || h.prepared[2].SyncTo == "" || len(h.batches) != 2 {
		t.Fatalf("worker did not resume on the rebased history: %+v", h.prepared)
	}
}

func TestRebaseRetryKeepsOriginalBatchSeparate(t *testing.T) {
	root, h, _ := integrationSetup(t)
	root.call("delegate", obj{"agent": "codex", "mode": "write", "plan_ref": root.approved("approved"), "review": true, "count": 2, "tasks": []obj{
		{"key": "a", "task": "first"}, {"key": "b", "task": "second"},
	}})
	root.tick()
	first, second := h.launches[0], h.launches[1]
	assignedWriter(root, first).call("complete", obj{"summary": "A"})
	assignedWriter(root, second).call("complete", obj{"summary": "B"})
	root.call("accept", obj{"task": second.Task})
	h.failure = errors.New("blocked")
	root.tick()
	root.call("accept", obj{"task": first.Task})
	h.failure = nil
	root.call("integrate", obj{"task": second.Task})
	root.tick()
	if len(h.batches) != 3 || !slices.Equal(h.batches[0], h.batches[1]) || !slices.Equal(h.batches[2], []string{"commit-" + first.Member}) {
		t.Fatalf("mixed new writes into a reserved rebase: %v", h.batches)
	}
}

func TestAppliedCommitSurvivesResultRevision(t *testing.T) {
	root, h, _ := integrationSetup(t)
	r := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan_ref": root.approved("approved")})
	root.tick()
	first := h.launches[0]
	assignedWriter(root, first).call("complete", obj{"summary": "verified"})
	root.tick()
	m := root.take()
	original := "commit-" + first.Member
	applied := "rebased-" + original
	res := root.call("read", obj{"ref": m["ref"]})
	if res["commit"] != original || res["applied_commit"] != applied {
		t.Fatalf("lost original to applied mapping: %v", res)
	}
	root.call("publish", obj{"task": first.Task, "text": "updated evidence"})
	root.call("integrate", obj{"task": first.Task})
	if !slices.Equal(h.checked, []string{applied}) {
		t.Fatalf("checked the wrong commit: %v", h.checked)
	}
	root.call("delegate", obj{"queue": r["queue"], "plan_ref": r["plan_ref"], "tasks": []obj{{"key": "follow", "task": "follow-up", "depends_on": []string{first.Task}}}})
	root.tick()
	w := root.worker(first)
	m = w.take()
	if reuse := h.prepared[1]; reuse.SyncBranch != h.branch || reuse.SyncFrom != original || reuse.SyncTo != applied {
		t.Fatal("lost worker history on reuse", reuse)
	}
	if got := m["context"].([]any)[0].(obj)["commit"]; got != applied {
		t.Fatal("stale dependency SHA", got)
	}
	root.call("publish", obj{"task": first.Task, "commit": "replacement", "text": "new reachable revision"})
	task := root.call("read", obj{"ref": first.Task})
	if task["applied_commit"] != "replacement" {
		t.Fatal("stale applied SHA", task)
	}
}

func TestNestedWritesTravelWithAcceptedParent(t *testing.T) {
	root, h, _ := integrationSetup(t)
	p := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan_ref": root.approved("approved"), "review": true})
	root.tick()
	parent := assignedWriter(root, h.launches[0])
	childTask := parent.call("delegate", obj{"agent": "codex", "mode": "write", "task": "nested", "review": true})
	root.tick()
	child := assignedWriter(root, h.launches[1])
	parent.bad("complete", obj{"summary": "child unfinished"})
	child.call("complete", obj{"summary": "child ready"})
	parent.bad("complete", obj{"summary": "child still in review"})
	parent.call("accept", obj{"task": childTask["task"]})
	root.tick()
	if len(h.batches) != 0 {
		t.Fatal("nested output applied before parent")
	}
	parent.call("complete", obj{"summary": "parent ready"})
	root.tick()
	if len(h.batches) != 0 {
		t.Fatal("nested output bypassed parent review")
	}
	root.call("accept", obj{"task": p["task"]})
	root.tick()
	if len(h.batches) != 1 || len(h.batches[0]) != 2 {
		t.Fatal(h.batches)
	}
	for _, id := range []any{p["task"], childTask["task"]} {
		if s := root.call("read", obj{"ref": id}); s["state"] != "done" || s["integration_head"] != "rebased-head" {
			t.Fatal(s)
		}
	}
}

func TestCancelParentRetiresNestedWrites(t *testing.T) {
	root, h, _ := integrationSetup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": root.approved("approved"), "task": "parent"})
	root.tick()
	parent := assignedWriter(root, h.launches[0])
	parent.call("delegate", obj{"agent": "pi", "mode": "write", "count": 2, "tasks": []obj{{"key": "one", "task": "first"}, {"key": "two", "task": "second"}}})
	root.tick()
	first, second := assignedWriter(root, h.launches[1]), assignedWriter(root, h.launches[2])
	first.call("complete", obj{"summary": "done"})
	root.call("cancel", obj{"task": job["task"]})
	second.bad("complete", obj{"summary": "late answer"})
	root.tick()
	for _, l := range h.launches {
		if got := root.call("read", obj{"ref": l.Task}); got["state"] != "cancelled" {
			t.Fatal(got)
		}
	}
	if len(h.batches) != 0 {
		t.Fatal(h.batches)
	}
}

func TestPrematureNativeStopPreservesParentAssignment(t *testing.T) {
	root, h, _ := integrationSetup(t)
	job := root.call("delegate", obj{"agent": "codex", "mode": "write", "plan_ref": root.approved("approved"), "task": "parent"})
	root.tick()
	l := h.launches[0]
	parent := root.worker(l)
	parent.call("event", obj{"kind": "start", "session": "s", "turn": "1", "text": l.Prompt})
	first := parent.take()
	readFullPlan(parent, first["plan_ref"])
	parent.call("delegate", obj{"agent": "pi", "mode": "write", "task": "nested"})
	if got := parent.call("event", obj{"kind": "stop", "session": "s", "turn": "1", "text": "early"}); got["status"] != "blocked" {
		t.Fatal(got)
	}
	root.tick()
	child := assignedWriter(root, h.launches[1])
	p := obj{"task": job["task"]}
	root.bad("retry", p)
	child.call("complete", obj{"summary": "done"})
	parent.take()
	root.call("retry", p)
	root.tick()
	m := parent.take()
	if m["execution"] != first["execution"] || m["id"] == first["id"] {
		t.Fatal(m)
	}
	parent.call("complete", obj{"delivery": m["id"], "summary": "parent verified"})
	root.tick()
	if len(h.batches) != 1 || len(h.batches[0]) != 2 || len(h.launches) != 2 {
		t.Fatal(h.batches, h.launches)
	}
}

func TestRestartAfterGitUpdateReconcilesOriginalBatch(t *testing.T) {
	root, h, path := integrationSetup(t)
	root.call("delegate", obj{"agent": "codex", "mode": "write", "task": "work", "plan_ref": root.approved("approved")})
	root.tick()
	l := h.launches[0]
	w := assignedWriter(root, l)
	w.call("complete", obj{"summary": "ready"})
	if err := root.b.update(t.Context(), l.Team, func(tx *transaction) error {
		if group := tx.reserveIntegration(); len(group.commits) != 1 {
			t.Fatal(group)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	root.bad("cancel", obj{"task": l.Task})
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	root.b = b
	root.tick()
	root.tick()
	if msg := root.take(); msg["integration_head"] != "rebased-head" || len(h.batches) != 1 || len(h.launches) != 1 {
		t.Fatal(msg, h.batches)
	}
}

func TestWriteDependencyWaitsForIntegration(t *testing.T) {
	root, h, _ := integrationSetup(t)
	root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": root.approved("plan"), "tasks": []obj{
		{"key": "first", "task": "prepare"}, {"key": "next", "task": "build", "depends_on": []string{"first"}},
	}})
	root.tick()
	first := h.launches[0]
	w := assignedWriter(root, first)
	w.call("complete", obj{"summary": "ready"})
	h.failure = errors.New("dirty")
	root.tick()
	if n := w.call("next", nil); n["prompt"] != "" {
		t.Fatal("released dependency", n)
	}
	h.failure = nil
	root.call("integrate", obj{"task": first.Task})
	root.tick()
	if n := w.call("next", nil); n["prompt"] == "" {
		t.Fatal("dependent did not resume")
	}
}
