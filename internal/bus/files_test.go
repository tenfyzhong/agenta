package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (c client) draft(body string) any {
	c.t.Helper()
	d := c.call("plan.prepare", obj{"title": "Shared plan"})
	if err := os.WriteFile(d["plan_file"].(string), []byte(body), 0600); err != nil {
		c.t.Fatal(err)
	}
	return d["draft_id"]
}

func (c client) approved(body string) any {
	c.t.Helper()
	ref := c.call("plan.create", obj{"draft_id": c.draft(body)})["plan_ref"]
	c.call("plan.approve", obj{"plan_ref": ref})
	return ref
}

func TestFileDelivery(t *testing.T) {
	r, h, _ := setup(t)
	r.bad("delegate", obj{"plan": "inline", "task": "run", "agent": "pi"})
	r.bad("plan.create", obj{"plan": "inline"})
	d := r.call("plan.prepare", obj{"title": "API rollout"})
	dir := d["directory"].(string)
	for path, body := range map[string]string{"plan.md": strings.Repeat("overall constraints\n", 7000), "tasks/api.md": "---\nkey: api\ntitle: Check API\nrequires:\n  - auth\n---\n# Run checks", "sections/auth.md": "Token contract", "sections/ui.md": "Optional display"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	other := r
	other.r.Root = "other"
	other.bad("plan.create", obj{"draft_id": d["draft_id"]})
	v := r.call("plan.create", obj{"draft_id": d["draft_id"]})
	if len(asJSON(v)) > 3000 {
		t.Fatal("large draft leaked")
	}
	ref := v["plan_ref"]
	r.bad("delegate", obj{"agent": "pi", "task_key": "missing", "plan_ref": ref})
	j := r.call("delegate", obj{"agent": "pi", "task_key": "api", "plan_ref": ref})
	r.tick()
	w := r.worker(h.launches[0])
	m := w.take()
	if m["title"] != "Check API" || len(asJSON(m)) > 5000 {
		t.Fatal(m)
	}
	docs := m["required"].([]any)
	if len(docs) != 3 {
		t.Fatal(docs)
	}
	w.bad("complete", obj{"summary": "premature"})
	for i, raw := range docs {
		doc := raw.(obj)
		if strings.Contains(doc["path"].(string), "ui.md") {
			t.Fatal("unrelated section required")
		}
		if i == 0 {
			w.bad("plan.confirm", obj{"ref": doc["ref"], "digest": "incorrect"})
			if got := w.call("plan.confirm", obj{"ref": doc["ref"], "digest": doc["digest"]}); got["self_confirmed"] != true {
				t.Fatal(got)
			}
		} else {
			readFullPlan(w, doc["ref"])
		}
	}
	result := w.call("result.prepare", nil)
	body := strings.Repeat("long result\n", 10000)
	if err := os.WriteFile(result["path"].(string), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	w.call("complete", obj{"summary": "verified", "result_ref": result["result_ref"], "verification": "passed"})
	q := obj{"batch": j["batch"]}
	other.bad("collect", q)
	w.bad("collect", q)
	for range 2 {
		got := r.call("collect", q)
		if got["completed"] != float64(1) || len(asJSON(got)) > 4096 || !strings.Contains(asJSON(got), "self_confirmed") || !strings.Contains(asJSON(got), "paged") {
			t.Fatal(got)
		}
	}
	event := r.take()
	if event["text"] != "verified" || readFullPlan(r, event["ref"]) != body {
		t.Fatal(event)
	}
	r.call("ack", obj{"batch": j["batch"], "ref": event["ref"]})
	if !strings.Contains(asJSON(r.call("collect", q)), "acknowledged") {
		t.Fatal("missing ack")
	}
}

func TestDraftValidation(t *testing.T) {
	for _, bad := range []string{"symlink", "unknown", "missing", "invalid key"} {
		t.Run(bad, func(t *testing.T) {
			r, _, _ := setup(t)
			d := r.call("plan.prepare", nil)
			path := filepath.Join(d["directory"].(string), "tasks", "check.md")
			if err := os.WriteFile(d["plan_file"].(string), []byte("plan"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch bad {
			case "symlink":
				err = os.Symlink(d["plan_file"].(string), path)
			case "unknown":
				err = os.WriteFile(path+".exe", []byte("data"), 0600)
			case "missing":
				err = os.WriteFile(path, []byte("---\nkey: check\nrequires: [absent]\n---\nbody"), 0600)
			default:
				err = os.WriteFile(path, []byte("---\nkey: ../outside\n---\nbody"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			r.bad("plan.create", obj{"draft_id": d["draft_id"]})
		})
	}
}

func TestPlanVisibleBeforeDispatch(t *testing.T) {
	r, _, _ := setup(t)
	ref := r.approved("private plan body")
	list, err := r.b.ListDashboard(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("plan team missing: %v %v", list, err)
	}
	snap, err := r.b.dashboardSnapshot(t.Context(), list[0].ID, "")
	if err != nil || !strings.Contains(asJSON(snap), ref.(string)) || strings.Contains(asJSON(snap), "private plan body") {
		t.Fatalf("bad snapshot: %v %v", snap, err)
	}
}

func TestMissingNativeResultRetriesOnceAndRetainsAssignment(t *testing.T) {
	r, h, _ := setup(t)
	job := r.call("delegate", obj{"agent": "agy", "task": "check files"})
	r.tick()
	l := h.launches[0]
	w := r.worker(l)
	w.call("event", obj{"kind": "start", "text": l.Prompt})
	w.take()
	if res := w.call("event", obj{"kind": "stop"}); res["status"] != "continue" {
		t.Fatal(res)
	}
	if res := w.call("event", obj{"kind": "stop", "continuation_active": true}); res["status"] != "awaiting_result" {
		t.Fatal(res)
	}
	if m := r.take(); m["task"] != job["task"] || m["type"] != "task.blocked" {
		t.Fatal(m)
	}
	w.call("complete", obj{"summary": "found evidence"})
	if m := r.take(); m["text"] != "found evidence" {
		t.Fatal(m)
	}
}

func TestBatchCollectionAfterRestartAndAck(t *testing.T) {
	r, h, db := setup(t)
	job := r.call("delegate", obj{"agent": "pi", "tasks": []obj{{"key": "a", "task": "inspect"}, {"key": "b", "task": "review", "depends_on": []string{"a"}}}})
	batch := job["batch"]
	r.tick()
	w := r.worker(h.launches[0])
	first := w.take()
	before := r.call("collect", obj{"batch": batch})
	outcome := w.call("complete", obj{"summary": "found", "verification": "two checks"})
	ref := outcome["ref"]
	if err := r.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(db, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	r.b, w.b = b, b
	delta := r.call("collect", obj{"batch": batch, "view": "changes", "after": before["revision"]})
	if len(delta["tasks"].([]any)) != 1 || !strings.Contains(asJSON(delta), "two checks") {
		t.Fatal(delta)
	}
	if got := r.call("collect", obj{"batch": batch, "view": "full", "ref": ref}); got["text"] != "found" {
		t.Fatal(got)
	}
	for range 2 {
		r.call("ack", obj{"batch": batch, "ref": ref})
	}
	if msgs := events(r.call("receive", nil)); len(msgs) != 0 {
		t.Fatal("acked result still waiting", msgs)
	}
	r.tick()
	w.call("next", nil)
	next := w.take()
	evidence := next["context"].([]any)[0].(obj)
	if evidence["task"] != first["task"] || evidence["ref"] != ref || evidence["result_path"] == nil {
		t.Fatal(next)
	}
	if body, err := os.ReadFile(evidence["result_path"].(string)); err != nil || string(body) != "found" {
		t.Fatal(err, string(body))
	}
}

func TestAcknowledgmentAfterIntegrationClearsFinalNotice(t *testing.T) {
	r, h, _ := setup(t)
	job := r.call("delegate", obj{"agent": "pi", "mode": "write", "task": "edit", "review": true, "plan_ref": r.approved("plan")})
	r.tick()
	w := assignedWriter(r, h.launches[0])
	result := w.call("complete", obj{"summary": "ready"})
	ack := obj{"batch": job["batch"], "ref": result["ref"]}
	r.call("ack", ack)
	if r.take()["type"] != "task.review" {
		t.Fatal("ack swallowed a request for approval")
	}
	r.call("accept", obj{"task": job["task"]})
	r.tick()
	r.call("ack", ack)
	if got := events(r.call("receive", nil)); len(got) != 0 {
		t.Fatal("final result still queued after ack", got)
	}
}

func TestCancelReviewWithdrawsQueuedNotice(t *testing.T) {
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			r, h, _ := setup(t)
			job := r.call("delegate", obj{"agent": "pi", "mode": mode, "task": "work", "review": true, "plan_ref": r.approved("plan")})
			r.tick()
			w := assignedWriter(r, h.launches[0])
			result := w.call("complete", obj{"summary": "ready"})
			r.call("cancel", obj{"task": job["task"]})
			if got := events(r.call("receive", nil)); len(got) != 0 {
				t.Fatal("stale notification after cancellation", got)
			}
			if got := r.call("read", obj{"ref": result["ref"]}); got["text"] != "ready" {
				t.Fatal("lost review history", got)
			}
		})
	}
}

func TestBoundTaskReassignment(t *testing.T) {
	r, h, _ := setup(t)
	draft := func(title string) any {
		d := r.call("plan.prepare", nil)
		for name, body := range map[string]string{"plan.md": "global", "tasks/check.md": `---
key: check
title: ` + title + `
---
verify`} {
			if err := os.WriteFile(filepath.Join(d["directory"].(string), name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return d["draft_id"]
	}
	ref := r.call("plan.create", obj{"draft_id": draft("First")})["plan_ref"]
	j := r.call("delegate", obj{"plan_ref": ref, "agent": "pi", "tasks": []obj{{"key": "check"}}})
	r.tick()
	w := r.worker(h.launches[0])
	old := w.take()
	for _, raw := range old["required"].([]any) {
		readFullPlan(w, raw.(obj)["ref"])
	}
	d := w.call("result.prepare", nil)
	if err := os.WriteFile(d["path"].(string), []byte("outdated"), 0600); err != nil {
		t.Fatal(err)
	}
	v := r.call("plan.revise", obj{"plan_ref": ref, "draft_id": draft("Second")})["plan_ref"]
	r.call("plan.approve", obj{"plan_ref": v})
	r.call("plan.apply", obj{"task": j["task"], "plan_ref": v})
	m := w.take()
	if m["title"] != "Second" || m["plan_read_required"] != true {
		t.Fatal(m)
	}
	for _, raw := range m["required"].([]any) {
		readFullPlan(w, raw.(obj)["ref"])
	}
	w.bad("complete", obj{"summary": "wrong plan", "result_ref": d["result_ref"]})
	w.call("complete", obj{"delivery": m["id"], "summary": "updated"})
}

func TestOwnerActionsWithdrawObsoleteNotices(t *testing.T) {
	for _, action := range []string{"accept", "retry"} {
		t.Run(action, func(t *testing.T) {
			r, h, _ := setup(t)
			job := r.call("delegate", obj{"agent": "pi", "mode": "write", "task": "edit", "review": true, "plan_ref": r.approved("plan")})
			r.tick()
			w := assignedWriter(r, h.launches[0])
			if action == "accept" {
				w.call("complete", obj{"summary": "ready"})
			} else {
				w.call("block", obj{"text": "missing input"})
			}
			r.call(action, obj{"task": job["task"]})
			r.tick()
			got := events(r.call("receive", nil))
			if action == "accept" && len(got) == 1 && got[0].(obj)["type"] == "task.result" || action == "retry" && len(got) == 0 {
				return
			}
			t.Fatal("obsolete notification after owner action", got)
		})
	}
}

func TestResultSnapshotRecoveryAndRevision(t *testing.T) {
	r, h, db := setup(t)
	job := r.call("delegate", obj{"agent": "pi", "task": "check"})
	r.tick()
	w := r.worker(h.launches[0])
	msg := w.take()
	resultPath := filepath.Join(filepath.Dir(db), "results", job["team"].(string), job["task"].(string), msg["execution"].(string), "result.md")
	if err := os.MkdirAll(filepath.Dir(resultPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resultPath, []byte("interrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	ref := w.call("complete", obj{"summary": "first"})["ref"]
	if got := readFullPlan(r, ref); got != "first" {
		t.Fatal(got)
	}
	old, err := filepath.Glob(resultPath + ".uncommitted-*")
	if err != nil || len(old) != 1 {
		t.Fatal(old, err)
	}
	r.call("ack", obj{"batch": job["batch"], "ref": ref})
	second := r.call("publish", obj{"task": job["task"], "text": "second"})["ref"]
	if readFullPlan(r, second) != "second" || readFullPlan(r, ref) != "first" {
		t.Fatal("result mutation")
	}
	r.bad("ack", obj{"batch": job["batch"], "ref": ref})
	if err := os.WriteFile(resultPath, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	r.bad("read", obj{"ref": ref})
}

func TestWorkerResultDraftScope(t *testing.T) {
	r, a, b, _ := pair(t)
	r.bad("result.prepare", nil)
	d := a.call("result.prepare", nil)
	if err := os.WriteFile(d["path"].(string), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	b.bad("complete", obj{"summary": "wrong", "result_ref": d["result_ref"]})
	a.call("complete", obj{"summary": "correct", "result_ref": d["result_ref"]})
}

func TestAssignmentChecksSnapshotIntegrity(t *testing.T) {
	r, h, _ := setup(t)
	r.call("delegate", obj{"agent": "pi", "task": "verify"})
	r.tick()
	w := r.worker(h.launches[0])
	msg := w.take()
	path := msg["assignment"].(obj)["path"].(string)
	if err := os.WriteFile(path, []byte("new work"), 0600); err != nil {
		t.Fatal(err)
	}
	w.bad("complete", obj{"summary": "wrong task"})
}
