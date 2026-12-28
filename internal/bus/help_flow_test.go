package bus

import (
	"os"
	"strings"
	"testing"
)

func requireNext(t *testing.T, got obj, parts ...string) {
	t.Helper()
	next, _ := got["next"].(string)
	for _, part := range parts {
		if !strings.Contains(next, part) {
			t.Errorf("next %q does not mention %q", next, part)
		}
	}
	if len(next) > 400 {
		t.Errorf("next has %d bytes", len(next))
	}
}

func TestCLIPlanAndResultGuidance(t *testing.T) {
	root, host, _ := setup(t)
	draft := root.call("plan.prepare", obj{"title": "Rollout"})
	requireNext(t, draft, "plan_file", "agenta call plan.create", "draft_id")
	if err := os.WriteFile(draft["plan_file"].(string), []byte("Write checks and report results"), 0600); err != nil {
		t.Fatal(err)
	}
	plan := root.call("plan.create", obj{"draft_id": draft["draft_id"]})
	requireNext(t, plan, "user", "agenta call plan.approve", "plan_ref")
	approved := root.call("plan.approve", obj{"plan_ref": plan["plan_ref"]})
	requireNext(t, approved, "agenta call delegate", "plan_ref")

	delegated := root.call("delegate", obj{"agent": "agy", "task": "Inspect the tests"})
	requireNext(t, delegated, "watch_command", "agenta call receive")

	root.tick()
	worker := root.worker(host.launches[0])
	worker.call("receive", nil)
	requireNext(t, worker.call("result.prepare", nil), "agenta call complete", "result_ref")
	report := worker.call("complete", obj{"summary": "Verified"})
	requireNext(t, report, "recorded")

	batch := obj{"batch": delegated["batch"]}
	requireNext(t, root.call("collect", batch), "agenta call ack", "ref")
	root.call("ack", obj{"batch": delegated["batch"], "ref": report["ref"]})
	after := root.call("collect", batch)
	requireNext(t, after, "acknowledged")
	item := after["tasks"].([]any)[0].(obj)
	result := item["result"].(obj)
	if item["acknowledged"] != true || result["ref"] != report["ref"] || len(result) != 1 {
		t.Fatalf("expected compact acknowledged result, got %#v", item)
	}
	full := root.call("collect", obj{"batch": delegated["batch"], "view": "full", "ref": report["ref"]})
	if full["text"] != "Verified" {
		t.Fatalf("could not recover acknowledged report: %#v", full)
	}
}
