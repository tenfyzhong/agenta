package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type integrationHost struct {
	fakeHost
	branch  string
	batches [][]string
	failure error
}

func (h *integrationHost) Target(context.Context, string) (string, string, error) {
	return h.branch, "initial", nil
}
func (h *integrationHost) Integrate(_ context.Context, dir, branch, base string, commits []string) (string, error) {
	if branch != "refs/heads/feature" || base != "initial" || dir == "" {
		return "", errors.New("lost the original merge target")
	}
	h.batches = append(h.batches, slices.Clone(commits))
	return "merged-head", h.failure
}
func (h *integrationHost) Contains(_ context.Context, dir, branch, base, commit string) error {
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
	start := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "first", "plan": "approved", "review": true})
	if start["target_branch"] != "refs/heads/feature" || start["integration"] != "automatic" {
		t.Errorf("missing merge destination: %v", start)
	}
	root.tick()
	writer := assignedWriter(root, h.launches[0])
	writer.call("complete", obj{"text": "verified"})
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

func TestWriteWaveWaitsForAllAndMergesBeforeSuccess(t *testing.T) {
	root, h, _ := integrationSetup(t)
	root.call("delegate", obj{"agent": "codex", "mode": "write", "count": 2, "plan": "approved", "tasks": []obj{
		{"key": "one", "task": "implement A"}, {"key": "two", "task": "implement B"},
	}})
	root.tick()
	first, second := h.launches[0], h.launches[1]
	a, b := assignedWriter(root, first), assignedWriter(root, second)
	if got := a.call("complete", obj{"text": "verified A"}); got["status"] != "pending_integration" {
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
		if msg["type"] != "task.result" || msg["integration_head"] != "merged-head" || task["state"] != "done" || task["target_branch"] != "refs/heads/feature" {
			t.Fatal(msg, task)
		}
	}
	root.tick()
	if len(h.batches) != 1 {
		t.Fatal("double merge")
	}
}

func TestReviewAndConflictRespectOriginalCommitAndRecovery(t *testing.T) {
	root, h, path := integrationSetup(t)
	resp := root.call("delegate", obj{"agent": "codex", "mode": "write", "task": "fix", "plan": "approved", "review": true})
	root.tick()
	w := assignedWriter(root, h.launches[0])
	w.call("complete", obj{"text": "verified"})
	root.tick()
	p := obj{"task": resp["task"]}
	if len(h.batches) != 0 || root.take()["task_state"] != "review" {
		t.Fatal("missing review gate")
	}
	root.bad("integrate", p)
	root.bad("publish", obj{"task": resp["task"], "text": "bypass", "commit": "unrelated"})
	w.bad("accept", p)
	root.call("accept", p)
	h.failure = errors.New("merge conflict")
	root.tick()
	task := root.call("read", obj{"ref": resp["task"]})
	if task["state"] != "integration_blocked" || !strings.Contains(task["reason"].(string), "merge conflict") || root.take()["type"] != "task.integration_blocked" {
		t.Fatal(task)
	}
	root.bad("retry", p)
	root.bad("integrate", obj{"task": resp["task"], "commit": "unrelated"})
	root.tick()
	if len(h.batches) != 1 {
		t.Fatal("conflict retry loop")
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
	if got := root.call("read", obj{"ref": resp["task"]}); got["state"] != "done" || got["integration_head"] != "merged-head" || len(h.batches) != 2 || len(h.launches) != 1 || !slices.Equal(h.batches[0], h.batches[1]) {
		t.Fatal(got, h.batches)
	}
	root.bad("integrate", obj{"task": resp["task"], "commit": "unrelated"})
	root.bad("publish", obj{"task": resp["task"], "text": "replace", "commit": "unrelated"})
}

func TestNestedWritesTravelWithAcceptedParent(t *testing.T) {
	root, h, _ := integrationSetup(t)
	p := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan": "approved", "review": true})
	root.tick()
	parent := assignedWriter(root, h.launches[0])
	childTask := parent.call("delegate", obj{"agent": "codex", "mode": "write", "task": "nested", "review": true})
	root.tick()
	child := assignedWriter(root, h.launches[1])
	parent.bad("complete", obj{"text": "child unfinished"})
	child.call("complete", obj{"text": "child ready"})
	parent.bad("complete", obj{"text": "child still in review"})
	parent.call("accept", obj{"task": childTask["task"]})
	root.tick()
	if len(h.batches) != 0 {
		t.Fatal("nested output merged before parent")
	}
	parent.call("complete", obj{"text": "parent ready"})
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
		if s := root.call("read", obj{"ref": id}); s["state"] != "done" || s["integration_head"] != "merged-head" {
			t.Fatal(s)
		}
	}
}

func TestCancelParentRetiresNestedWrites(t *testing.T) {
	root, h, _ := integrationSetup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan": "approved", "task": "parent"})
	root.tick()
	parent := assignedWriter(root, h.launches[0])
	parent.call("delegate", obj{"agent": "pi", "mode": "write", "count": 2, "tasks": []obj{{"key": "one", "task": "first"}, {"key": "two", "task": "second"}}})
	root.tick()
	first, second := assignedWriter(root, h.launches[1]), assignedWriter(root, h.launches[2])
	first.call("complete", obj{"text": "done"})
	root.call("cancel", obj{"task": job["task"]})
	second.bad("complete", obj{"text": "late answer"})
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
	job := root.call("delegate", obj{"agent": "codex", "mode": "write", "plan": "approved", "task": "parent"})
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
	child.call("complete", obj{"text": "done"})
	parent.take()
	root.call("retry", p)
	root.tick()
	if m := parent.take(); m["execution"] != first["execution"] || m["id"] == first["id"] {
		t.Fatal(m)
	}
	parent.call("complete", obj{"text": "parent verified"})
	root.tick()
	if len(h.batches) != 1 || len(h.batches[0]) != 2 || len(h.launches) != 2 {
		t.Fatal(h.batches, h.launches)
	}
}

func TestRestartAfterGitUpdateReconcilesOriginalBatch(t *testing.T) {
	root, h, path := integrationSetup(t)
	root.call("delegate", obj{"agent": "codex", "mode": "write", "task": "work", "plan": "approved"})
	root.tick()
	l := h.launches[0]
	w := assignedWriter(root, l)
	w.call("complete", obj{"text": "ready"})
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
	if msg := root.take(); msg["integration_head"] != "merged-head" || len(h.batches) != 1 || len(h.launches) != 1 {
		t.Fatal(msg, h.batches)
	}
}

func TestWriteDependencyWaitsForIntegration(t *testing.T) {
	root, h, _ := integrationSetup(t)
	root.call("delegate", obj{"agent": "pi", "mode": "write", "plan": "plan", "tasks": []obj{
		{"key": "first", "task": "prepare"}, {"key": "next", "task": "build", "depends_on": []string{"first"}},
	}})
	root.tick()
	first := h.launches[0]
	w := assignedWriter(root, first)
	w.call("complete", obj{"text": "ready"})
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
