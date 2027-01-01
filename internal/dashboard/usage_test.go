package dashboard

import (
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/board"
)

func TestUsageDetailsPreserveUnknowns(t *testing.T) {
	for _, tc := range []struct {
		missing int64
		want    string
	}{{0, "$0.000000"}, {1, "$0.000000 (+1 unknown)"}, {2, "unknown"}} {
		u := board.Usage{Assignments: 2, MissingCost: tc.missing, Input: 15, MissingInput: 1, MissingCacheRead: 2}
		m := model{team: "t1", loaded: true, snapshot: board.Snapshot{Usage: u, BudgetStop: "seconds"}}
		header, _, _ := m.frame(160, 40)
		if !strings.Contains(header[0], "Budget reached (seconds)") {
			t.Errorf("no visible stop: %s", header[0])
		}
		var worker []string
		for _, l := range m.workerDetailLines(board.Worker{ID: "w1", Usage: u}) {
			worker = append(worker, l.text)
		}
		for _, rows := range [][]string{m.teamDetails(160), worker} {
			s := strings.Join(rows, " ")
			for _, want := range []string{"15 (+1 unknown)", "cache read unknown", "cost " + tc.want} {
				if !strings.Contains(s, want) {
					t.Errorf("missing %q in %q", want, s)
				}
			}
		}
	}
}
