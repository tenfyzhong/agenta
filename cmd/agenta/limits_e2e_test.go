package main

func testE2ELimits(r *e2eClient) {
	r.call("budget.set", fields{"max_assignments": 1, "seconds": 3600, "max_cost_micros": 500})
	job := r.delegate("pi")
	w := r.launch("pi")
	d := w.take("task.assign", job["task"])
	w.call("usage.report", fields{"delivery": d["id"], "cost_micros": 500, "input_tokens": 120})
	w.complete("finished")
	r.take("task.result", job["task"])
	next := r.delegate("pi")
	r.take("budget.exhausted", nil)
	r.check(r.read(next["task"]), fields{"state": "waiting"})
	r.check(r.call("budget.status", fields{}), fields{"assignments": float64(1), "reported_cost_micros": float64(500)})
	r.call("budget.set", fields{"clear": true})
	w = r.launch("pi")
	w.take("task.assign", next["task"])
	w.complete("resumed")
	r.take("task.result", next["task"])
}

func testE2EJointVerification(r *e2eClient) {
	base := r.repository()
	r.call("integration.policy", fields{"require_verification": true})
	job, w := r.writer(false)
	w.commit("new", "joint")
	w.complete("ready")
	notice := r.take("task.integration_blocked", job["task"])
	check := r.read(job["task"])["verification_gate"].(fields)
	if r.git("rev-parse", "HEAD") != base || check["head"] == "" || check["dir"] == "" {
		r.t.Fatal("target advanced without verification", check)
	}
	input := fields{"batch": notice["integration_batch"], "head": check["head"], "verdict": "fail", "evidence": "failing test"}
	r.call("integration.verify", input)
	if r.git("rev-parse", "HEAD") != base {
		r.t.Fatal("failed verification advanced target")
	}
	input["verdict"], input["evidence"] = "pass", "suite passed"
	r.call("integration.verify", input)
	r.take("task.result", job["task"])
	if r.git("rev-parse", "HEAD") != check["head"] {
		r.t.Fatal("verification did not publish exact candidate")
	}
}
