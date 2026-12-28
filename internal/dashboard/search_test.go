package dashboard

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/tenfyzhong/agenta/internal/board"
)

func submitSearch(m *model, query string) {
	m.key('/')
	m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(query)})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
}

func TestTeamSearchKeepsHistoryAndSurvivesReturn(t *testing.T) {
	m := fixtureModel(t)
	teams := []board.Summary{
		{ID: "g1", Title: "Database export", Running: 1},
		{ID: "g2", TeamTitle: "Query reports", Title: "Monthly planning", MainAgent: "Codex", Running: 1},
		{ID: "g3", Title: "Queries benchmark", MainSession: "session:query", Done: 1},
	}
	m.key('a')
	m.send(listMsg{generation: m.generation, teams: teams})
	submitSearch(m, " QUERY ")
	if m.team != "" || m.editing || len(m.pickerTeams) != 1 || m.selectedTeam() != "g2" {
		t.Fatalf("active teams search selected the wrong team: %q / %+v", m.selectedTeam(), m.pickerTeams)
	}
	m.key('h')
	if len(m.pickerTeams) != 2 || m.selectedTeam() != "g2" {
		t.Fatalf("history toggle lost the search: %q / %+v", m.selectedTeam(), m.pickerTeams)
	}
	for _, step := range []struct {
		key  rune
		want string
	}{{'n', "g3"}, {'n', "g2"}, {'N', "g3"}} {
		m.key(step.key)
		if selected := m.selectedTeam(); selected != step.want {
			t.Fatalf("%c selected %q, want %q", step.key, selected, step.want)
		}
	}
	m.key('o')
	if m.team != "g3" {
		t.Fatalf("open did not use the selected match: %q", m.team)
	}
	m.key('q')
	m.send(listMsg{generation: m.generation, teams: []board.Summary{teams[2], teams[0], teams[1]}})
	if !m.showHistory || len(m.pickerTeams) != 2 || m.selectedTeam() != "g3" {
		t.Fatalf("return and refresh lost the search: %q / %+v", m.selectedTeam(), m.pickerTeams)
	}
	m.key('/')
	m.send(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.pickerTeams) != 3 || m.selectedTeam() != "g3" {
		t.Fatalf("Esc did not clear the search and preserve selection: %q / %+v", m.selectedTeam(), m.pickerTeams)
	}
}

func TestTeamSearchTreatsNavigationKeysAsText(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "g1", MainAgent: "Query Agent", Running: 1},
		{ID: "g2", MainAgent: "Report Agent", Running: 1},
	}})
	m.key('/')
	if !m.editing {
		t.Fatal("search did not enter edit mode")
	}
	m.key('q')
	m.key('n')
	if m.ctx.Err() != nil || len(m.pickerTeams) != 0 {
		t.Fatalf("typing a command key stopped editing or produced matches: %v / %+v", m.ctx.Err(), m.pickerTeams)
	}
	m.send(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.selectedTeam() != "g1" || len(m.pickerTeams) != 1 {
		t.Fatalf("editing did not update the matching agent: %q / %+v", m.selectedTeam(), m.pickerTeams)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEsc})
	if m.editing || len(m.pickerTeams) != 2 {
		t.Fatal("Esc did not dismiss and clear the search")
	}
}

func TestNextSearchMatchWrapsTasksAndWorkers(t *testing.T) {
	m := fixtureModel(t)
	snapshot := fixtureSnapshot()
	snapshot.Tasks[0].Worker = ""
	snapshot.Workers = []board.Worker{
		{ID: "w1", Name: "Query database"},
		{ID: "w2", Name: "Query benchmark"},
		{ID: "w3", Name: "Export archive"},
	}
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: snapshot})
	submitSearch(m, "query")
	if m.task != "t2" {
		t.Fatalf("task search selected %q, want t2", m.task)
	}
	m.key('N')
	if m.task != "t3" {
		t.Fatalf("previous task match = %q, want t3", m.task)
	}
	m.key('n')
	if m.task != "t2" {
		t.Fatalf("next task match = %q, want t2", m.task)
	}
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	m.key('N')
	if m.worker != "w2" {
		t.Fatalf("previous worker match = %q, want w2", m.worker)
	}
	m.key('n')
	if m.worker != "w1" {
		t.Fatalf("next worker match = %q, want w1", m.worker)
	}
	m.key('/')
	m.send(tea.KeyMsg{Type: tea.KeyEsc})
	m.key('N')
	if m.worker != "w1" {
		t.Fatalf("search navigation moved to %q after clearing the filter", m.worker)
	}
}
