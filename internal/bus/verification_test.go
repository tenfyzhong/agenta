package bus

import (
	"context"
	"testing"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type validatingHost struct {
	integrationHost
	combined string
}

func (h *validatingHost) IntegrateVerified(ctx context.Context, dir, branch, base string, commits []string, approved string) (workspace.Integration, error) {
	if approved != h.combined {
		return workspace.Integration{Verification: &workspace.Verification{Head: h.combined, Dir: "private"}}, workspace.ErrVerificationRequired
	}
	out, err := h.Integrate(ctx, dir, branch, base, commits)
	out.Head = approved
	return out, err
}

func TestVerificationGateSurvivesRestartAndRejectsStaleOrPartialEvidence(t *testing.T) {
	r, _, path := setup(t)
	h := &validatingHost{integrationHost: integrationHost{branch: "refs/heads/feature"}, combined: "joint1"}
	r.b.host = h
	r.call("integration.policy", obj{"require_verification": true})
	receipt := r.call("delegate", obj{"agent": "pi", "mode": "write", "plan_ref": r.approved("approved"), "count": 2, "tasks": []obj{{"key": "a", "task": "first"}, {"key": "b", "task": "second"}}})
	if receipt["integration"] != "verification_required" {
		t.Fatal(receipt)
	}
	r.tick()
	for _, l := range h.launches {
		assignedWriter(r, l).call("complete", obj{"summary": "ok"})
	}
	r.tick()
	first := events(r.call("receive", nil))
	if len(first) != 2 || len(h.batches) != 0 {
		t.Fatal(first, h.batches)
	}
	event := first[0].(obj)
	batch := event["integration_batch"]
	r.b.Close()
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	r.b = b
	for _, invalid := range []obj{
		{"head": "wrong"}, {"batch": "other"}, {"verdict": "accept"}, {"evidence": " "},
	} {
		p := obj{"batch": batch, "head": "joint1", "verdict": "pass", "evidence": "ok"}
		for k, v := range invalid {
			p[k] = v
		}
		r.bad("integration.verify", p)
	}
	p := obj{"batch": batch, "head": "joint1", "verdict": "pass", "evidence": "tests"}
	r.worker(h.launches[0]).bad("integration.verify", p)
	r.call("integration.policy", obj{"require_verification": false})
	r.call("integrate", obj{"task": event["task"]})
	r.tick()
	if len(h.batches) != 0 {
		t.Fatal("manual retry or policy change bypassed gate")
	}
	r.call("integration.verify", p)
	h.combined = "joint2"
	r.tick()
	r.bad("integration.verify", p)
	if len(h.batches) != 0 {
		t.Fatal("stale candidate published")
	}
	p["head"] = "joint2"
	r.call("integration.verify", p)
	r.tick()
	if len(h.batches) != 1 || len(h.batches[0]) != 2 {
		t.Fatal("expected one combined publication", h.batches)
	}
}
