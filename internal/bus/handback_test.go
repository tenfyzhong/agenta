package bus

import (
	"context"
	"testing"
	"time"
)

type terminalStatusTestHost struct {
	*fakeHost
	state string
}

func (*terminalStatusTestHost) Alive(context.Context, string) (bool, error) { return true, nil }

func (h *terminalStatusTestHost) WorkerTerminals(_ context.Context, _ string, blocks []string) (map[string]string, error) {
	status := make(map[string]string)
	for _, id := range blocks {
		status[id] = h.state
	}
	return status, nil
}

func TestProbeReportsPersistentBlockedTerminalOncePerEpisode(t *testing.T) {
	r, h, _ := setup(t)
	prober := &terminalStatusTestHost{fakeHost: h, state: "blocked"}
	r.b.host = prober
	job := r.call("delegate", obj{"agent": "pi", "task": "Inspect terminal"})
	r.tick()
	a := h.launches[0]
	r.worker(a).take()
	probe := func() {
		t.Helper()
		if err := r.b.Probe(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		probe()
		if got := events(r.call("receive", nil)); len(got) != 0 {
			t.Fatalf("a new observation is not a persistent block: %#v", got)
		}
		if err := r.b.update(t.Context(), job["team"].(string), func(tx *transaction) error {
			w := tx.member(a.Member).InputWait
			if w == nil {
				t.Fatal("Probe did not record blocked terminal")
			}
			w.Since -= (terminalBlockThreshold + time.Second).Milliseconds()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		probe()
		probe()
		msg := r.take()
		if msg["type"] != "worker.needs_input" || msg["from"] != a.Member || msg["task"] != a.Task {
			t.Fatalf("wrong terminal notice: %#v", msg)
		}
		if got := events(r.call("receive", nil)); len(got) != 0 {
			t.Fatalf("duplicate terminal notices: %#v", got)
		}
		prober.state = "working"
		probe()
		prober.state = "blocked"
	}
}
