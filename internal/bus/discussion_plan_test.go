package bus

import (
	"os"
	"strings"
	"testing"
)

func TestDiscussionPlanImportSelectsCurrentSynthesis(t *testing.T) {
	root, host, _ := setupDiscussion(t)
	started := root.call("discuss.start", obj{
		"title":      "Resolve pagination disagreement",
		"topic":      "Decide how to order stable cursors.",
		"mode":       "parallel",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "database", "agent": "pi"},
			{"key": "api", "agent": "pi"},
		},
		"synthesizer": obj{"agent": "pi"},
	})
	discussion := started["discussion"]
	root.tick()
	if len(host.launches) != 2 {
		t.Fatalf("expected two debate participants, got %d launches", len(host.launches))
	}
	workers := []client{root.worker(host.launches[0]), root.worker(host.launches[1])}
	completeRound := func() {
		t.Helper()
		for _, worker := range workers {
			turn := worker.take()
			confirmAllRequired(worker, turn)
			worker.call("complete", obj{"delivery": turn["id"], "summary": "The cursor order needs clarification.", "stance": "concerns"})
		}
		root.tick()
	}
	completeRound()
	completeRound()
	if len(host.launches) != 3 {
		t.Fatalf("expected arbiter to launch after unresolved debate, got %d launches", len(host.launches))
	}
	arbiter := root.worker(host.launches[2])
	synthesize := func(recommendation string) string {
		t.Helper()
		turn := arbiter.take()
		confirmAllRequired(arbiter, turn)
		arbiter.call("complete", obj{"delivery": turn["id"], "summary": recommendation})
		snapshot := root.call("read", obj{"ref": discussion})
		if snapshot["state"] != discussionStateSynthesized {
			t.Fatalf("expected completed synthesis, got %v", snapshot)
		}
		return snapshot["synthesis"].(obj)["result_ref"].(string)
	}
	first := synthesize("Use the response timestamp.")
	root.bad("plan.prepare", obj{"from_discussion": discussion})
	root.call("discuss.continue", obj{"discussion": discussion, "guidance": "Account for timestamp collisions.", "rounds": 1})
	root.tick()
	completeRound()
	const recommendation = "Order by response timestamp and unique ID."
	current := synthesize(recommendation)
	if first == current {
		t.Fatal("continued discussion reused the old synthesis result")
	}
	root.bad("discuss.conclude", obj{"discussion": discussion, "proposal_ref": first})
	closed := root.call("discuss.conclude", obj{"discussion": discussion, "proposal_ref": current})
	prepared := root.call("plan.prepare", obj{"from_discussion": discussion})
	source, err := os.ReadFile(prepared["discussion_source"].(string))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"Proposal ref: `" + current + "`", recommendation, closed["summary_ref"].(string)} {
		if !strings.Contains(string(source), marker) {
			t.Fatalf("missing %q in the imported conclusion:\n%s", marker, source)
		}
	}

	other := root.call("discuss.start", obj{
		"title": "Review retry policy", "topic": "Decide when to retry.",
		"participants": []obj{{"key": "reviewer", "agent": "pi"}},
	})
	root.bad("discuss.conclude", obj{"discussion": other["discussion"], "proposal_ref": current})
}
