package board

import "testing"

func TestProgress(t *testing.T) {
	for _, tt := range []struct {
		s                 Summary
		percent, eligible int
	}{
		{Summary{}, 0, 0},
		{Summary{Total: 3, Cancelled: 3}, 0, 0},
		{Summary{Total: 6, Done: 2, Failed: 1, Cancelled: 2}, 50, 4},
		{Summary{Total: 3, Done: 2, Cancelled: 1}, 100, 2},
		{Summary{Total: 1001, Done: 1000}, 99, 1001},
	} {
		if p, n := tt.s.Progress(); p != tt.percent || n != tt.eligible {
			t.Errorf("%+v gave %d of %d", tt.s, p, n)
		}
	}
}

func TestNeedsAttention(t *testing.T) {
	for state, expected := range map[string]bool{"blocked": true, "integration_blocked": true, "awaiting_children": true, "awaiting_plan": true, "stale": true, "failed": true, "pending_integration": false, "running": false, "done": false} {
		if NeedsAttention(state) != expected {
			t.Errorf("attention for %s", state)
		}
	}
}
