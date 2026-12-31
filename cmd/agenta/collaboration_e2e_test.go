package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/bus"
)

func TestCollaborationEndToEnd(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "agenta")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build agenta: %v\n%s", err, out)
	}
	// Only compare the catalog on a full run. Developers can still select
	// an individual scenario with go test -run.
	called := map[string]bool{}

	scheduled, ran := 0, 0
	run := func(name string, scenario func(*e2eClient)) {
		scheduled++
		t.Run(name, func(t *testing.T) {
			ran++
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			t.Cleanup(cancel)
			root := newE2ETeam(t, ctx, binary)
			root.called = called
			if ran == 1 {
				root.call("help", fields{})
			}
			scenario(root)
		})
	}
	for _, agent := range fixtureAgents {
		run("provider/"+agent, func(root *e2eClient) {
			job := root.delegate(agent)
			worker := root.launch(agent)
			worker.reject("complete", fields{"summary": "too early"}, "read the current delivery")
			msg := worker.take("task.assign", job["task"])
			root.check(msg, fields{"mode": "read", "text": "Inspect files", "to": job["agent"]})
			worker.complete("verified")
			root.check(root.take("task.result", job["task"]), fields{"from": job["agent"], "text": "verified", "task_state": "done"})
			root.empty()
		})
	}
	run("validation", testE2EValidation)
	run("messages", testE2EMessages)
	run("queue", testE2EQueue)
	for _, method := range []string{"complete", "block", "fail"} {
		run("reportDelivery/"+method, func(root *e2eClient) {
			testE2EReportDelivery(root, method)
		})
	}
	run("dependencies", testE2EDependencies)
	run("plans", testE2EPlans)
	run("nested", testE2ENested)
	run("restart", testE2ERestart)
	run("offlineRetry", testE2EOffline)
	run("codexThread", testE2ECodexThread)
	run("claudeSession", testE2EClaudeSession)
	run("hookRetry", testE2EHookRetry)
	run("dashboard", testE2EDashboard)
	run("readBaseline", testE2EReadBaseline)
	run("writeReview", testE2EWriteReview)
	run("coverageReview", testE2ECoverageReview)
	run("reviewLoop", testE2EReviewLoop)
	run("parallelWrites", testE2EParallelWrites)
	run("conflict", testE2EConflict)
	run("nestedWrites", testE2ENestedWrites)
	run("cancelTree", testE2ECancelTree)
	run("discussion", testE2EDiscussion)
	run("limits", testE2ELimits)
	run("jointVerification", testE2EJointVerification)
	run("branchReviews", testE2EBranchReviews)
	run("orchestration", testE2EOrchestration)
	run("sessions", testE2ESessions)
	run("transfer", testE2ETransfer)
	run("questions", testE2EQuestions)
	if ran == scheduled {
		for _, method := range bus.PublicMethods() {
			if !called[method] {
				t.Errorf("no successful E2E call for %s", method)
			}
		}
		t.Logf("covered %d public bus methods", len(called))
	}
}

func testE2EValidation(r *e2eClient) {
	r.check(r.call("help", fields{"topic": "delegate", "field": "tasks.depends_on"}), fields{"field": "tasks.depends_on"})
	r.reject("help", fields{"topic": "missing"}, "unknown help topic")
	r.reject("receive", fields{"wait_ms": 30001}, "wait_ms")
	r.reject("delegate", fields{"agent": "pi", "count": 7, "task": "capacity"}, "six workers")
	r.reject("delegate", fields{"agent": "pi", "tasks": []fields{
		{"key": "a", "task": "a", "depends_on": []string{"b"}},
		{"key": "b", "task": "b", "depends_on": []string{"a"}},
	}}, "cyclic dependencies")
	r.reject("delegate", fields{"agent": "pi", "tasks": []fields{{"key": "x", "task": "x", "depends_on": []string{"missing"}}}}, "unknown dependency")
	r.reject("delegate", fields{"worker": "missing", "task": "test"}, "worker_selection")
	r.reject("complete", fields{"summary": "spoof"}, "only a worker")
	r.reject("stop", fields{}, "reserved")
	team := r.read("team")
	if len(team["members"].([]any)) != 1 || team["tasks"] != nil {
		r.t.Fatalf("rejected calls mutated team: %v", team)
	}
	writeRexFixtureRole(r.t, r.dir)
	r.check(r.call("roles.list", fields{})["roles"].([]any)[0].(fields), fields{"name": rexIntegrationRole, "mode": "read"})
	r.check(r.call("workers.list", fields{})["workers"].([]any)[0].(fields), fields{"name": "dev", "model": rexIntegrationModel})
	r.reject("delegate", fields{"role": rexIntegrationRole, "mode": "write", "task": "test"}, "read-only")
	job := r.call("delegate", fields{"worker": "dev", "task": "inspect", "title": "Inspect"})
	w := r.launch("codex")
	w.take("task.assign", job["task"])
	r.reject("delegate", fields{"queue": job["queue"], "model": "changed", "task": "next"}, "queue settings")
	w.complete("done")
	r.take("task.result", job["task"])
}

func testE2EMessages(r *e2eClient) {
	aJob := r.delegate("pi")
	a := r.launch("pi")
	a.take("task.assign", aJob["task"])
	bJob := r.delegate("omp")
	b := r.launch("omp")
	b.take("task.assign", bJob["task"])
	ask := a.call("send", fields{"to": bJob["agent"], "task": aJob["task"], "text": "Which version?"})
	b.check(b.take("message.question", aJob["task"]), fields{"id": ask["id"], "from": aJob["agent"]})
	r.reject("send", fields{"reply_to": ask["id"], "text": "spoof"}, "invalid reply")
	reply := b.call("send", fields{"reply_to": ask["id"], "text": "v2"})
	a.check(a.take("message.reply", aJob["task"]), fields{"id": reply["id"], "thread": ask["thread"], "reply_to": ask["id"]})
	if len(r.read(ask["thread"])["messages"].([]any)) != 2 {
		r.t.Fatal("parent cannot inspect task discussion")
	}
	decision := a.call("send", fields{"kind": "decision", "text": "Approve?"})
	r.check(r.take("decision.request", nil), fields{"id": decision["id"]})
	r.call("send", fields{"reply_to": decision["id"], "text": "yes"})
	a.check(a.take("decision.response", nil), fields{"text": "yes", "thread": decision["thread"]})
	text := strings.Repeat("é", 5000)
	private := a.call("send", fields{"to": bJob["agent"], "kind": "note", "text": text})
	a.call("send", fields{"to": bJob["agent"], "kind": "note", "text": "next"})
	r.reject("read", fields{"ref": private["id"]}, "unknown reference")
	r.empty()
	page := b.call("receive", fields{"limit": 1, "from": aJob["agent"]})
	b.check(b.one(page), fields{"ref": private["id"], "type": "message.send"})
	b.full(private["id"], text)
	b.check(b.one(b.call("receive", fields{"after": page["cursor"]})), fields{"text": "next"})
	b.empty()
	a.complete("first")
	b.complete("second")
	r.take("task.result", bJob["task"])
	r.take("task.result", aJob["task"])
	r.empty()
}

func testE2EQueue(r *e2eClient) {
	first := r.delegate("pi")
	w := r.launch("pi")
	assignment := w.take("task.assign", first["task"])
	next := r.call("delegate", fields{"queue": first["queue"], "task": "second"})
	task := fields{"task": next["task"]}
	r.check(r.call("pause", task), fields{"state": "paused"})
	for _, step := range []struct{ method, state string }{{"block", "blocked"}, {"fail", "failed"}} {
		w.call(step.method, fields{"text": "retry me", "delivery": assignment["id"]})
		r.check(r.take("task."+step.state, first["task"]), fields{"text": "retry me"})
		r.check(r.read(first["task"]), fields{"state": step.state})
		r.call("retry", fields{"task": first["task"]})
		assignment = w.take("task.assign", first["task"])
	}
	w.call("complete", fields{"summary": "recovered", "delivery": assignment["id"]})
	r.take("task.result", first["task"])
	r.check(r.call("hold", fields{"agent": first["agent"]}), fields{"held": true})
	r.call("resume", task)
	w.empty()
	r.check(r.read(next["task"]), fields{"state": "waiting"})
	r.call("release", fields{"agent": first["agent"]})
	w.check(w.take("task.assign", next["task"]), fields{"text": "second"})
	r.check(r.call("cancel", task), fields{"state": "cancelled"})
	w.take("task.cancel", next["task"])
	w.reject("complete", fields{"summary": "late"}, "no current delivery")
	r.reject("retry", task, "blocked or failed")
	r.empty()
}

func testE2EReportDelivery(r *e2eClient, method string) {
	first := r.delegate("pi")
	worker := r.launch("pi")
	old := worker.take("task.assign", first["task"])
	second := r.call("delegate", fields{"queue": first["queue"], "task": "second"})
	worker.complete("first result")
	r.take("task.result", first["task"])
	current := worker.take("task.assign", second["task"])
	params := fields{"text": "test blocker"}
	state, event := "blocked", "task.blocked"
	switch method {
	case "complete":
		params = fields{"summary": "second result"}
		state, event = "done", "task.result"
	case "fail":
		state, event = "failed", "task.failed"
	}
	worker.reject(method, params, "delivery")
	params["delivery"] = old["id"]
	worker.reject(method, params, "delivery")
	r.check(r.read(second["task"]), fields{"state": "running"})
	r.empty()
	params["delivery"] = current["id"]
	worker.call(method, params)
	r.check(r.read(second["task"]), fields{"state": state})
	r.take(event, second["task"])
}

func testE2EDependencies(r *e2eClient) {
	batch := r.call("delegate", fields{"agent": "pi", "tasks": []fields{
		{"key": "low", "task": "later"},
		{"key": "high", "task": "first", "priority": 5},
		{"key": "join", "task": "last", "priority": 10, "depends_on": []string{"low", "high"}},
	}})
	ids := batch["tasks"].(fields)
	w := r.launch("pi")
	w.take("task.assign", ids["high"])
	w.complete("high result")
	r.take("task.result", ids["high"])
	low := w.take("task.assign", ids["low"])
	r.check(r.read(ids["join"]), fields{"state": "waiting"})
	w.call("complete", fields{"summary": "low result", "delivery": low["id"]})
	r.take("task.result", ids["low"])
	join := w.take("task.assign", ids["join"])
	if len(join["context"].([]any)) != 2 {
		r.t.Fatal("missing prerequisite results")
	}
	r.call("publish", fields{"task": ids["low"], "text": "revised input"})
	r.take("task.blocked", ids["join"])
	w.check(w.take("context.updated", ids["join"]), fields{"text": "revised input"})
	w.reject("complete", fields{"summary": "stale", "delivery": join["id"]}, "dependency changed")
	r.call("refresh", fields{"task": ids["join"]})
	updated := r.read(ids["join"])
	r.check(updated, fields{"hold": false})
	r.check(updated["context"].([]any)[0].(fields), fields{"summary": "revised input"})
	w.call("complete", fields{"summary": "merged", "delivery": join["id"]})
	r.take("task.result", ids["join"])
}

func testE2EPlans(r *e2eClient) {
	first := r.call("plan.create", fields{"draft_id": r.draft("version one")})["plan_ref"]
	r.call("plan.approve", fields{"plan_ref": first})
	job := r.call("delegate", fields{"agent": "pi", "task": "read", "plan_ref": first})
	w := r.launch("pi")
	old := w.take("task.assign", job["task"])
	stale := w.call("result.prepare", fields{})
	if err := os.WriteFile(stale["path"].(string), []byte("Previous delivery report"), 0600); err != nil {
		r.t.Fatal(err)
	}
	body := strings.Repeat("é", 5000)
	second := r.call("plan.revise", fields{"plan_ref": first, "draft_id": r.draft(body)})["plan_ref"]
	apply := fields{"task": job["task"], "plan_ref": second}
	r.reject("plan.apply", apply, "plan_review_required")
	w.reject("plan.approve", fields{"plan_ref": second}, "only the team root")
	r.call("plan.approve", fields{"plan_ref": second})
	r.check(r.read(job["task"]), fields{"plan_ref": first})
	r.reject("delegate", fields{"agent": "pi", "task": "old", "mode": "write", "plan_ref": first}, "plan_superseded")
	r.call("plan.apply", apply)
	msg := w.take("task.assign", job["task"])
	w.check(msg, fields{"plan_ref": second, "plan_read_required": true, "execution": old["execution"]})
	if msg["id"] == old["id"] {
		r.t.Fatal("old assignment was reused")
	}
	w.call("read", fields{"ref": second, "view": "full", "after": 4096})
	w.reject("complete", fields{"summary": "skipped page", "delivery": msg["id"]}, "plan_read_required")
	w.full(second, body)
	w.call("plan.confirm", fields{"ref": second, "digest": msg["required"].([]any)[0].(fields)["digest"]})
	w.reject("complete", fields{"summary": "stale draft", "result_ref": stale["result_ref"]}, "does not match")
	d := w.call("result.prepare", fields{})
	if err := os.WriteFile(d["path"].(string), []byte(body), 0600); err != nil {
		r.t.Fatal(err)
	}
	w.call("complete", fields{"summary": "ready", "result_ref": d["result_ref"]})
	r.call("collect", fields{"batch": job["batch"]})
	result := r.take("task.result", job["task"])
	r.call("ack", fields{"batch": job["batch"], "ref": d["result_ref"]})
	r.full(result["ref"], body)
	r.check(r.call("plan.list", fields{})["plans"].([]any)[0].(fields), fields{"plan_ref": second})
	versions := r.call("plan.history", fields{"plan_ref": first})["versions"].([]any)
	r.check(versions[0].(fields), fields{"state": "superseded"})
	r.check(versions[1].(fields), fields{"state": "approved"})
}

func testE2ENested(r *e2eClient) {
	job := r.delegate("claude")
	w := r.launch("claude")
	w.take("task.assign", job["task"])
	w.reject("delegate", fields{"agent": "pi", "title": "Write", "task": "write", "mode": "write"}, "read-only")
	child := w.delegate("pi")
	c := r.launch("pi")
	c.take("task.assign", child["task"])
	c.reject("delegate", fields{"agent": "omp", "title": "Extra", "task": "too deep"}, "depth exceeded")
	c.reject("cancel", fields{"task": job["task"]}, "delegating parent")
	r.reject("cancel", fields{"task": child["task"]}, "delegating parent")
	c.complete("child evidence")
	w.check(w.take("task.result", child["task"]), fields{"text": "child evidence"})
	r.empty()
	w.complete("parent evidence")
	r.take("task.result", job["task"])
}

func testE2ERestart(r *e2eClient) {
	job := r.delegate("pi")
	w := r.launch("pi")
	w.take("task.assign", job["task"])
	request := *r
	request.env = append(r.env, "AGENTA_REQUEST_ID=stable")
	params := fields{"to": job["agent"], "text": "retained", "kind": "note"}
	sent := request.call("send", params)
	r.stop()
	request.check(request.call("send", params), sent)
	params["text"] = "different"
	request.reject("send", params, "request ID already used")
	w.check(w.take("message.send", nil), fields{"id": sent["id"]})
	w.empty()
	w.complete("after restart")
	r.stop()
	r.take("task.result", job["task"])
	r.stop()
	r.empty()
}

func testE2EOffline(r *e2eClient) {
	job := r.delegate("pi")
	w := r.launch("pi")
	first := w.take("task.assign", job["task"])
	w.closeWorker()
	r.check(r.take("task.blocked", job["task"]), fields{"text": "worker exit"})
	w.reject("read", fields{"ref": "self"}, "unknown worker identity")
	r.call("retry", fields{"task": job["task"]})
	replacement := r.launch("pi")
	second := replacement.take("task.assign", job["task"])
	if first["execution"] == second["execution"] || first["to"] != second["to"] {
		r.t.Fatal("retry did not start a new execution for the same worker")
	}
	replacement.complete("retried")
	r.take("task.result", job["task"])
}

func testE2ECodexThread(r *e2eClient) {
	const main = "11111111-2222-3333-4444-555555555555"
	const temporary = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	job := r.delegate("codex")
	w := r.launch("codex")
	w.env = append(w.env, "CODEX_THREAD_ID="+main)
	// A first-run hook review can leave the initial prompt unobserved.
	w.take("task.assign", job["task"])
	w.runHook("codex", fields{"hook_event_name": "SessionEnd", "session_id": temporary})
	r.empty()
	w.runHook("codex", fields{"hook_event_name": "Interrupt", "session_id": main})
	r.check(r.take("task.blocked", job["task"]), fields{"text": "worker interrupt"})
}

func testE2EClaudeSession(r *e2eClient) {
	const main = "11111111-2222-3333-4444-555555555555"
	const temporary = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	job := r.delegate("claude")
	w := r.launch("claude")
	w.env = append(w.env, "CLAUDE_CODE_SESSION_ID="+main)
	w.take("task.assign", job["task"])
	w.runHook("claude", fields{"hook_event_name": "SessionEnd", "session_id": temporary})
	w.runHook("claude", fields{"hook_event_name": "Stop", "session_id": temporary, "last_assistant_message": "unrelated result"})
	r.empty()
	w.runHook("claude", fields{"hook_event_name": "Stop", "session_id": main, "last_assistant_message": "verified result"})
	r.check(r.read(job["task"]), fields{"state": "done"})
	r.check(r.take("task.result", job["task"]), fields{"text": "verified result"})
}

func (w *e2eClient) runHook(provider string, payload fields) {
	w.t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.CommandContext(w.ctx, w.binary, "hook", provider)
	cmd.Dir, cmd.Env, cmd.Stdin = w.dir, w.env, strings.NewReader(string(data))
	if out, err := cmd.CombinedOutput(); err != nil {
		w.t.Fatalf("hook %s: %v %s", provider, err, out)
	}
}

func testE2EHookRetry(r *e2eClient) {
	job := r.call("delegate", fields{"agent": "pi", "task": "inspect", "plan_ref": r.approved("check input")})
	w := r.launch("pi")
	msg := w.take("task.assign", job["task"])
	hook := func(kind, turn, text string) {
		r.t.Helper()
		w.runHook("event", fields{"kind": kind, "turn": turn, "session": "fixture", "text": text})
	}
	hook("start", "initial", "Agenta delivery "+msg["id"].(string)+".")
	hook("stop", "initial", "unread plan")
	r.take("task.blocked", job["task"])
	r.check(r.read(job["task"]), fields{"state": "awaiting_plan"})
	r.call("retry", fields{"task": job["task"]})
	newMsg := w.take("task.assign", job["task"])
	w.check(newMsg, fields{"execution": msg["execution"]})
	hook("start", "retry", "Agenta delivery "+newMsg["id"].(string)+".")
	w.full(job["plan_ref"], "check input")
	hook("stop", "initial", "stale")
	r.empty()
	hook("stop", "retry", "verified")
	r.check(r.take("task.result", job["task"]), fields{"text": "verified"})
	hook("stop", "retry", "duplicate")
	r.empty()
}

func testE2EDashboard(r *e2eClient) {
	job := r.delegate("pi")
	w := r.launch("pi")
	w.take("task.assign", job["task"])
	team := r.read("self")["team"].(string)
	checkStatus := func(running, cancelled int) {
		r.t.Helper()
		s := dashboardFixtureStatus(r.t, r.ctx, r.binary, r.dir, r.env, team).Team
		if s.ID != team || s.Running != running || s.Cancelled != cancelled || s.Done != 0 {
			r.t.Fatalf("unexpected team status: %+v", s)
		}
	}
	checkStatus(1, 0)
	for _, args := range [][]string{{"status", "--all"}, {"dashboard", "--all"}, {"install", "all"}, {"uninstall", "all"}} {
		if out, err := w.command(args...); err == nil || !strings.Contains(string(out), "worker") {
			r.t.Fatalf("worker access to %v: %v %s", args, err, out)
		}
	}
	r.call("cancel", fields{"task": job["task"]})
	checkStatus(0, 1)
	if out, err := r.command("status", "--json"); err != nil || !strings.Contains(string(out), `"running":true`) {
		r.t.Fatalf("daemon status: %v %s", err, out)
	}
	if out, err := r.command("status", "--all", "--json"); err != nil || !strings.Contains(string(out), team) {
		r.t.Fatalf("team history: %v %s", err, out)
	}
}

func testE2EDiscussion(r *e2eClient) {
	started := r.call("discuss.start", fields{
		"team_title": "Protocol debate",
		"title":      "Cache Strategy Debate",
		"topic":      "Compare write-through and invalidation.",
		"mode":       "sequential",
		"max_rounds": 2,
		"participants": []fields{
			{"key": "arch", "agent": "pi", "focus": "Simplicity"},
			{"key": "backend", "agent": "omp", "focus": "Consistency"},
		},
	})
	discID := started["discussion"].(string)
	r.check(started, fields{"state": "running", "mode": "sequential"})

	confirmDocs := func(w *e2eClient, msg fields) {
		for _, raw := range msg["required"].([]any) {
			doc := raw.(fields)
			w.call("plan.confirm", fields{"ref": doc["ref"], "digest": doc["digest"]})
		}
	}

	// Round 1: arch -> backend.
	w1 := r.launch("pi")
	ev1 := w1.take("task.assign", nil)
	confirmDocs(w1, ev1)
	w1.call("complete", fields{"delivery": ev1["id"], "summary": "Write-through", "stance": "propose"})

	w2 := r.launch("omp")
	ev2 := w2.take("task.assign", nil)
	confirmDocs(w2, ev2)
	w2.call("complete", fields{"delivery": ev2["id"], "summary": "Check stale reads", "stance": "concerns"})

	// Round 2: both agree -> converged!
	ev3 := w1.take("task.assign", nil)
	confirmDocs(w1, ev3)
	w1.call("complete", fields{"delivery": ev3["id"], "summary": "Hybrid cache", "stance": "agree"})

	ev4 := w2.take("task.assign", nil)
	confirmDocs(w2, ev4)
	w2.call("complete", fields{"delivery": ev4["id"], "summary": "Agreed on hybrid", "stance": "agree"})

	r.check(r.take("discussion.converged", nil), fields{"task_state": "converged"})
	r.check(r.read(discID), fields{"state": "converged"})
	if len(r.call("discuss.list", fields{})["discussions"].([]any)) != 1 {
		r.t.Fatal("discuss.list missing discussion")
	}

	// Continue and then conclude early.
	cont := r.call("discuss.continue", fields{
		"discussion": discID,
		"guidance":   "Also verify cache key prefixing.",
		"rounds":     1,
	})
	r.check(cont, fields{"state": "running"})
	concluded := r.call("discuss.conclude", fields{"discussion": discID})
	r.check(concluded, fields{"state": "concluded"})

	// Start a second discussion and cancel it.
	second := r.call("discuss.start", fields{
		"title": "Cancel Debate",
		"topic": "Short debate to cancel",
		"participants": []fields{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "omp"},
		},
	})
	cancelled := r.call("discuss.cancel", fields{"discussion": second["discussion"]})
	r.check(cancelled, fields{"state": "cancelled"})
}
