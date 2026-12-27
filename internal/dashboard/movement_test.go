package dashboard

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func motionFixture(t *testing.T) *model {
	t.Helper()
	m := fixtureModel(t)
	s := fixtureSnapshot()
	s.Tasks, s.Workers = nil, nil
	for i := 1; i <= 40; i++ {
		id := fmt.Sprintf("%02d", i)
		s.Tasks = append(s.Tasks, board.Task{ID: "t" + id, Title: "Build " + id, State: "running", Worker: "w" + id})
		s.Workers = append(s.Workers, board.Worker{ID: "w" + id, Name: "Worker " + id})
		m.teams = append(m.teams, board.Summary{ID: "g" + id, Title: "Team " + id, Running: 1})
	}
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: s})
	m.send(tea.WindowSizeMsg{Width: 80, Height: 12})
	return m
}

func TestVimListMotions(t *testing.T) {
	for _, view := range []string{"teams", "tasks", "workers"} {
		t.Run(view, func(t *testing.T) {
			m := motionFixture(t)
			selected := func() string { return m.task }
			switch view {
			case "teams":
				m.key('a')
				m.send(listMsg{generation: m.generation, teams: m.teams})
				selected = m.selectedTeam
			case "workers":
				m.send(tea.KeyMsg{Type: tea.KeyTab})
				selected = func() string { return m.worker }
			}
			check := func(keys string, want int) {
				t.Helper()
				m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keys)})
				if !strings.HasSuffix(selected(), fmt.Sprintf("%02d", want)) {
					t.Fatalf("after %s selected %q, want row %d", keys, selected(), want)
				}
			}
			check("G", 40)
			check("gg", 1)
			check("12j", 13)
			check("3k", 10)
			check("5G", 5)
			m.key('2')
			m.key('0')
			m.key('g')
			check("g", 20)
			m.key('g')
			check("g", 1)
			m.key('9')
			m.send(tea.KeyMsg{Type: tea.KeyEsc})
			check("j", 2)
			m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("GGq"), Paste: true})
			if m.ctx.Err() != nil || !strings.HasSuffix(selected(), "02") {
				t.Fatal("paste ran normal-mode commands")
			}
		})
	}
}

func TestVimPagingAndDocumentBounds(t *testing.T) {
	m := motionFixture(t)
	m.key('a')
	m.send(listMsg{generation: m.generation, teams: m.teams})
	m.send(tea.KeyMsg{Type: tea.KeyCtrlF})
	if m.selectedTeam() != "g09" {
		t.Fatalf("one page should advance eight visible rows: %q", m.selectedTeam())
	}
	m.send(tea.KeyMsg{Type: tea.KeyCtrlB})
	if m.selectedTeam() != "g01" {
		t.Fatal("Ctrl+B did not return to the first team")
	}
	m.key('o')
	s := fixtureSnapshot()
	for i := 0; i < 40; i++ {
		s.Events = append(s.Events, board.Event{Kind: "task.started", Text: fmt.Sprintf("Event %02d", i)})
	}
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: s})
	m.key('e')
	m.key('G')
	bottom := strings.Split(ansi.Strip(m.View()), "\n")
	if m.scroll == 0 || strings.TrimSpace(bottom[len(bottom)-2]) == "" {
		t.Fatalf("last page should fill the viewport: %q", bottom)
	}
	offset := m.scroll
	m.key('j')
	if m.scroll != offset {
		t.Fatal("scrolled past the final page")
	}
	m.key('g')
	m.key('g')
	if m.scroll != 0 || m.panel != eventsPanel {
		t.Fatal("gg should return to the top without switching panels")
	}
}

func TestVimOpenAndBack(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	teams, _ := m.client.List(m.ctx)
	m.send(listMsg{generation: m.generation, teams: teams})
	m.key('j')
	m.key('l')
	if m.team != "g2" {
		t.Fatalf("l opened %q", m.team)
	}
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: fixtureSnapshot()})
	for _, key := range "lo" {
		m.key(key)
		if m.panel != detailsPanel || m.focusPending {
			t.Fatalf("%c should inspect the selection without focusing Rex", key)
		}
		m.key('h')
		if m.team == "" || m.panel != m.list {
			t.Fatal("h did not return to the original team view")
		}
		m.send(tea.KeyMsg{Type: tea.KeyTab})
	}
	m.key('h')
	if m.team != "" || m.selectedTeam() != "g2" || m.showHistory {
		t.Fatal("h did not restore the team picker")
	}
	m.key('h')
	if !m.showHistory {
		t.Fatal("h in the picker should still toggle history")
	}
}

func TestVimSingleGAndCancelledPrefix(t *testing.T) {
	m := fixtureModel(t)
	first := m.key('g')
	if first == nil || m.panel != tasksPanel {
		t.Fatal("g should wait briefly for a second g")
	}
	m.key('g')
	second := m.key('g')
	m.send(first())
	if m.panel != tasksPanel || second == nil {
		t.Fatal("old g timer changed the current view")
	}
	m.send(second())
	if m.panel != graphPanel {
		t.Fatal("single g should still show dependencies")
	}
}

func TestVimPrefixAndSearchHints(t *testing.T) {
	m := fixtureModel(t)
	m.key('2')
	m.key('g')
	if !strings.Contains(m.controls(), "2g") {
		t.Fatalf("missing pending motion in %q", m.controls())
	}
	timer := m.pendingG
	m.send(tea.KeyMsg{Type: tea.KeyEsc})
	m.send(timer)
	if m.pendingG != nil || m.count != 0 || m.panel != tasksPanel {
		t.Fatal("Esc must cancel the whole pending command")
	}
	m.key('a')
	teams, _ := m.client.List(m.ctx)
	m.send(listMsg{generation: m.generation, teams: teams})
	m.send(tea.WindowSizeMsg{Width: 120, Height: 10})
	for _, key := range []string{"j/k", "gg/G", "/ Search", "q Quit"} {
		if !strings.Contains(m.controls(), key) {
			t.Errorf("missing %q in %q", key, m.controls())
		}
	}
	m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/Team")})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.controls(), "n/N") || !strings.Contains(ansi.Strip(m.View()), "Search Team") {
		t.Fatal("missing applied team search or match navigation hint")
	}
}

func TestVimPagingMatchesRenderedTaskAndWorkerRows(t *testing.T) {
	for _, size := range []tea.WindowSizeMsg{{Width: 156, Height: 24}, {Width: 80, Height: 12}} {
		m := motionFixture(t)
		m.send(size)
		for _, list := range []panel{tasksPanel, workersPanel} {
			m.switchView(list)
			view := ansi.Strip(m.View())
			rows := 0
			for _, line := range strings.Split(view, "\n") {
				if strings.Contains(line, "SELECTED ") {
					break
				}
				if strings.Contains(line, "Build ") || strings.Contains(line, "Worker ") {
					rows++
				}
			}
			m.send(tea.KeyMsg{Type: tea.KeyCtrlF})
			if rows < 1 || (list == tasksPanel && m.task != fmt.Sprintf("t%02d", rows+1)) ||
				(list == workersPanel && m.worker != fmt.Sprintf("w%02d", rows+1)) {
				t.Fatalf("Ctrl+F should advance %d visible rows at %+v: %s, %s\n%s", rows, size, m.task, m.worker, view)
			}
		}
	}
}
