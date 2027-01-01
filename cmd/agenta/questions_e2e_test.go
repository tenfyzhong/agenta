package main

func testE2EQuestions(r *e2eClient) {
	job := r.delegate("pi")
	worker := r.launch("pi")
	first := worker.take("task.assign", job["task"])
	ask := worker.call("send", fields{
		"kind": "decision", "text": "Choose the protocol version", "pause": fields{"delivery": first["id"]},
	})
	r.check(r.read(job["task"]), fields{"state": "waiting_reply", "awaiting_reply": ask["id"]})
	r.take("decision.request", job["task"])
	worker.check(worker.call("question.status", fields{"ref": ask["id"]}), fields{"status": "awaiting_reply"})
	r.call("hold", fields{"agent": job["agent"]})
	r.check(r.call("handback", fields{"agent": job["agent"]}), fields{"held": false, "taken_over": false})
	answer := r.call("question.resolve", fields{"ref": ask["id"], "text": "Use version 2."})
	continuation := worker.take("task.assign", job["task"])
	worker.check(continuation, fields{"execution": first["execution"], "reply_ref": answer["reply"]})
	worker.full(answer["reply"], "Use version 2.")
	worker.reject("complete", fields{"delivery": first["id"], "summary": "Stale result"}, "current delivery")
	worker.call("complete", fields{"delivery": continuation["id"], "summary": "Selected version 2"})
	r.take("task.result", job["task"])
	r.check(r.call("question.status", fields{"ref": ask["id"]}), fields{"status": "resumed"})
}
