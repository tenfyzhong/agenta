package bus

import (
	"strings"
	"testing"
)

func TestUpdateQueuedTaskValidatesGraphAndRetainsOwner(t *testing.T) {
	root, host, _ := setup(t)
	first := root.call("delegate", obj{"agent": "pi", "task": "Investigate"})
	root.call("pause", obj{"task": first["task"]})
	second := root.call("delegate", obj{"agent": "agy", "tasks": []obj{
		{"key": "report", "task": "Report", "depends_on": []any{first["task"]}},
	}})
	root.bad("task.update", obj{"task": first["task"], "expected_revision": 0, "depends_on": []any{second["task"]}})
	root.bad("task.update", obj{"task": first["task"], "expected_revision": 0, "artifact_inputs": []obj{
		{"task": second["task"], "key": "report"},
	}})
	if status := root.call("read", obj{"ref": first["task"]}); status["dependencies"] != nil || status["state"] != "paused" {
		t.Fatalf("rejected graph edit changed task: %v", status)
	}
	updated := root.call("task.update", obj{
		"task": second["task"], "expected_revision": 0, "depends_on": []string{}, "queue": first["queue"], "priority": 5,
	})
	if updated["revision"] != float64(1) || updated["queue"] != first["queue"] {
		t.Fatalf("graph edit was not saved: %v", updated)
	}
	root.bad("task.update", obj{"task": second["task"], "expected_revision": 0, "priority": 9})
	root.tick()
	if len(host.launches) != 1 || host.launches[0].Provider != "pi" || host.launches[0].Task != second["task"] {
		t.Fatalf("wrong reassignment: %v", host.launches)
	}
	worker := root.worker(host.launches[0])
	worker.take()
	root.bad("task.update", obj{"task": second["task"], "expected_revision": 1, "priority": 9})
	worker.bad("task.update", obj{"task": first["task"], "expected_revision": 0, "priority": 9})
}

func TestIntermediateArtifactPinsVersionAndInvalidatesDerivedWork(t *testing.T) {
	root, host, _ := setup(t)
	reply := root.call("delegate", obj{"agent": "pi", "count": 3, "tasks": []obj{
		{"key": "api", "task": "Implement API"},
		{"key": "client", "task": "Implement client", "artifact_inputs": []obj{{"task": "api", "key": "contract"}}},
		{"key": "manual", "task": "Update manual", "artifact_inputs": []obj{{"task": "client", "key": "example"}}},
	}})
	tasks := reply["tasks"].(map[string]any)
	root.tick()
	if len(host.launches) != 1 {
		t.Fatalf("artifact consumers were scheduled before publication: %v", host.launches)
	}
	producer := root.worker(host.launches[0])
	assignment := producer.take()
	publish := func(worker client, a obj, key, text string) obj {
		t.Helper()
		return worker.call("artifact.publish", obj{
			"delivery": a["id"], "input_revision": a["input_revision"], "key": key, "text": text,
		})
	}
	first := publish(producer, assignment, "contract", "Initial interface")
	if first["version"] != float64(1) {
		t.Fatal(first)
	}
	root.tick()
	if len(host.launches) != 2 {
		t.Fatalf("publication did not unblock client before API completion: %v", host.launches)
	}
	consumer := root.worker(host.launches[1])
	dependent := consumer.take()
	ctx := dependent["context"].([]any)[0].(map[string]any)
	if path, _ := ctx["result_path"].(string); ctx["ref"] != first["ref"] || ctx["artifact"] != "contract" || ctx["commit"] != nil || path == "" {
		t.Fatalf("wrong artifact input: %v", ctx)
	}
	if read := consumer.call("read", obj{"ref": ctx["ref"], "view": "full"}); read["text"] != "Initial interface" {
		t.Fatal(read)
	}
	example := publish(consumer, dependent, "example", "Client sample")
	root.tick()
	if len(host.launches) != 3 {
		t.Fatalf("derived publication did not unblock manual: %v", host.launches)
	}
	manual := root.worker(host.launches[2])
	manualAssignment := manual.take()
	if got := publish(producer, assignment, "contract", "Initial interface"); got["ref"] != first["ref"] {
		t.Fatalf("identical publication changed immutable version: %v", got)
	}
	publish(producer, assignment, "unrelated", "Another interface")
	if status := root.call("read", obj{"ref": tasks["client"]}); status["hold"] != false {
		t.Fatalf("unrelated artifact held consumer: %v", status)
	}
	revised := publish(producer, assignment, "contract", "Updated interface")
	if revised["ref"] == first["ref"] || revised["version"] != float64(2) {
		t.Fatal(revised)
	}
	for _, name := range []string{"client", "manual"} {
		if status := root.call("read", obj{"ref": tasks[name]}); status["hold"] != true {
			t.Fatalf("revision did not hold %s: %v", name, status)
		}
	}
	snapshot, err := root.b.dashboardSnapshot(t.Context(), reply["team"].(string), "")
	if err != nil {
		t.Fatal(err)
	}
	var states = map[string]string{}
	for _, d := range snapshot.Documents {
		if d.Kind == "artifact" {
			states[d.Ref] = d.State
		}
	}
	if states[first["ref"].(string)] != "superseded" || states[revised["ref"].(string)] != "published" || states[example["ref"].(string)] != "superseded" {
		t.Fatalf("wrong document states: %v", states)
	}
	if old := manual.call("read", obj{"ref": example["ref"], "view": "full"}); old["text"] != "Client sample" {
		t.Fatalf("published history was lost: %v", old)
	}
	manual.bad("complete", obj{"delivery": manualAssignment["id"], "summary": "Stale work"})
	root.bad("refresh", obj{"task": tasks["manual"]})
	root.call("refresh", obj{"task": tasks["client"]})
	consumer.bad("artifact.publish", obj{
		"delivery": dependent["id"], "input_revision": dependent["input_revision"], "key": "example", "text": "Old turn",
	})
	newInput := consumer.call("read", obj{"ref": tasks["client"]})
	dependent["input_revision"] = newInput["input_revision"]
	newExample := publish(consumer, dependent, "example", "Updated sample")
	if newExample["version"] != float64(2) {
		t.Fatal(newExample)
	}
	root.call("refresh", obj{"task": tasks["manual"]})
}

func TestWritePathOverlapAnnouncesUnorderedWrites(t *testing.T) {
	root, _, _ := setup(t)
	plan := root.approved("# Coordinate writes")
	first := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "tasks": []obj{
		{"key": "a", "task": "Edit API", "write_paths": []string{"internal/api"}},
	}})
	second := root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "tasks": []obj{
		{"key": "b", "task": "Edit endpoints", "write_paths": []string{"internal/api/endpoints.go", "docs/help.md"}},
	}})
	msgs := events(root.call("receive", obj{"type": "task.overlap"}))
	if len(msgs) != 1 || !strings.Contains(asJSON(msgs[0]), "internal/api/endpoints.go") {
		t.Fatalf("missing actionable overlap notice: %v", msgs)
	}
	root.call("task.update", obj{"task": second["task"], "expected_revision": 0, "priority": 1})
	root.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": plan, "tasks": []obj{
		{"key": "c", "task": "Edit separate directory", "write_paths": []string{"internal/apis"}},
		{"key": "d", "task": "Edit ordered paths", "depends_on": []any{first["task"], second["task"]}, "write_paths": []string{"internal/api/endpoints.go"}},
	}})
	if msgs := events(root.call("receive", obj{"type": "task.overlap"})); len(msgs) != 0 {
		t.Fatalf("unexpected advisory notice: %v", msgs)
	}
	for _, invalid := range []string{"", ".", "../secret", "/tmp", "internal//api", "internal/../api", "internal/*", "internal\\api"} {
		root.bad("task.update", obj{"task": second["task"], "expected_revision": 1, "write_paths": []string{invalid}})
	}
}

func TestMixedDependencyGraphMatchesTransitiveClosure(t *testing.T) {
	// Every directed graph on three vertices with either edge type. A
	// transitive-closure oracle is independent of the scheduler's DFS.
	const vertices = 3
	cases := 1
	for range vertices * (vertices - 1) {
		cases *= 3
	}
	for encoding := range cases {
		remaining := encoding
		var edges [vertices][vertices]bool
		graph := team{Tasks: []*task{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
		for i, from := range graph.Tasks {
			for k, to := range graph.Tasks {
				if i == k {
					continue
				}
				switch remaining % 3 {
				case 1:
					from.Dependencies = append(from.Dependencies, to.ID)
					edges[i][k] = true
				case 2:
					from.ArtifactInputs = append(from.ArtifactInputs, artifactInput{Task: to.ID, Key: "contract"})
					edges[i][k] = true
				}
				remaining /= 3
			}
		}
		for k := range vertices {
			for i := range vertices {
				for j := range vertices {
					edges[i][j] = edges[i][j] || edges[i][k] && edges[k][j]
				}
			}
		}
		cyclic := edges[0][0] || edges[1][1] || edges[2][2]
		if err := graph.validateDependencies(); (err != nil) != cyclic {
			t.Fatalf("graph %d: got %v, expected cycle %t", encoding, err, cyclic)
		}
	}
}
