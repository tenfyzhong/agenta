package dashboard

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func clickText(t *testing.T, m *model, label string) tea.Cmd {
	t.Helper()
	for y, row := range strings.Split(ansi.Strip(m.View()), "\n") {
		if i := strings.Index(row, label); i >= 0 {
			return m.send(tea.MouseMsg{X: ansi.StringWidth(row[:i]), Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		}
	}
	t.Fatalf("missing %q:\n%s", label, m.View())
	return nil
}

func TestTaskPickerFooterShowsEnterAction(t *testing.T) {
	m := fixtureModel(t)
	for _, width := range []int{24, 40, 45, 48, 80, 104, 140} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 16})
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		footer := rows[len(rows)-1]
		if !strings.Contains(footer, "Enter Task Chat") || !strings.Contains(footer, "q Back") {
			t.Errorf("%d columns: %q", width, footer)
		}
	}
}

func TestConversationNavigation(t *testing.T) {
	m := newModel(t.Context(), &fixtureClient{}, "", false)
	t.Cleanup(m.cancel)
	m.send(listMsg{generation: m.generation, teams: fixtureTeams()})
	clickText(t, m, "Team One")
	if m.team != "g1" {
		t.Fatal("team click did not open chat")
	}
	snap := fixtureSnapshot()
	snap.Workers = append(snap.Workers, board.Worker{ID: "w2", Provider: "agy", Block: "block:2", Online: true})
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: snap})
	m.send(tea.WindowSizeMsg{Width: 112, Height: 18})
	if strings.Contains(m.View(), "Main session ID") {
		t.Fatal("chat should have compact header")
	}
	cmd := clickText(t, m, "agy")
	if cmd == nil {
		t.Fatal("no worker focus command")
	}
	m.send(cmd())
	if got := m.client.(*fixtureClient).focused; got != [2]string{"session:1", "block:2"} {
		t.Fatalf("focus %v", got)
	}
	m.key('i')
	if !strings.Contains(m.View(), "Main session ID") {
		t.Fatal("missing team details")
	}
	m.key('q')
	m.send(tea.WindowSizeMsg{Width: 52, Height: 18})
	clickText(t, m, "Workers")
	if m.panel != workersPanel {
		t.Fatal("worker picker")
	}
	m.key('q')
	clickText(t, m, "Tasks")
	if m.panel != tasksPanel {
		t.Fatal("task picker")
	}
	m.key('q')
	if m.team != "g1" || m.panel != chatPanel {
		t.Fatal("picker did not return to chat")
	}
}

func TestConversationSelectionMatrix(t *testing.T) {
	for _, width := range []int{48, 103, 104, 126} {
		for _, height := range []int{13, 14, 28} {
			t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
				s := streamFixtureSnapshot()
				s.Tasks[1].Title = "\u6d4b\u8bd5 WAL"
				c := &chatClient{snap: s}
				m := newModel(t.Context(), c, "g1", false)
				t.Cleanup(m.cancel)
				m.send(tea.WindowSizeMsg{Width: width, Height: height})
				m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: s})
				first := m.send(tea.KeyMsg{Type: tea.KeyDown})
				if first == nil {
					t.Fatal("down did not request task")
				}
				stale := first()
				drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyDown}))
				m.send(stale)
				verify := func() {
					t.Helper()
					msgs := m.allStreamMessages()
					if len(msgs) != 1 || msgs[0].TaskID != "t2" || m.panel != chatPanel {
						t.Fatalf("wrong conversation: %+v", msgs)
					}
					m.key('d')
					if !strings.Contains(ansi.Strip(m.View()), "\u6d4b\u8bd5 WAL") {
						t.Fatal(m.View())
					}
					m.key('q')
				}
				verify()
				m.send(tea.WindowSizeMsg{Width: 120, Height: 25})
				drainCmd(m, clickText(t, m, "All conversations"))
				if len(m.allStreamMessages()) != len(s.Chat) {
					t.Fatal("all")
				}
				drainCmd(m, clickText(t, m, "\u6d4b\u8bd5 WAL"))
				verify()
			})
		}
	}
}

func TestTaskDetailFiles(t *testing.T) {
	m := fixtureModel(t)
	m.snapshot.Documents = []board.Document{
		{Kind: "result", Ref: "other", Name: "wrong.md", Task: "t2"},
		{Kind: "result", Ref: "result", Name: "answer.md", Task: "t1"},
		{Kind: "assignment", Ref: "assignment", Name: "assignment.md", Task: "t1"},
	}
	m.key('d')
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "answer.md") || strings.Contains(view, "wrong.md") {
		t.Fatal(view)
	}
	m.key('j')
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != previewPanel || m.previewDoc.Ref != "result" {
		t.Fatal(m.View())
	}
	m.key('q')
	if m.panel != detailsPanel {
		t.Fatal("lost details")
	}
	drainCmd(m, clickText(t, m, "assignment.md"))
	if m.previewDoc.Ref != "assignment" {
		t.Fatal("wrong preview")
	}
}

func TestConversationBackFromFilteredPicker(t *testing.T) {
	s := streamFixtureSnapshot()
	m := newModel(t.Context(), &chatClient{snap: s}, "g1", false)
	t.Cleanup(m.cancel)
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: s})
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyDown}))
	m.key('t')
	submitSearch(m, "Benchmark")
	m.key('q')
	m.key('d')
	if !strings.Contains(ansi.Strip(m.View()), "Compare Storage") {
		t.Fatal(m.View())
	}
	m.key('q')
	m.key('t')
	drainCmd(m, clickText(t, m, "All conversations"))
	if m.snapshot.TaskID != "" || m.panel != chatPanel {
		t.Fatal("cannot clear filter in compact layout")
	}
}

func TestConversationWorkerAndTaskScroll(t *testing.T) {
	s := fixtureSnapshot()
	for i := 4; i < 35; i++ {
		s.Tasks = append(s.Tasks, board.Task{ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("build-%02d", i)})
		s.Workers = append(s.Workers, board.Worker{ID: fmt.Sprintf("w%d", i), Name: fmt.Sprintf("worker-%02d", i), Online: true, Block: fmt.Sprintf("block:%d", i)})
	}
	c := &chatClient{snap: s}
	m := newModel(t.Context(), c, "g1", false)
	t.Cleanup(m.cancel)
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: s})
	m.send(tea.WindowSizeMsg{Width: 104, Height: 14})
	wheel := func(label string, button tea.MouseButton) {
		t.Helper()
		for y, row := range strings.Split(ansi.Strip(m.View()), "\n") {
			if strings.Contains(row, label) {
				m.send(tea.MouseMsg{Button: button, X: 2, Y: y})
				return
			}
		}
		t.Fatal(m.View())
	}
	wheel("WORKERS", tea.MouseButtonWheelDown)
	wheel("TASKS", tea.MouseButtonWheelDown)
	drainCmd(m, clickText(t, m, "build-04"))
	if m.snapshot.TaskID != "t4" {
		t.Fatal(m.View())
	}
	drainCmd(m, clickText(t, m, "worker-06"))
	if c.focused != [2]string{"session:1", "block:6"} {
		t.Fatal(c.focused)
	}
	m.snapshot.Workers[3].Online = false
	if clickText(t, m, "worker-06") != nil || !strings.Contains(m.notice, "no Rex") {
		t.Fatal("focused offline worker")
	}

	// After resizing at the bottom, one wheel event must scroll from
	// the first visible worker, even if the old offset is out of range.
	for range 12 {
		wheel("WORKERS", tea.MouseButtonWheelDown)
	}
	m.send(tea.WindowSizeMsg{Width: 104, Height: 35})
	before := m.View()
	wheel("WORKERS", tea.MouseButtonWheelUp)
	if m.View() == before || strings.Contains(m.View(), "worker-34") {
		t.Fatal("stale worker offset after resize")
	}
}

func TestConversationRejectsUnscopedResponse(t *testing.T) {
	m := fixtureModel(t)
	m.key('q')
	old := m.request
	cmd := m.send(tea.KeyMsg{Type: tea.KeyDown})
	if cmd == nil || old.Err() == nil {
		t.Fatal("old watch remains active")
	}
	fallback := m.send(cmd())
	if fallback == nil || m.snapshot.TaskID != "" || !strings.Contains(m.notice, "daemon") {
		t.Fatal(m.View())
	}
	drainCmd(m, fallback)
	m.key('d')
	if m.panel != chatPanel || !strings.Contains(m.notice, "Select a task") {
		t.Fatal("empty chat selected an unrelated task")
	}
}

func TestWorkerPickerReturnsOnFocus(t *testing.T) {
	m := fixtureModel(t)
	m.key('q')
	m.key('w')
	m.send(focusMsg{generation: m.generation, err: fmt.Errorf("pane closed")})
	if m.panel != workersPanel || !strings.Contains(m.notice, "pane closed") {
		t.Fatal("lost picker on error")
	}
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != chatPanel || m.team != "g1" {
		t.Fatal("worker picker still open")
	}
}

func TestTaskConversationDiscussionAndFiles(t *testing.T) {
	s := streamFixtureSnapshot()
	s.Tasks[0].Discussion = "d2"
	s.Discussions = []board.Discussion{{ID: "d1"}, {ID: "d2"}}
	s.Tasks[0].PlanRef = "plan2"
	s.Tasks[0].DocumentRefs = []string{"plan2", "api", "root", "spec"}
	s.Documents = append(s.Documents,
		board.Document{Ref: "plan1", Name: "obsolete.md", Kind: "plan", Version: 1},
		board.Document{Ref: "plan2", Name: "plan.md", Kind: "plan", Version: 2},
		board.Document{Ref: "api", Name: "tasks/api.md", Kind: "task"},
		board.Document{Ref: "root", Name: "sources/request.md", Kind: "source"},
		board.Document{Ref: "spec", Name: "sections/spec.md", Kind: "section"},
		board.Document{Ref: "other", Name: "unrelated.md", Kind: "source"},
		board.Document{Ref: "old", Name: "previous.md", Kind: "result", Task: "t1", State: "superseded"})
	m := newModel(t.Context(), &chatClient{snap: s}, "g1", false)
	t.Cleanup(m.cancel)
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: s})
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyDown}))
	m.key('d')
	view := ansi.Strip(m.View())
	for _, word := range []string{"plan.md", "tasks/api.md", "sources/request.md", "sections/spec.md", "superseded"} {
		if !strings.Contains(view, word) {
			t.Fatal(view)
		}
	}
	if strings.Contains(view, "unrelated.md") || strings.Contains(view, "obsolete.md") {
		t.Fatal(view)
	}
	m.key('q')
	m.key('c')
	if m.selectedDiscussion().ID != "d2" {
		t.Fatal("wrong discussion selected")
	}
}
