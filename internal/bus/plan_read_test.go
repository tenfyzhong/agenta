package bus

import (
	"strings"
	"testing"
)

func requireUnreadPlan(t *testing.T, worker client, delivery any) {
	t.Helper()
	got, err := worker.run("complete", obj{"summary": "Implemented and verified", "delivery": delivery})
	if err == nil || !strings.Contains(err.Error(), "Read the entire assigned plan") {
		t.Fatalf("unread plan allowed completion: response %v, error %v", got, err)
	}
}

func readFullPlan(worker client, ref any) string {
	worker.t.Helper()
	params := obj{"ref": ref, "view": "full"}
	var plan strings.Builder
	for {
		response := worker.call("read", params)
		plan.WriteString(response["text"].(string))
		if response["cursor"] == nil {
			return plan.String()
		}
		params["after"] = response["cursor"]
	}
}

func TestPlanReadRequiresConsecutiveFullPages(t *testing.T) {
	root, host, db := setup(t)
	body := "# Plan\n" + strings.Repeat("✓", 9200)
	initial := root.call("delegate", obj{"agent": "pi", "task": "Implement", "mode": "write", "plan_ref": root.approved(body)})
	ref := initial["plan_ref"]
	root.tick()
	worker := root.worker(host.launches[0])
	assignment := worker.take()

	requireUnreadPlan(t, worker, assignment["id"])
	if readFullPlan(root, ref) != body {
		t.Fatal("root did not see the original plan")
	}
	for _, read := range []obj{
		{"ref": ref},
		{"ref": ref, "view": "full", "after": 4096},
		{"ref": ref, "view": "full", "after": 20000},
	} {
		worker.call("read", read)
	}
	requireUnreadPlan(t, worker, assignment["id"])

	params := obj{"ref": ref, "view": "full"}
	firstRequest := worker
	firstRequest.r.RequestID = "plan-page"
	first := firstRequest.call("read", params)
	var receipts int
	if err := root.b.db.QueryRow("SELECT count(*) FROM receipts WHERE key=?", firstRequest.r.RequestID).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatal("plan page was duplicated into the receipt table")
	}
	worker.call("read", obj{"ref": ref, "view": "full", "after": 8192})
	requireUnreadPlan(t, worker, assignment["id"])

	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	broker, err := Open(db, host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	worker.b = broker
	params["after"] = first["cursor"]
	second := worker.call("read", params)
	requireUnreadPlan(t, worker, assignment["id"])
	params["after"] = second["cursor"]
	last := worker.call("read", params)
	if first["text"].(string)+second["text"].(string)+last["text"].(string) != body {
		t.Fatal("plan pagination changed its contents")
	}
	if result := worker.call("complete", obj{"summary": "Verified"}); result["status"] != "pending_integration" {
		t.Fatalf("read plan did not unlock completion: %v", result)
	}
}

func TestPlanReadIsScopedToSnapshotAndWorkerSession(t *testing.T) {
	root, host, _ := setup(t)
	initial := root.call("delegate", obj{
		"agent": "pi", "mode": "write", "count": 2, "plan_ref": root.approved("# Plan"),
		"tasks": []obj{{"key": "one", "task": "First task"}, {"key": "two", "task": "Second task"}},
	})
	ref := initial["plan_ref"]
	root.tick()
	first, second := root.worker(host.launches[0]), root.worker(host.launches[1])
	first.take()
	secondAssignment := second.take()
	readFullPlan(first, ref)
	second.call("read", obj{"ref": ref})
	requireUnreadPlan(t, second, secondAssignment["id"])
	first.call("complete", obj{"summary": "Done with the first task"})

	root.call("delegate", obj{"queue": initial["queue"], "plan_ref": ref, "task": "Same plan"})
	root.tick()
	assignment := first.take()
	first.call("complete", obj{"summary": "Reused the plan", "delivery": assignment["id"]})

	revised := root.call("delegate", obj{"queue": initial["queue"], "plan_ref": root.approved("# New plan"), "task": "New plan"})
	root.tick()
	assignment = first.take()
	requireUnreadPlan(t, first, assignment["id"])
	readFullPlan(first, revised["plan_ref"])
	first.call("complete", obj{"summary": "Read the new plan", "delivery": assignment["id"]})

	first.call("event", obj{"kind": "exit"})
	root.call("delegate", obj{"queue": initial["queue"], "plan_ref": ref, "task": "Read in a new session"})
	root.tick()
	if len(host.launches) != 3 || host.launches[2].Member != host.launches[0].Member {
		t.Fatalf("expected to replace the session of the original member: %v", host.launches)
	}
	replacement := root.worker(host.launches[2])
	assignment = replacement.take()
	requireUnreadPlan(t, replacement, assignment["id"])
	readFullPlan(replacement, ref)
	replacement.call("complete", obj{"summary": "Read in the new session"})
}

func TestPlanReadGuardsNativeHookDeliveryAndCanRetry(t *testing.T) {
	root, host, _ := setup(t)
	delegation := root.call("delegate", obj{"agent": "pi", "plan_ref": root.approved("# Reviewed constraints"), "task": "Read-only review"})
	root.tick()
	worker := root.worker(host.launches[0])
	worker.call("event", obj{"kind": "start", "session": "native", "turn": "1", "text": host.launches[0].Prompt})
	worker.take()
	blocked := worker.call("event", obj{"kind": "stop", "session": "native", "turn": "1", "text": "Unverified result"})
	if blocked["status"] != "blocked" || !strings.Contains(blocked["reason"].(string), "Read the entire assigned plan") {
		t.Fatalf("stop hook bypassed unread plan guard: %v", blocked)
	}
	if event := root.take(); event["type"] != "task.blocked" {
		t.Fatalf("owner did not receive a useful blocked report: %v", event)
	}

	root.call("retry", obj{"task": delegation["task"]})
	root.tick()
	next := worker.call("next", nil)
	worker.call("event", obj{"kind": "start", "session": "native", "turn": "2", "text": next["prompt"]})
	worker.take()
	readFullPlan(worker, delegation["plan_ref"])
	if result := worker.call("event", obj{"kind": "stop", "session": "native", "turn": "2", "text": "Verified result"}); result["status"] != "done" {
		t.Fatalf("stop hook did not deliver after reading the plan: %v", result)
	}
}
