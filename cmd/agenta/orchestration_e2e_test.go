package main

func testE2EOrchestration(r *e2eClient) {
	_ = r.repository()
	producer := r.call("delegate", fields{"agent": "pi", "task": "Publish an API contract"})
	source := r.launch("pi")
	assignment := source.take("task.assign", producer["task"])
	consumer := r.call("delegate", fields{"agent": "agy", "tasks": []fields{{
		"key": "client", "task": "Implement against the API", "depends_on": []any{producer["task"]},
	}}})
	r.check(r.call("task.update", fields{
		"task": consumer["task"], "expected_revision": 0, "depends_on": []string{}, "priority": 1,
		"artifact_inputs": []fields{{"task": producer["task"], "key": "contract"}},
	}), fields{"state": "waiting", "revision": float64(1)})
	publish := func(body string) fields {
		return source.call("artifact.publish", fields{
			"delivery": assignment["id"], "input_revision": assignment["input_revision"], "key": "contract", "text": body,
		})
	}
	first := publish("Contract v1")
	r.check(r.take("artifact.published", producer["task"]), fields{"ref": first["ref"]})
	client := r.launch("agy")
	received := client.take("task.assign", consumer["task"])
	r.check(received["context"].([]any)[0].(fields), fields{"ref": first["ref"], "artifact": "contract"})
	r.check(r.read(producer["task"]), fields{"state": "running"})

	second := publish("Contract v2")
	r.take("task.blocked", consumer["task"])
	client.reject("complete", fields{"delivery": received["id"], "summary": "Stale report"}, "dependency changed")
	r.call("refresh", fields{"task": consumer["task"]})
	refreshed := r.read(consumer["task"])["context"].([]any)[0].(fields)
	r.check(refreshed, fields{"ref": second["ref"], "artifact_version": float64(2)})
	client.call("complete", fields{"delivery": received["id"], "summary": "Verified against contract v2"})
	r.take("task.result", consumer["task"])
	source.call("complete", fields{"delivery": assignment["id"], "summary": "Contract delivered"})
	r.take("task.result", producer["task"])
}
