package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func expectCallProblem(t *testing.T, c client, method string, params obj, code string) {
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
	expectCallProblem(t, root, "delegate", req, "plan_required")
	root.tick()
	if _, err := os.Stat(filepath.Join(filepath.Dir(db), "plans")); !os.IsNotExist(err) {
		t.Fatalf("missing plan created files: %v", err)
	}
	retry := root
	retry.r.RequestID = "draft"
	args := obj{"draft_id": root.draft("# Shared contract")}
	draft := retry.call("plan.create", args)
	ref := draft["plan_ref"]
	if ref == nil || draft["plan_id"] == nil || draft["state"] != "draft" || draft["version"] != float64(1) || strings.Contains(asJSON(draft), "Shared contract") || retry.call("plan.create", args)["plan_ref"] != ref {
		t.Fatalf("expected one compact draft: %v", draft)
	}
	req["plan_ref"] = ref
	expectCallProblem(t, root, "delegate", req, "plan_review_required")
	root.tick()
	team := root.call("read", obj{"ref": "team"})
	if len(host.launches) != 0 || team["tasks"] != nil || len(team["members"].([]any)) != 1 {
		t.Fatal("a rejected request reserved workers or work")
	}
	for _, bad := range []obj{{}, {"draft_id": root.draft(" ")}, {"draft_id": root.draft("x"), "state": "approved"}} {
		root.bad("plan.create", bad)
	}
	other := root
	other.r.Root = "stranger"
	for _, method := range []string{"plan.history", "plan.approve", "plan.revise"} {
		p := obj{"plan_ref": ref}
		if method == "plan.revise" {
			p["draft_id"] = root.draft("other")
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
	expectCallProblem(t, root, "delegate", more, "plan_required")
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
		w.bad("plan.revise", obj{"plan_ref": ref, "draft_id": root.draft("override")})
		w.bad("plan.create", obj{"draft_id": root.draft("new")})
		w.bad("plan.prepare", nil)
		w.call("read", obj{"ref": ref, "view": "full"})
		child := w.call("delegate", obj{"mode": "write", "agent": "pi", "task": "implement a detail"})
		if child["plan_ref"] != ref {
			t.Fatalf("subdelegation lost the plan: %v", child)
		}
	}
}

func TestPlanVersionPinningAndExplicitReassignment(t *testing.T) {
	root, host, db := setup(t)
	batch := root.call("delegate", obj{"mode": "write", "agent": "pi", "task": "run", "plan_ref": root.approved("# One")})
	first := batch["plan_ref"].(string)
	task := batch["task"]
	next := root.call("delegate", obj{"queue": batch["queue"], "task": "queued", "plan_ref": first})
	root.tick()
	w := root.worker(host.launches[0])
	old := w.take()
	w.call("read", obj{"ref": first, "view": "full"})
	w.call("event", obj{"kind": "start", "turn": "original", "text": host.launches[0].Prompt})
	draft := root.call("plan.revise", obj{"plan_ref": first, "draft_id": root.draft("# Two")})
	second := draft["plan_ref"].(string)
	if first == second || draft["state"] != "draft" || draft["version"] != float64(2) {
		t.Fatal(draft)
	}
	root.bad("plan.revise", obj{"plan_ref": first, "draft_id": root.draft("stale")})
	root.bad("plan.approve", obj{"plan_ref": first})
	root.bad("plan.apply", obj{"task": task, "plan_ref": second})
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(db), "plans", host.launches[0].Team, draft["plan_id"].(string), "v2", "plan.md")); err != nil || string(data) != "# Two" {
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
	w.bad("complete", obj{"summary": "old output", "delivery": old["id"]})
	msg := w.take()
	if msg["id"] == old["id"] || msg["plan_ref"] != second || msg["plan_read_required"] != true {
		t.Fatal(msg)
	}
	requireUnreadPlan(t, w, msg["id"])
	w.call("read", obj{"ref": second, "view": "full"})
	if _, err := w.run("complete", obj{"summary": "still waiting on the delegated write", "delivery": msg["id"]}); !errors.Is(err, errChildrenPending) {
		t.Fatalf("expected the child write to prevent completion, got %v", err)
	}
	w.call("cancel", obj{"task": child["task"]})
	w.call("complete", obj{"summary": "followed v2", "delivery": msg["id"]})
	root.bad("plan.apply", obj{"task": task, "plan_ref": first})
}

func TestPlanHistoryPaginationAndIntegrity(t *testing.T) {
	root, _, db := setup(t)
	p := root.call("plan.create", obj{"draft_id": root.draft("start")})
	for i := 2; i <= 24; i++ {
		p = root.call("plan.revise", obj{"plan_ref": p["plan_ref"], "draft_id": root.draft(fmt.Sprintf("# %d", i))})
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
	path := filepath.Join(filepath.Dir(db), "plans", team, p["plan_id"].(string), "v24", "plan.md")
	if err := os.WriteFile(path, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	root.bad("plan.approve", obj{"plan_ref": p["plan_ref"]})
	root.bad("plan.revise", obj{"plan_ref": p["plan_ref"], "draft_id": root.draft("# replaced")})
}

func TestPlanRevisionRecoversUncommittedSnapshot(t *testing.T) {
	root, _, db := setup(t)
	p := root.call("plan.create", obj{"draft_id": root.draft("original")})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	dir := filepath.Join(filepath.Dir(db), "plans", team, p["plan_id"].(string))
	future := filepath.Join(dir, "v2")
	// Simulate interruption after flushing Markdown but before committing SQLite.
	if err := os.Mkdir(future, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(future, "plan.md"), []byte("unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	args := obj{"plan_ref": p["plan_ref"], "draft_id": root.draft("replacement")}
	next := root.call("plan.revise", args)
	if readFullPlan(root, next["plan_ref"]) != "replacement" || readFullPlan(root, p["plan_ref"]) != "original" {
		t.Fatal("revision failed to preserve both versions")
	}
	found, err := filepath.Glob(future + ".uncommitted-*")
	if err != nil || len(found) != 1 {
		t.Fatalf("expected preserved orphan: %v, %v", found, err)
	}
	if body, err := os.ReadFile(filepath.Join(found[0], "plan.md")); err != nil || string(body) != "unfinished" {
		t.Fatalf("unexpected orphan: %v, %v", body, err)
	}
	if err := os.Symlink(future, filepath.Join(dir, "v3")); err != nil {
		t.Fatal(err)
	}
	root.bad("plan.revise", obj{"plan_ref": next["plan_ref"], "draft_id": root.draft("symlink")})
	if readFullPlan(root, next["plan_ref"]) != "replacement" {
		t.Fatal("published plan was overwritten")
	}
}

func TestWritePlanValidatedAtDispatchAndCompletion(t *testing.T) {
	root, host, db := setup(t)
	job := root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "implement", "plan_ref": root.approved("agreed")})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	file := filepath.Join(filepath.Dir(db), "plans", team, job["plan_id"].(string), "v1", "plan.md")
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
	w.bad("complete", obj{"summary": "wrong version"})
	write("agreed")
	w.call("complete", obj{"summary": "verified"})
}

func TestPlanChangeWaitsForNativeTurn(t *testing.T) {
	for _, end := range []string{"stop", "interrupt"} {
		t.Run(end, func(t *testing.T) {
			root, h, _ := setup(t)
			batch := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": root.approved("old"), "task": "implement"})
			root.tick()
			worker := root.worker(h.launches[0])
			worker.call("event", obj{"kind": "start", "turn": "old", "text": h.launches[0].Prompt})
			worker.take()
			v2 := root.call("plan.revise", obj{"plan_ref": batch["plan_ref"], "draft_id": root.draft("new")})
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
			batch := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": root.approved("expected"), "task": "write"})
			root.tick()
			w := root.worker(host.launches[0])
			w.call("event", obj{"kind": "start", "turn": "old", "text": host.launches[0].Prompt})
			first := w.take()
			current := first
			w.call("event", obj{"kind": "stop", "turn": "old", "text": "already committed"})
			if event := root.take(); event["type"] != "task.blocked" {
				t.Fatal(event)
			}
			if retry {
				root.call("retry", obj{"task": batch["task"]})
				root.tick()
				current = w.take()
				if current["execution"] != first["execution"] {
					t.Fatal("retry reset the Git verification base")
				}
			}
			readFullPlan(w, batch["plan_ref"])
			if got := w.call("complete", obj{"summary": "reviewed earlier commit", "delivery": current["id"]}); got["status"] != "pending_integration" {
				t.Fatal(got)
			}
		})
	}
}
