package bus

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestReceiveRestoresBoundCodexTurnWithoutEnvironment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, worker, wake, _ := queuedCodex(t)
		terminal := &exitHost{fakeHost: wake.fakeHost}
		root.b.host = terminal
		// The queued prompt missed its start hook and this shell has no thread ID.
		next := worker.take()
		worker.call("complete", obj{"delivery": next["id"], "summary": "verified"})
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		if len(terminal.closed) != 0 {
			t.Fatalf("closed worker before the final Stop: %v", terminal.closed)
		}
		worker.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "second", "text": "final"})
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		if len(terminal.closed) != 1 {
			t.Fatalf("expected worker retirement after the final Stop: %v", terminal.closed)
		}
	})
}

func TestReceiveRestoresBoundClaudeTurnForOfferedQuestion(t *testing.T) {
	root, worker, first := completeFirstClaudeDelivery(t)
	question := root.call("send", obj{"to": first["agent"], "text": "How was this verified?"})
	worker.call("next", nil)
	worker.r.ClaudeSession = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	_, err := worker.run("receive", nil)
	if err == nil || !strings.Contains(err.Error(), "different native session") {
		t.Errorf("receiving from a different session returned %v", err)
	}
	worker.r.ClaudeSession = ""
	got := worker.take()
	if got["id"] != question["id"] {
		t.Fatal(got)
	}
	worker.call("complete", obj{"delivery": got["id"], "summary": "The tests passed."})
	next := root.call("delegate", obj{"queue": first["queue"], "task": "follow-up"})
	root.tick()
	if state := root.call("read", obj{"ref": next["task"]})["state"]; state != "waiting" {
		t.Fatalf("reassigned worker before its question turn ended: %v", state)
	}
}

func TestReceiveDoesNotStartTurnForUnsolicitedNativeMessage(t *testing.T) {
	root, worker, first := completeFirstClaudeDelivery(t)
	note := root.call("send", obj{"to": first["agent"], "kind": "note", "text": "An inbox note"})
	if got := worker.take(); got["id"] != note["id"] {
		t.Fatal(got)
	}
	next := root.call("delegate", obj{"queue": first["queue"], "task": "follow-up"})
	root.tick()
	if state := root.call("read", obj{"ref": next["task"]})["state"]; state != "assigned" {
		t.Fatalf("unoffered message changed worker scheduling: %v", state)
	}
}

func completeFirstClaudeDelivery(t *testing.T) (client, client, obj) {
	t.Helper()
	root, host, _ := setup(t)
	first := root.call("delegate", obj{"agent": "claude", "task": "first"})
	root.tick()
	launch := host.launches[0]
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": handoffThread, "turn": "first", "text": launch.Prompt})
	worker.take()
	worker.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "first", "text": "verified"})
	root.take()
	return root, worker, first
}
