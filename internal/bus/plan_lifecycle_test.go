package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func expectPlanProblem(t *testing.T, c client, method string, params obj, code string) {
	t.Helper()
	_, err := c.run(method, params)
	var problem struct {
		Error, Message string
		Instructions   []string
	}
	if err == nil || json.Unmarshal([]byte(err.Error()), &problem) != nil || problem.Error != code || problem.Message == "" || len(problem.Instructions) == 0 {
		t.Fatalf("%s should return actionable %s, got %v", method, code, err)
	}
}

func TestPlanDraftReviewAndAtomicWriteGate(t *testing.T) {
	root, host, db := setup(t)
	req := obj{"agent": "codex", "mode": "write", "count": 2, "tasks": []obj{{"key": "a", "task": "API"}, {"key": "b", "task": "UI"}}}
	expectPlanProblem(t, root, "delegate", req, "plan_required")
	root.tick()
	if _, err := os.Stat(filepath.Join(filepath.Dir(db), "plans")); !os.IsNotExist(err) {
		t.Fatalf("missing plan created files: %v", err)
	}
	retry := root
	retry.r.RequestID = "draft"
	args := obj{"plan": "# Shared contract"}
	draft := retry.call("plan.create", args)
	ref := draft["plan_ref"]
	if ref == nil || draft["plan_id"] == nil || draft["state"] != "draft" || draft["version"] != float64(1) || strings.Contains(asJSON(draft), "Shared contract") || retry.call("plan.create", args)["plan_ref"] != ref {
		t.Fatalf("expected one compact draft: %v", draft)
	}
	req["plan_ref"] = ref
	expectPlanProblem(t, root, "delegate", req, "plan_review_required")
	root.tick()
	team := root.call("read", obj{"ref": "team"})
	if len(host.launches) != 0 || team["tasks"] != nil || len(team["members"].([]any)) != 1 {
		t.Fatal("a rejected request reserved workers or work")
	}
	for _, bad := range []obj{{}, {"plan": " "}, {"plan": strings.Repeat("x", 65537)}, {"plan": "x", "state": "approved"}} {
		root.bad("plan.create", bad)
	}
	other := root
	other.r.Root = "stranger"
	for _, method := range []string{"plan.history", "plan.approve", "plan.revise"} {
		p := obj{"plan_ref": ref}
		if method == "plan.revise" {
			p["plan"] = "other"
		}
		other.bad(method, p)
	}
	approved := root.call("plan.approve", obj{"plan_ref": ref})
	if approved["state"] != "approved" || approved["approved_by"] != team["self"] || approved["plan_ref"] != ref {
		t.Fatalf("approval did not bind the root and revision: %v", approved)
	}
	batch := root.call("delegate", req)
	if batch["plan_ref"] != ref {
		t.Fatal(batch)
	}
	more := obj{"queue": batch["queue"], "task": "verify"}
	expectPlanProblem(t, root, "delegate", more, "plan_required")
	more["plan_ref"] = ref
	if got := root.call("delegate", more); got["plan_ref"] != ref {
		t.Fatal(got)
	}
	root.tick()
	if len(host.launches) != 2 {
		t.Fatal(host.launches)
	}
	for _, launch := range host.launches {
		w := root.worker(launch)
		m := w.take()
		if m["plan_ref"] != ref || m["plan_version"] != float64(1) || m["plan_read_required"] != true {
			t.Fatal(m)
		}
		w.bad("plan.approve", obj{"plan_ref": ref})
		w.bad("plan.revise", obj{"plan_ref": ref, "plan": "override"})
		w.bad("plan.create", obj{"plan": "new"})
		w.bad("delegate", obj{"mode": "write", "agent": "pi", "task": "bypass", "plan": "unauthorized"})
		w.call("read", obj{"ref": ref, "view": "full"})
		child := w.call("delegate", obj{"mode": "write", "agent": "pi", "task": "implement a detail"})
		if child["plan_ref"] != ref {
			t.Fatalf("subdelegation lost the plan: %v", child)
		}
	}
}

func TestPlanVersionPinningAndExplicitReassignment(t *testing.T) {
	root, host, db := setup(t)
	batch := root.call("delegate", obj{"mode": "write", "agent": "pi", "task": "run", "plan": "# One"})
	first := batch["plan_ref"].(string)
	task := batch["task"]
	next := root.call("delegate", obj{"queue": batch["queue"], "task": "queued", "plan_ref": first})
	root.tick()
	w := root.worker(host.launches[0])
	old := w.take()
	w.call("read", obj{"ref": first, "view": "full"})
	w.call("event", obj{"kind": "start", "turn": "original", "text": host.launches[0].Prompt})
	draft := root.call("plan.revise", obj{"plan_ref": first, "plan": "# Two"})
	second := draft["plan_ref"].(string)
	if first == second || draft["state"] != "draft" || draft["version"] != float64(2) {
		t.Fatal(draft)
	}
	root.bad("plan.revise", obj{"plan_ref": first, "plan": "stale"})
	root.bad("plan.approve", obj{"plan_ref": first})
	root.bad("plan.apply", obj{"task": task, "plan_ref": second})
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(db), "plans", host.launches[0].Team, draft["plan_id"].(string), "v2.md")); err != nil || string(data) != "# Two" {
		t.Fatalf("version file: %q, %v", data, err)
	}
	root.call("plan.approve", obj{"plan_ref": second})
	root.bad("delegate", obj{"queue": batch["queue"], "task": "stale", "plan_ref": first})
	w.bad("plan.apply", obj{"task": task, "plan_ref": second})
	for _, id := range []any{task, next["task"]} {
		if got := root.call("read", obj{"ref": id}); got["plan_ref"] != first {
			t.Fatalf("changed a pinned task: %v", got)
		}
	}
	child := w.call("delegate", obj{"agent": "pi", "mode": "write", "task": "continue the original plan"})
	if child["plan_ref"] != first {
		t.Fatal(child)
	}
	history := root.call("plan.history", obj{"plan_ref": first})["versions"].([]any)
	if len(history) != 2 || history[0].(obj)["state"] != "superseded" || history[1].(obj)["state"] != "approved" || history[1].(obj)["plan_id"] != history[0].(obj)["plan_id"] {
		t.Fatal(history)
	}
	if got := root.call("read", obj{"ref": first, "view": "full"}); got["text"] != "# One" || got["version"] != float64(1) {
		t.Fatal(got)
	}
	heads := root.call("plan.list", nil)["plans"].([]any)
	if len(heads) != 1 || heads[0].(obj)["plan_ref"] != second {
		t.Fatal(heads)
	}
	for _, id := range []any{task, next["task"]} {
		root.call("plan.apply", obj{"task": id, "plan_ref": second})
		if got := root.call("read", obj{"ref": id}); got["plan_ref"] != second {
			t.Fatal(got)
		}
	}
	if got := w.call("event", obj{"kind": "stop", "turn": "original", "text": "old output"}); got["status"] != "ok" {
		t.Fatalf("old turn published: %v", got)
	}
	w.bad("complete", obj{"text": "old output"})
	msg := w.take()
	if msg["id"] == old["id"] || msg["plan_ref"] != second || msg["plan_read_required"] != true {
		t.Fatal(msg)
	}
	w.bad("complete", obj{"text": "unread"})
	w.call("read", obj{"ref": second, "view": "full"})
	w.bad("complete", obj{"text": "still waiting on the delegated write"})
	w.call("cancel", obj{"task": child["task"]})
	w.call("complete", obj{"text": "followed v2"})
	root.bad("plan.apply", obj{"task": task, "plan_ref": first})
}

func TestPlanHistoryPaginationAndIntegrity(t *testing.T) {
	root, _, db := setup(t)
	p := root.call("plan.create", obj{"plan": "start"})
	for i := 2; i <= 24; i++ {
		p = root.call("plan.revise", obj{"plan_ref": p["plan_ref"], "plan": fmt.Sprintf("# %d", i)})
	}
	args := obj{"plan_ref": p["plan_ref"]}
	page := root.call("plan.history", args)
	if page["cursor"] == nil || len(page["versions"].([]any)) == 0 {
		t.Fatal(page)
	}
	args["after"] = page["cursor"]
	last := root.call("plan.history", args)
	if len(page["versions"].([]any))+len(last["versions"].([]any)) != 24 || last["cursor"] != nil {
		t.Fatal(last)
	}
	root.bad("plan.list", obj{"after": -1})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	path := filepath.Join(filepath.Dir(db), "plans", team, p["plan_id"].(string), "v24.md")
	if err := os.WriteFile(path, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	root.bad("plan.approve", obj{"plan_ref": p["plan_ref"]})
	root.bad("plan.revise", obj{"plan_ref": p["plan_ref"], "plan": "# replaced"})
}

func TestLegacyPlanSnapshotsRetainTheirReferences(t *testing.T) {
	r, _, _ := setup(t)
	first := r.call("delegate", obj{"agent": "pi", "task": "inspect", "plan": "old"})["plan_ref"]
	// The previous release stored only the reference-to-digest map.
	if _, err := r.b.db.Exec("UPDATE teams SET state=CAST(json_remove(state, '$.PlanVersions') AS BLOB)"); err != nil {
		t.Fatal(err)
	}
	if got := r.call("read", obj{"ref": first, "view": "full"}); got["text"] != "old" || got["version"] != float64(1) || got["state"] != "draft" {
		t.Fatal(got)
	}
	r.call("plan.approve", obj{"plan_ref": first})
	r.call("delegate", obj{"agent": "pi", "mode": "write", "task": "use old plan", "plan_ref": first})
}

func TestPlanRevisionRecoversUncommittedSnapshot(t *testing.T) {
	root, _, db := setup(t)
	p := root.call("plan.create", obj{"plan": "original"})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	dir := filepath.Join(filepath.Dir(db), "plans", team, p["plan_id"].(string))
	future := filepath.Join(dir, "v2.md")
	// Simulate interruption after flushing Markdown but before committing SQLite.
	if err := os.WriteFile(future, []byte("unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	args := obj{"plan_ref": p["plan_ref"], "plan": "replacement"}
	next := root.call("plan.revise", args)
	if readFullPlan(root, next["plan_ref"]) != "replacement" || readFullPlan(root, p["plan_ref"]) != "original" {
		t.Fatal("revision failed to preserve both versions")
	}
	found, err := filepath.Glob(future + ".uncommitted-*")
	if err != nil || len(found) != 1 {
		t.Fatalf("expected preserved orphan: %v, %v", found, err)
	}
	if body, err := os.ReadFile(found[0]); err != nil || string(body) != "unfinished" {
		t.Fatalf("unexpected orphan: %v, %v", body, err)
	}
	if err := os.Symlink(future, filepath.Join(dir, "v3.md")); err != nil {
		t.Fatal(err)
	}
	root.bad("plan.revise", obj{"plan_ref": next["plan_ref"], "plan": "symlink"})
	if readFullPlan(root, next["plan_ref"]) != "replacement" {
		t.Fatal("published plan was overwritten")
	}
}

func TestWritePlanValidatedAtDispatchAndCompletion(t *testing.T) {
	root, host, db := setup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan": "agreed"})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	file := filepath.Join(filepath.Dir(db), "plans", team, job["plan_id"].(string), "v1.md")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("changed")
	root.tick()
	if len(host.launches) != 0 {
		t.Fatal("launched against a changed plan")
	}
	if event := root.take(); event["type"] != "task.blocked" {
		t.Fatal(event)
	}
	write("agreed")
	root.call("retry", obj{"task": job["task"]})
	root.tick()
	w := root.worker(host.launches[0])
	w.take()
	readFullPlan(w, job["plan_ref"])
	write("changed again")
	w.bad("complete", obj{"text": "wrong version"})
	write("agreed")
	w.call("complete", obj{"text": "verified"})
}

func TestLegacyUnplannedWriteBlocksUntilAssigned(t *testing.T) {
	root, host, _ := setup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan": "agreed"})
	// An older service allowed this task into the queue with no plan.
	if _, err := root.b.db.Exec("UPDATE teams SET state=CAST(json_remove(state, '$.Tasks[0].PlanRef') AS BLOB)"); err != nil {
		t.Fatal(err)
	}
	root.tick()
	if len(host.launches) != 0 {
		t.Fatal("launched legacy task without a plan")
	}
	event := root.take()
	if event["type"] != "task.blocked" || !strings.Contains(asJSON(event), "plan_required") {
		t.Fatal(event)
	}
	root.call("plan.apply", obj{"task": job["task"], "plan_ref": job["plan_ref"]})
	root.call("retry", obj{"task": job["task"]})
	root.tick()
	if len(host.launches) != 1 {
		t.Fatal("no launch after recovery")
	}
}

func TestPlanChangeWaitsForNativeTurn(t *testing.T) {
	for _, end := range []string{"stop", "interrupt"} {
		t.Run(end, func(t *testing.T) {
			root, h, _ := setup(t)
			batch := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan": "old", "task": "implement"})
			root.tick()
			worker := root.worker(h.launches[0])
			worker.call("event", obj{"kind": "start", "turn": "old", "text": h.launches[0].Prompt})
			worker.take()
			v2 := root.call("plan.revise", obj{"plan_ref": batch["plan_ref"], "plan": "new"})
			root.call("plan.approve", obj{"plan_ref": v2["plan_ref"]})
			root.call("plan.apply", obj{"task": batch["task"], "plan_ref": v2["plan_ref"]})
			if end == "stop" && len(events(worker.call("receive", nil))) != 0 {
				t.Fatal("old turn received new assignment")
			}
			worker.call("event", obj{"kind": end, "turn": "old", "text": "stale reply"})
			next := worker.call("next", nil)
			if next["prompt"] == "" {
				t.Fatal("new delivery lost or stuck")
			}
			worker.call("event", obj{"kind": "start", "turn": "new", "text": next["prompt"]})
			if event := worker.take(); event["plan_ref"] != v2["plan_ref"] {
				t.Fatal(event)
			}
			readFullPlan(worker, v2["plan_ref"])
			result := worker.call("event", obj{"kind": "stop", "turn": "new", "text": "updated reply"})
			if result["status"] != "pending_integration" {
				t.Fatal(result)
			}
		})
	}
}

func TestUnreadNativeResultKeepsExecutionForRetry(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			root, host, _ := setup(t)
			batch := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan": "expected", "task": "write"})
			root.tick()
			w := root.worker(host.launches[0])
			w.call("event", obj{"kind": "start", "turn": "old", "text": host.launches[0].Prompt})
			first := w.take()
			w.call("event", obj{"kind": "stop", "turn": "old", "text": "already committed"})
			if event := root.take(); event["type"] != "task.blocked" {
				t.Fatal(event)
			}
			if retry {
				root.call("retry", obj{"task": batch["task"]})
				root.tick()
				if m := w.take(); m["execution"] != first["execution"] {
					t.Fatal("retry reset the Git verification base")
				}
			}
			readFullPlan(w, batch["plan_ref"])
			if got := w.call("complete", obj{"text": "reviewed earlier commit"}); got["status"] != "pending_integration" {
				t.Fatal(got)
			}
		})
	}
}
