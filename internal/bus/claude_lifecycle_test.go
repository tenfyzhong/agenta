package bus

import "testing"

func TestClaudeUnboundSessionEndPreservesAcknowledgedDelivery(t *testing.T) {
	root, host, _ := setup(t)
	job := root.call("delegate", obj{"agent": "claude", "task": "inspect"})
	root.tick()
	worker := root.worker(host.launches[0])
	delivery := worker.take()["id"]
	worker.call("event", obj{"kind": "exit", "session": "unbound"})
	worker.call("complete", obj{"summary": "verified result", "delivery": delivery})
	if result := root.take(); result["text"] != "verified result" || result["task"] != job["task"] {
		t.Fatal(result)
	}
}

func TestClaudeBindsOnlyToItsFirstDelivery(t *testing.T) {
	root, host, _ := setup(t)
	job := root.call("delegate", obj{"agent": "claude", "task": "inspect"})
	root.tick()
	launch := host.launches[0]
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": "other", "text": "Agenta delivery unrelated."})
	worker.call("event", obj{"kind": "start", "session": "main", "text": launch.Prompt})
	worker.take()
	worker.call("event", obj{"kind": "exit", "session": "other"})
	worker.call("event", obj{"kind": "stop", "session": "main", "text": "verified result"})
	if state := root.call("read", obj{"ref": job["task"]})["state"]; state != "done" {
		t.Fatalf("first delivery was not completed: %v", state)
	}
	if result := root.take(); result["text"] != "verified result" {
		t.Fatal(result)
	}
	worker.call("offline", nil)
	worker.bad("read", obj{"ref": "self"})
}

func TestClaudeTurnlessCallbacksCannotReportReusedDelivery(t *testing.T) {
	for _, kind := range []string{"stop", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			root, host, _ := setup(t)
			first := root.call("delegate", obj{"agent": "claude", "task": "first"})
			root.tick()
			launch := host.launches[0]
			worker := root.worker(launch)
			worker.call("event", obj{"kind": "start", "session": "main", "text": launch.Prompt, "turn": "a"})
			worker.take()
			worker.call("event", obj{"kind": "stop", "session": "main", "text": "first result", "turn": "a"})
			root.take()
			second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
			root.tick()
			prompt := worker.call("next", nil)["prompt"]
			worker.call("event", obj{"kind": "start", "session": "main", "text": prompt})
			delivery := worker.take()["id"]
			callback := obj{"kind": kind, "session": "main", "text": "different stale result"}
			worker.call("event", callback)
			worker.call("event", callback)
			if state := root.call("read", obj{"ref": second["task"]})["state"]; state != "running" {
				t.Fatalf("ambiguous callback changed state to %v", state)
			}
			if pending := events(root.call("receive", nil)); len(pending) != 0 {
				t.Fatalf("replay emitted more events: %v", pending)
			}
			worker.call("complete", obj{"summary": "verified second result", "delivery": delivery})
			if result := root.take(); result["text"] != "verified second result" || result["task"] != second["task"] {
				t.Fatal(result)
			}
			root.call("delegate", obj{"queue": first["queue"], "task": "third"})
			root.tick()
			if worker.call("next", nil)["prompt"] == "" {
				t.Fatal("reused session stayed busy after explicit completion")
			}
		})
	}
}

func TestClaudeCorrelatedStopCompletesReusedDelivery(t *testing.T) {
	root, host, _ := setup(t)
	first := root.call("delegate", obj{"agent": "claude", "task": "first"})
	root.tick()
	launch := host.launches[0]
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": "main", "text": launch.Prompt, "turn": "a"})
	worker.take()
	worker.call("event", obj{"kind": "stop", "session": "main", "text": "first result", "turn": "a"})
	root.take()
	second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
	root.tick()
	prompt := worker.call("next", nil)["prompt"]
	worker.call("event", obj{"kind": "start", "session": "main", "text": prompt, "turn": "b"})
	worker.take()
	worker.call("event", obj{"kind": "start", "session": "main", "text": launch.Prompt, "turn": "a"})
	worker.call("event", obj{"kind": "stop", "session": "main", "text": "delayed first result", "turn": "a"})
	worker.call("event", obj{"kind": "stop", "session": "main", "text": "ambiguous result"})
	worker.call("event", obj{"kind": "stop", "session": "main", "text": "second result", "turn": "b"})
	if result := root.take(); result["text"] != "second result" || result["task"] != second["task"] {
		t.Fatal(result)
	}
}
