package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func TestTaskTableAlignsStateWorkerAndDuration(t *testing.T) {
	m := fixtureModel(t)
	m.now = time.Unix(3601, 0)
	m.snapshot.Workers = []board.Worker{{ID: "w1", Name: "worker-one"}, {ID: "w2", Name: "worker-two"}}
	m.snapshot.Tasks = []board.Task{
		{ID: "t1", Title: "Short", State: "done", Worker: "w1"},
		{ID: "t2", Title: strings.Repeat("Long task 📋 ", 11), State: "blocked", Worker: "w2", Hold: true, Started: 1},
	}
	m.indexLabels()
	for _, tt := range []struct {
		width int
		pairs [][2]string
	}{
		{48, [][2]string{{"Done", "Held"}}},
		{58, [][2]string{{"Done", "Held"}, {"—", "1h00m"}}},
		{78, [][2]string{{"Done", "Held"}, {"worker-one", "worker-two"}, {"—", "1h00m"}}},
	} {
		short := m.taskRow(m.snapshot.Tasks[0], tt.width)
		long := m.taskRow(m.snapshot.Tasks[1], tt.width)
		for _, pair := range tt.pairs {
			assertColumn(t, short, pair[0], long, pair[1])
		}
	}
}

func TestWorkerTableAlignsActivityWithMissingModelAndBlockedTerminal(t *testing.T) {
	m := fixtureModel(t)
	m.snapshot.Workers = []board.Worker{
		{ID: "w1", Name: "worker-one", Online: true, Busy: true},
		{ID: "w2", Name: strings.Repeat("Long worker 🧑 ", 11), Online: true, Busy: true, Model: "codex-model", Block: "block:2"},
	}
	m.terminalStates = map[string]string{"block:2": "blocked"}
	m.indexLabels()
	for _, width := range []int{43, 78} {
		first := m.workerRow(m.snapshot.Workers[0], width)
		second := m.workerRow(m.snapshot.Workers[1], width)
		assertColumn(t, first, "Working", second, "Rex blocked")
	}
}

func assertColumn(t *testing.T, first, firstValue, second, secondValue string) {
	t.Helper()
	start := func(row, value string) int {
		row = ansi.Strip(row)
		index := strings.Index(row, value)
		if index < 0 {
			t.Fatalf("missing %q in row %q", value, row)
		}
		return ansi.StringWidth(row[:index])
	}
	left, right := start(first, firstValue), start(second, secondValue)
	if left != right {
		t.Errorf("different starting columns for %q and %q: %d and %d\n%s\n%s", firstValue, secondValue, left, right, first, second)
	}
}
