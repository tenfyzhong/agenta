package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (c *e2eClient) git(args ...string) string {
	c.t.Helper()
	cmd := exec.CommandContext(c.ctx, "git", args...)
	cmd.Dir, cmd.Env = c.dir, c.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (c *e2eClient) write(name, body string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(body+"\n"), 0600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *e2eClient) commit(name, body string) {
	c.t.Helper()
	c.write(name, body)
	c.git("add", name)
	c.git("commit", "-s", "-m", "Update "+name)
}

func (c *e2eClient) repository() string {
	c.git("init", "--template=", "-b", "main")
	c.commit("tracked", "baseline")
	c.reject("delegate", fields{"agent": "pi", "mode": "write", "plan_ref": c.approved("change"), "task": "edit"}, "working branch")
	c.git("switch", "-c", "feature")
	return c.git("rev-parse", "HEAD")
}

func testE2EReadBaseline(r *e2eClient) {
	r.repository()
	r.write("tracked", "user edit")
	job := r.delegate("pi")
	w := r.launch("pi")
	w.take("task.assign", job["task"])
	w.write("tracked", "worker edit")
	w.reject("complete", fields{"summary": "changed"}, "read baseline")
	w.write("tracked", "user edit")
	w.complete("unchanged")
	r.take("task.result", job["task"])
	if !strings.Contains(r.git("diff"), "+user edit") {
		r.t.Fatal("original edit lost")
	}
}

func (r *e2eClient) writer(review bool) (fields, *e2eClient) {
	r.t.Helper()
	job := r.call("delegate", fields{"agent": "pi", "title": "Edit Fixture", "task": "edit", "mode": "write", "plan_ref": r.approved("Edit tracked files"), "review": review})
	w := r.launch("pi")
	if w.dir == r.dir {
		r.t.Fatal("write task shared root checkout")
	}
	w.take("task.assign", job["task"])
	w.full(job["plan_ref"], "Edit tracked files")
	return job, w
}

func testE2EWriteReview(r *e2eClient) {
	base := r.repository()
	job, w := r.writer(true)
	task := fields{"task": job["task"]}
	w.reject("complete", fields{"summary": "empty"}, "exactly one commit")
	w.write("tracked", "reviewed")
	w.git("add", "tracked")
	w.git("commit", "-m", "Missing sign-off")
	w.reject("complete", fields{"summary": "unsigned"}, "Signed-off-by")
	w.git("commit", "--amend", "-s", "--no-edit")
	w.check(w.complete("verified"), fields{"status": "review"})
	r.take("task.review", job["task"])
	r.reject("integrate", task, "accept reviewed")
	if r.git("rev-parse", "HEAD") != base {
		r.t.Fatal("published before review")
	}
	r.write("tracked", "uncommitted")
	r.call("accept", task)
	r.take("task.integration_blocked", job["task"])
	if r.git("rev-parse", "HEAD") != base || !strings.Contains(r.git("diff"), "+uncommitted") {
		r.t.Fatal("dirty target overwritten")
	}
	r.git("restore", "tracked")
	r.call("integrate", task)
	result := r.take("task.result", job["task"])
	r.check(result, fields{"applied_commit": r.git("rev-parse", "HEAD"), "task_state": "done"})
	r.call("integrate", task)
	if r.git("show", "HEAD:tracked") != "reviewed" || r.git("rev-parse", "HEAD^") != base {
		r.t.Fatal("wrong or repeated integration")
	}
	r.empty()
}

func testE2EParallelWrites(r *e2eClient) {
	base := r.repository()
	batch := r.call("delegate", fields{"agent": "pi", "count": 2, "mode": "write", "plan_ref": r.approved("Add files"), "tasks": []fields{
		{"key": "left", "task": "left"}, {"key": "right", "task": "right"},
		{"key": "join", "task": "combine", "depends_on": []string{"left", "right"}},
	}})
	ids := batch["tasks"].(fields)
	workers := []*e2eClient{r.launch("pi"), r.launch("pi")}
	if workers[0].dir == workers[1].dir {
		r.t.Fatal("parallel writers shared a checkout")
	}
	for i, w := range workers {
		event := w.take("task.assign", nil)
		key := event["text"].(string)
		w.check(event, fields{"task": ids[key]})
		w.full(batch["plan_ref"], "Add files")
		if i == 1 {
			// Force the first checkout to pick up its peer's applied commit.
			r.call("hold", fields{"agent": event["to"]})
		}
		w.commit(key, "added "+key)
		w.check(w.complete(key), fields{"status": "pending_integration"})
		if i == 0 {
			r.empty()
			r.check(r.read(ids["join"]), fields{"state": "waiting"})
			if r.git("rev-parse", "HEAD") != base {
				r.t.Fatal("partial integration")
			}
		}
	}
	applied := map[string]any{}
	for _, key := range []string{"left", "right"} {
		result := r.take("task.result", ids[key])
		applied[key] = result["applied_commit"]
		r.check(result, fields{"integration_head": r.git("rev-parse", "HEAD")})
		if r.git("show", "HEAD:"+key) != "added "+key {
			r.t.Fatal("missing " + key)
		}
	}
	if r.git("rev-parse", "HEAD~2") != base || r.git("rev-parse", "main") != base || r.git("status", "--porcelain") != "" {
		r.t.Fatal("write batch did not leave a clean linear feature branch")
	}
	joiner := workers[0]
	assignment := joiner.take("task.assign", ids["join"])
	inputs := assignment["context"].([]any)
	if len(inputs) != 2 || joiner.git("rev-parse", "HEAD") != r.git("rev-parse", "HEAD") {
		r.t.Fatal("downstream checkout missing the integration head")
	}
	for i, key := range []string{"left", "right"} {
		r.check(inputs[i].(fields), fields{"task": ids[key], "commit": applied[key], "summary": key})
		if joiner.git("show", "HEAD:"+key) != "added "+key {
			r.t.Fatal("downstream checkout missing " + key)
		}
	}
	joiner.commit("combined", "verified both inputs")
	joiner.call("complete", fields{"summary": "joined", "delivery": assignment["id"]})
	r.take("task.result", ids["join"])
	if r.git("show", "HEAD:combined") != "verified both inputs" || r.git("rev-parse", "HEAD~3") != base {
		r.t.Fatal("downstream commit not integrated")
	}
}

func testE2EConflict(r *e2eClient) {
	r.repository()
	job, w := r.writer(false)
	w.commit("tracked", "worker")
	r.commit("tracked", "parent")
	before := r.git("rev-parse", "HEAD")
	w.complete("ready")
	event := r.take("task.rebase_conflict", job["task"])
	conflict := event["conflict"].(fields)
	r.check(conflict, fields{"files": []any{"tracked"}, "commit": w.git("rev-parse", "HEAD")})
	if r.git("rev-parse", "HEAD") != before || r.git("status", "--porcelain") != "" {
		r.t.Fatal("conflict changed target")
	}
	resolution := *r
	resolution.dir = conflict["dir"].(string)
	if !strings.HasPrefix(resolution.dir, r.dir+"/.git/") {
		r.t.Fatal("conflict outside fixture")
	}
	resolution.write("tracked", "parent and worker")
	resolution.git("add", "tracked")
	r.call("integrate", fields{"task": job["task"]})
	next := r.one(r.call("receive", fields{"task": job["task"], "wait_ms": 10000}))
	r.check(next, fields{"type": "task.result", "task_state": "done"})
	if r.git("show", "HEAD:tracked") != "parent and worker" || r.git("rev-parse", "HEAD^") != before {
		r.t.Fatal("conflict resolution not applied")
	}
	if _, err := os.Stat(resolution.dir); !os.IsNotExist(err) {
		r.t.Fatal("conflict worktree not cleaned up")
	}
}

func (r *e2eClient) nestedWriters() (fields, *e2eClient, fields, *e2eClient) {
	r.repository()
	job, parent := r.writer(true)
	child := parent.call("delegate", fields{"agent": "omp", "title": "Nested Write", "task": "child", "mode": "write", "review": true})
	w := r.launch("omp")
	w.check(w.take("task.assign", child["task"]), fields{"plan_ref": job["plan_ref"]})
	w.full(job["plan_ref"], "Edit tracked files")
	parent.commit("parent", "parent")
	w.commit("child", "child")
	return job, parent, child, w
}

func testE2ENestedWrites(r *e2eClient) {
	job, parent, child, w := r.nestedWriters()
	parent.reject("complete", fields{"summary": "early"}, "wait for child writes")
	w.complete("child ready")
	parent.take("task.review", child["task"])
	parent.reject("complete", fields{"summary": "unreviewed"}, "wait for child writes")
	parent.call("accept", fields{"task": child["task"]})
	parent.complete("parent ready")
	r.take("task.review", job["task"])
	if r.git("rev-parse", "HEAD") != r.git("rev-parse", "main") {
		r.t.Fatal("premature nested integration")
	}
	r.call("accept", fields{"task": job["task"]})
	r.take("task.result", job["task"])
	r.check(r.read(child["task"]), fields{"state": "done", "integration_head": r.git("rev-parse", "HEAD")})
	if r.git("show", "HEAD:parent") != "parent" || r.git("show", "HEAD:child") != "child" {
		r.t.Fatal("lost nested write")
	}
}

func testE2ECancelTree(r *e2eClient) {
	job, parent, child, w := r.nestedWriters()
	r.call("cancel", fields{"task": job["task"]})
	parent.take("task.cancel", job["task"])
	w.take("task.cancel", child["task"])
	w.reject("complete", fields{"summary": "late"}, "no current delivery")
	r.check(r.read(child["task"]), fields{"state": "cancelled"})
	if r.git("rev-parse", "HEAD") != r.git("rev-parse", "main") {
		r.t.Fatal("published cancelled writes")
	}
	r.empty()
}

func coveragePlan(r *e2eClient) any {
	draft := r.call("plan.prepare", fields{})
	dir := draft["directory"].(string)
	for path, body := range map[string]string{
		"plan.md":                    "Update tracked file",
		"sources/request.md":         "Keep the tracked file",
		"sources/reference/audit.md": "Full audit",
		"tasks/api.md":               "---\nkey: api\ntitle: Edit Fixture\nchecks:\n  - {id: R1, source: request, requirement: Update file, acceptance: Inspect tracked content}\n---\nEdit tracked",
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	ref := r.call("plan.create", fields{"draft_id": draft["draft_id"]})["plan_ref"]
	r.call("plan.approve", fields{"plan_ref": ref})
	return ref
}

func confirmCoverage(c *e2eClient, m fields) {
	for _, d := range m["required"].([]any) {
		doc := d.(fields)
		c.call("read", fields{"view": "full", "ref": doc["ref"]})
	}
}

func testE2EReviewLoop(r *e2eClient) {
	base := r.repository()
	job := r.call("delegate", fields{"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": coveragePlan(r), "reviewer": fields{"agent": "omp"}, "review_loop": fields{"mode": "until_pass"}})
	w := r.launch("pi")
	var reviewer *e2eClient
	var feedback any
	for i, verdict := range []string{"gaps", "pass"} {
		m := w.take("task.assign", job["task"])
		confirmCoverage(w, m)
		w.call("plan.check", fields{"delivery": m["id"], "assessment": "checked"})
		if i == 0 {
			w.commit("tracked", "first")
		} else {
			w.check(m, fields{"feedback_ref": feedback})
			w.write("tracked", "corrected")
			w.git("commit", "-as", "--amend", "--no-edit")
		}
		head := w.git("rev-parse", "HEAD")
		w.call("complete", fields{"delivery": m["id"], "summary": "implemented", "evidence": fields{"R1": "verified"}})
		if i == 0 {
			reviewer = r.launch("omp")
		}
		a := reviewer.take("task.assign", nil)
		reviewer.check(a, fields{"review_commit": head, "review_base": base, "review_round": float64(i + 1)})
		confirmCoverage(reviewer, a)
		feedback = reviewer.call("complete", fields{"delivery": a["id"], "summary": "reviewed", "reviewed_commit": head, "verdict": verdict, "evidence": fields{"R1": "checked file"}})["ref"]
		if i == 0 {
			r.stop()
			r.empty()
			if r.git("rev-parse", "HEAD") != base {
				r.t.Fatal("integrated gaps")
			}
		}
	}
	r.take("task.result", job["task"])
	r.empty()
	if r.git("show", "HEAD:tracked") != "corrected" || r.git("rev-parse", "HEAD^") != base {
		r.t.Fatal("incorrect integration")
	}
}

func testE2ECoverageReview(r *e2eClient) {
	base := r.repository()
	ref := coveragePlan(r)
	job := r.call("delegate", fields{"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": ref})
	r.check(job, fields{"independent_review": true})
	w := r.launch("pi")
	m := w.take("task.assign", job["task"])
	if len(m["references"].(fields)) != 1 || len(m["required"].([]any)) != 3 {
		r.t.Fatal(m)
	}
	confirmCoverage(w, m)
	w.call("plan.check", fields{"delivery": m["id"], "assessment": "Inspected tracked path and original request"})
	w.commit("tracked", "covered")
	w.call("complete", fields{"summary": "implemented", "evidence": fields{"R1": "tracked updated"}})
	reviewer := r.launch("pi")
	audit := reviewer.take("task.assign", nil)
	reviewer.check(audit, fields{"mode": "read", "review_of": job["task"]})
	if r.git("rev-parse", "HEAD") != base {
		r.t.Fatal("unreviewed commit integrated")
	}
	if audit["references"] != nil || len(audit["required"].([]any)) != 5 {
		r.t.Fatal(audit)
	}
	confirmCoverage(reviewer, audit)
	reviewer.call("complete", fields{"summary": "reviewed", "verdict": "pass", "evidence": fields{"R1": "tracked content matches"}})
	r.take("task.result", audit["task"])
	r.take("task.result", job["task"])
	if r.git("show", "HEAD:tracked") != "covered" {
		r.t.Fatal("reviewed result missing")
	}
}
