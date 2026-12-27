package dashboard

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func TestTeamOverviewColumnsAlignAtEveryWidth(t *testing.T) {
	for _, tt := range []struct {
		name, workerHeading string
		width               int
		taskFields          [][2]string
		workerFields        [][2]string
	}{
		{"split panels", "WORKER / TASK", 156, [][2]string{{"TASK", "T1"}, {"STATUS", "Done"}, {"WORKER", "codex"}, {"ELAPSED", "—"}}, [][2]string{{"MODEL", "model-alpha"}, {"ACTIVITY", "Waiting"}}},
		{"full-width panels", "WORKER / TASK", 78, [][2]string{{"TASK", "T1"}, {"STATUS", "Done"}, {"WORKER", "codex"}, {"ELAPSED", "—"}}, [][2]string{{"MODEL", "model-alpha"}, {"ACTIVITY", "Waiting"}}},
		{"compact panels", "WORKER / TASK", 45, [][2]string{{"TASK", "T1"}, {"STATUS", "Done"}}, [][2]string{{"ACTIVITY", "Waiting"}}},
		{"narrow panels", "WORKER", 22, [][2]string{{"TASK", "T1"}, {"STATUS", "Done"}}, [][2]string{{"ACTIVITY", "Waiting"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := fixtureModel(t)
			m.snapshot.Workers[0].Model = "model-alpha"
			m.send(tea.WindowSizeMsg{Width: tt.width, Height: 16})
			taskView := ansi.Strip(m.View())
			taskHeader := detailRowContaining(t, taskView, "STATUS")
			taskRow := detailRowContaining(t, taskView, "› T1")
			if tt.width >= 104 {
				taskHeader, _, _ = strings.Cut(taskHeader, " │ ")
				taskRow, _, _ = strings.Cut(taskRow, " │ ")
			}
			for _, pair := range tt.taskFields {
				assertColumn(t, taskHeader, pair[0], taskRow, pair[1])
			}

			m.send(tea.KeyMsg{Type: tea.KeyTab})
			workerView := ansi.Strip(m.View())
			workerHeader := detailRowContaining(t, workerView, "ACTIVITY")
			workerRow := detailRowContaining(t, workerView, "› codex")
			if tt.width >= 104 {
				_, workerHeader, _ = strings.Cut(workerHeader, " │ ")
				_, workerRow, _ = strings.Cut(workerRow, " │ ")
			}
			assertColumn(t, workerHeader, tt.workerHeading, workerRow, "codex")
			for _, pair := range tt.workerFields {
				assertColumn(t, workerHeader, pair[0], workerRow, pair[1])
			}
		})
	}
}

func TestTeamOverviewKeepsColumnHeadingsWhileScrolling(t *testing.T) {
	for _, size := range []tea.WindowSizeMsg{{Width: 156, Height: 13}, {Width: 80, Height: 7}} {
		t.Run(fmt.Sprintf("%d x %d", size.Width, size.Height), func(t *testing.T) {
			m := fixtureModel(t)
			snapshot := fixtureSnapshot()
			for i := 4; i <= 16; i++ {
				id := fmt.Sprintf("t%d", i)
				snapshot.Tasks = append(snapshot.Tasks, board.Task{ID: id, Title: "Another task", State: "waiting"})
			}
			m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: snapshot})
			m.send(size)
			before := strings.Split(ansi.Strip(m.View()), "\n")
			initialView := strings.Join(before, "\n")
			detailRowContaining(t, initialView, "TASKS  16")
			columnHeading := detailRowContaining(t, initialView, "STATUS")
			headerIndex := -1
			for i, row := range before {
				if row == columnHeading {
					headerIndex = i
					break
				}
			}
			for range len(snapshot.Tasks) - 1 {
				m.key('j')
			}
			after := strings.Split(ansi.Strip(m.View()), "\n")
			if after[headerIndex] != before[headerIndex] || strings.Contains(strings.Join(after, "\n"), "T1  Design schema") {
				t.Fatalf("scroll moved heading or kept old rows:\n%s", strings.Join(after, "\n"))
			}
			detailRowContaining(t, strings.Join(after, "\n"), "› T16")
			if after[len(after)-1] != ansi.Truncate(m.controls(), size.Width, "…") {
				t.Fatalf("scroll moved footer: %q", after[len(after)-1])
			}
		})
	}
}

func TestEmptyTeamOverviewKeepsBothColumnHeadings(t *testing.T) {
	m := fixtureModel(t)
	snapshot := fixtureSnapshot()
	snapshot.Tasks = nil
	snapshot.Workers = nil
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: snapshot})
	m.send(tea.WindowSizeMsg{Width: 156, Height: 14})
	view := ansi.Strip(m.View())
	header := detailRowContaining(t, view, "STATUS")
	if !strings.Contains(header, "ACTIVITY") {
		t.Fatalf("the empty overview lacks an aligned worker heading:\n%s", view)
	}
	for _, label := range []string{"TASKS  0", "WORKERS  0", "No matching tasks", "No matching workers"} {
		detailRowContaining(t, view, label)
	}
}

func detailRowContaining(t *testing.T, view, value string) string {
	t.Helper()
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, value) {
			return line
		}
	}
	t.Fatalf("missing %q in team overview:\n%s", value, view)
	return ""
}
