package dashboard

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func requireDashboardQuit(t *testing.T, m *model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil || m.ctx.Err() == nil || m.request.Err() == nil {
		t.Fatal("expected an immediate exit with all requests cancelled")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("expected a quit command")
	}
}

func TestDashboardBackToPickerThenQuit(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.key('h')
	teams := fixtureTeams()
	m.send(listMsg{generation: m.generation, teams: teams})
	m.key('j')
	m.key('o')
	watch := m.request
	cmd := m.key('q')
	if cmd == nil || m.team != "" || m.ctx.Err() != nil || watch.Err() == nil || m.request.Err() != nil {
		t.Fatal("q should replace the team watch with a live picker request")
	}
	m.send(cmd())
	if !m.showHistory || m.selectedTeam() != "g2" || !strings.Contains(m.controls(), "q Quit") {
		t.Fatalf("lost picker state on return: %s", m.View())
	}
	requireDashboardQuit(t, m, m.key('q'))
}

func TestDashboardEscapeBackAndQuit(t *testing.T) {
	esc := tea.KeyMsg{Type: tea.KeyEsc}
	t.Run("overview", func(t *testing.T) {
		m := fixtureModel(t)
		submitSearch(m, "test")
		m.key('d')
		watch := m.request
		if m.send(esc) != nil || m.panel != tasksPanel || m.request != watch || m.task != "t3" {
			t.Fatal("Esc from details should restore the filtered task list")
		}
		m.send(esc)
		if m.panel != chatPanel || m.team == "" {
			t.Fatal("Esc from task picker should restore chat")
		}
		if m.send(esc) == nil || m.team != "" || watch.Err() == nil || m.request.Err() != nil {
			t.Fatal("Esc from the filtered overview should return to the team picker")
		}
		requireDashboardQuit(t, m, m.send(esc))
	})
	t.Run("filtered picker", func(t *testing.T) {
		m := fixtureModel(t)
		m.key('a')
		submitSearch(m, "team")
		requireDashboardQuit(t, m, m.send(esc))
	})
}

func TestDashboardBackFromSubpanels(t *testing.T) {
	for _, list := range []panel{tasksPanel, workersPanel} {
		m := fixtureModel(t)
		if list == workersPanel {
			m.key('w')
		} else {
			m.key('j')
		}
		watch, task, worker := m.request, m.task, m.worker
		for _, key := range "dge?" {
			m.key(key)
			if m.pendingG != nil {
				m.send(m.pendingG)
			}
			if m.panel == list || !strings.Contains(m.controls(), "q Back") {
				t.Errorf("missing back action on %c: %s", key, m.controls())
			}
			if m.key('q') != nil || m.panel != list || m.request != watch || watch.Err() != nil ||
				m.task != task || m.worker != worker {
				t.Fatalf("q on %c did not return to the original selection", key)
			}
		}
		for _, width := range []int{45, 100} {
			m.send(tea.WindowSizeMsg{Width: width, Height: 16})
			if !strings.Contains(m.controls(), "q Back") || strings.Contains(m.controls(), "q Quit") {
				t.Errorf("wrong team controls at %d columns: %s", width, m.controls())
			}
		}
		m.key('q')
		if m.panel != chatPanel || m.team == "" {
			t.Fatal("q should restore conversation")
		}
		m.key('q')
		if m.team != "" || m.ctx.Err() != nil {
			t.Fatal("q from a directly opened team should show the picker")
		}
	}
}

func TestDashboardImmediateQuit(t *testing.T) {
	for _, key := range []tea.KeyType{tea.KeyCtrlD, tea.KeyCtrlC} {
		for _, view := range []string{"picker", "team", "details", "search"} {
			quit := tea.KeyMsg{Type: key}
			t.Run(quit.String()+"/"+view, func(t *testing.T) {
				m := fixtureModel(t)
				switch view {
				case "picker":
					m.key('a')
				case "details":
					m.key('d')
				case "search":
					m.key('/')
					m.key('q')
					if !m.editing || string(m.query) != "q" {
						t.Fatal("q should remain searchable")
					}
				}
				requireDashboardQuit(t, m, m.send(quit))
			})
		}
	}
}
