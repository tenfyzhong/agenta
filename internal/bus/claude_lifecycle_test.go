package bus

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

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
	for _, timing := range []string{"before", "after"} {
		t.Run(timing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, worker, first := completeFirstClaudeDelivery(t)
				second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
				root.tick()
				prompt := worker.call("next", nil)["prompt"]
				worker.call("event", obj{"kind": "start", "session": handoffThread, "text": prompt})
				delivery := worker.take()["id"]
				callback := obj{"kind": "stop", "session": handoffThread, "text": "different stale result"}
				if timing == "before" {
					worker.call("event", callback)
					worker.call("event", callback)
				}
				if state := root.call("read", obj{"ref": second["task"]})["state"]; state != "running" {
					t.Fatalf("ambiguous callback changed state to %v", state)
				}
				if pending := events(root.call("receive", nil)); len(pending) != 0 {
					t.Fatalf("replay emitted more events: %v", pending)
				}
				worker.call("complete", obj{"summary": "verified second result", "delivery": delivery})
				if timing == "after" {
					worker.call("event", callback)
					worker.call("event", callback)
				}
				if result := root.take(); result["text"] != "verified second result" || result["task"] != second["task"] {
					t.Fatal(result)
				}
				third := root.call("delegate", obj{"queue": first["queue"], "task": "third"})
				root.tick()
				if root.call("read", obj{"ref": third["task"]})["state"] != "waiting" || worker.call("next", nil)["prompt"] != "" {
					t.Fatal("late callback dispatched the next delivery immediately")
				}
				time.Sleep(4 * time.Second)
				root.tick()
				if worker.call("next", nil)["prompt"] == "" {
					t.Fatal("reused session stayed busy after explicit completion")
				}
			})
		})
	}
}

func TestClaudeTurnlessEndNotifiesOnceAndAllowsRetry(t *testing.T) {
	for _, kind := range []string{"stop", "interrupt", "visible"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, worker, first := completeFirstClaudeDelivery(t)
				second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
				root.tick()
				prompt := worker.call("next", nil)["prompt"]
				worker.call("event", obj{"kind": "start", "session": handoffThread, "text": prompt})
				delivery := worker.take()
				end := obj{"kind": kind, "session": handoffThread}
				if kind == "visible" {
					end["kind"], end["text"] = "stop", "unconfirmed output"
				}
				worker.call("event", end)
				worker.call("event", end)
				root.tick()
				if kind == "visible" {
					time.Sleep(4 * time.Second)
					root.tick()
				}
				if got := root.call("read", obj{"ref": second["task"]}); got["state"] != "awaiting_result" {
					t.Fatalf("unreported delivery stuck in %v", got["state"])
				}
				if notice := root.take(); notice["type"] != "task.blocked" || notice["task"] != second["task"] {
					t.Fatal(notice)
				}
				worker.call("event", end)
				time.Sleep(4 * time.Second)
				root.tick()
				if pending := events(root.call("receive", nil)); len(pending) != 0 {
					t.Fatal("duplicate notice", pending)
				}
				root.call("retry", obj{"task": second["task"]})
				root.tick()
				retry := worker.take()
				if retry["execution"] != delivery["execution"] || retry["id"] == delivery["id"] {
					t.Fatal("retry did not preserve execution", retry)
				}
				worker.call("complete", obj{"delivery": retry["id"], "summary": "verified second result"})
				if result := root.take(); result["text"] != "verified second result" {
					t.Fatal(result)
				}
			})
		})
	}
}

func TestClaudeMissingStopIDSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, worker, first := completeFirstClaudeDelivery(t)
		next := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
		root.tick()
		prompt := worker.call("next", nil)["prompt"]
		worker.call("event", obj{"kind": "start", "session": handoffThread, "turn": "second", "text": prompt})
		worker.take()
		worker.call("event", obj{"kind": "stop", "session": handoffThread, "text": "unverified"})
		root.tick()
		if err := root.b.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(filepath.Join(root.r.Directory, "state.db"), root.b.host)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		root.b, worker.b = reopened, reopened
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		if got := root.call("read", obj{"ref": next["task"]}); got["state"] != "awaiting_result" {
			t.Fatalf("missing Stop ID left delivery in %v", got["state"])
		}
		if notice := root.take(); notice["type"] != "task.blocked" {
			t.Fatal(notice)
		}
		root.call("retry", obj{"task": next["task"]})
		root.tick()
		worker.take()
		worker.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "second", "text": "late"})
		if got := root.call("read", obj{"ref": next["task"]}); got["state"] != "running" {
			t.Fatalf("late Stop affected retry: %v", got["state"])
		}
	})
}

func TestClaudeTurnlessQuestionDoesNotBlockNextTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, worker, first := completeFirstClaudeDelivery(t)
		q := root.call("send", obj{"to": first["agent"], "text": "details?"})
		worker.call("event", obj{"kind": "start", "session": handoffThread, "text": worker.call("next", nil)["prompt"]})
		worker.take()
		worker.call("event", obj{"kind": "stop", "session": handoffThread, "text": "unverified text"})
		next := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		if state := root.call("read", obj{"ref": next["task"]})["state"]; state != "assigned" {
			t.Fatalf("question left worker unavailable: %v", state)
		}
		worker.call("send", obj{"reply_to": q["id"], "text": "verified reply"})
		if got := root.take(); got["text"] != "verified reply" {
			t.Fatal(got)
		}
	})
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
