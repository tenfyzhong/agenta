package dashboard

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *model) searchQuery() []rune {
	if m.team == "" {
		return m.pickerQuery
	}
	if m.panel == chatPanel {
		return m.streamQuery
	}
	if m.panel == discussionsPanel {
		return m.discQuery
	}
	if m.browsing() {
		return m.fileQuery
	}
	return m.query
}

func (m *model) hasSearch() bool {
	return strings.TrimSpace(string(m.searchQuery())) != ""
}

func (m *model) handleSearch(key tea.KeyMsg) {
	query := &m.query
	if m.panel == chatPanel {
		query = &m.streamQuery
	}
	if m.panel == discussionsPanel {
		query = &m.discQuery
	}
	if m.browsing() {
		query = &m.fileQuery
	}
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
		return
	}
	if m.panel == chatPanel {
		m.streamFollow = false
		m.scroll = 0
		m.syncStreamSelection()
		return
	}
	if m.panel == discussionsPanel {
		m.discIndex = 0
		return
	}
	if m.browsing() {
		m.fileIndex = 0
		return
	}
	m.syncSelection()
}

func (m *model) nextMatch(delta int) {
	if !m.hasSearch() {
		return
	}
	if m.inTeamChat() {
		_ = m.jumpStreamMessage(delta)
		return
	}
	if m.team != "" && m.panel != m.list {
		return
	}
	m.moveSelection(func(index, length int) int {
		return (index + delta%length + length) % length
	})
}
