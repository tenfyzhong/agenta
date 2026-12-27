package dashboard

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *model) searchQuery() []rune {
	if m.team == "" {
		return m.pickerQuery
	}
	return m.query
}

func (m *model) hasSearch() bool {
	return strings.TrimSpace(string(m.searchQuery())) != ""
}

func (m *model) clearPickerSearch() {
	if len(m.pickerQuery) > 0 {
		m.pickerQuery = nil
		m.updateTeamPicker(m.selectedTeam())
	}
}

func (m *model) handleSearch(key tea.KeyMsg) {
	query := &m.query
	if m.team == "" {
		query = &m.pickerQuery
	}
	switch key.Type {
	case tea.KeyEsc:
		*query = nil
		m.editing = false
	case tea.KeyEnter:
		m.editing = false
	case tea.KeyBackspace, tea.KeyDelete:
		if n := len(*query); n > 0 {
			*query = (*query)[:n-1]
		}
	case tea.KeyRunes, tea.KeySpace:
		runes := key.Runes
		if key.Type == tea.KeySpace {
			runes = []rune{' '}
		}
		*query = append(*query, runes[:min(len(runes), max(0, 120-len(*query)))]...)
	}
	if m.team == "" {
		m.updateTeamPicker(m.selectedTeam())
	} else {
		m.syncSelection()
	}
}

func (m *model) nextMatch(delta int) {
	if !m.hasSearch() || (m.team != "" && m.panel != m.list) {
		return
	}
	m.moveSelection(func(index, length int) int {
		return (index + delta%length + length) % length
	})
}
