package dashboard

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The pending pointer identifies this specific g press. A timer for an earlier
// sequence must never open the graph after a second g or another command.
type graphDelay struct{ count int }

func (m *model) handleMotion(key string) (tea.Cmd, bool) {
	count, pending := m.count, m.pendingG
	m.count, m.pendingG = 0, nil
	if key == "esc" && (pending != nil || count > 0) {
		return nil, true
	}
	if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
		m.count = min(999999, count*10+int(key[0]-'0'))
		return nil, true
	}
	step := max(1, count)
	if m.inTeamChat() && (key == "up" || key == "down") {
		if key == "up" {
			step = -step
		}
		return m.stepTask(step), true
	}
	if m.panel == detailsPanel && !m.detailsShowsWorker() && (key == "j" || key == "k" || key == "up" || key == "down") {
		if key == "k" || key == "up" {
			step = -step
		}
		if m.stepDetail(step) {
			return nil, true
		}
	}
	prevFocus := ""
	if m.panel == discussionChatPanel {
		prevFocus = m.chatVisibleFocusKey()
	} else if m.inTeamChat() {
		prevFocus = m.streamVisibleFocusKey()
	}
	dir := 0
	switch key {
	case "g":
		if pending == nil {
			delay := &graphDelay{count: count}
			m.pendingG = delay
			return tea.Tick(350*time.Millisecond, func(time.Time) tea.Msg { return delay }), true
		}
		dir = -1
		m.goToRow(max(1, pending.count))
	case "home":
		dir = -1
		m.goToRow(1)
	case "G", "end":
		dir = 1
		m.goToRow(count)
	case "j", "down":
		dir = 1
		m.moveBy(step)
	case "k", "up":
		dir = -1
		m.moveBy(-step)
	case "J", "]":
		if m.inTeamChat() {
			return m.jumpStreamMessage(step), true
		}
		if m.panel == discussionChatPanel {
			return m.jumpChatCard(step), true
		}
		return nil, false
	case "K", "[":
		if m.inTeamChat() {
			return m.jumpStreamMessage(-step), true
		}
		if m.panel == discussionChatPanel {
			return m.jumpChatCard(-step), true
		}
		return nil, false
	case "ctrl+f", "pgdown":
		dir = 1
		m.moveBy(step * m.pageSize())
	case "ctrl+b", "pgup":
		dir = -1
		m.moveBy(-step * m.pageSize())
	case "n":
		if m.inTeamChat() {
			return m.nextMatch(step), true
		}
		return m.nextMatch(step), true
	case "N":
		if m.inTeamChat() {
			return m.nextMatch(-step), true
		}
		return m.nextMatch(-step), true
	default:
		return nil, false
	}
	if m.panel == discussionChatPanel {
		return m.onChatScrolled(prevFocus), true
	}
	if m.inTeamChat() {
		m.syncStreamSelectionToViewport()
		return m.onStreamScrolled(prevFocus, dir), true
	}
	return nil, true
}

// Row numbers start at one. An uncounted G goes to the last row.
func (m *model) goToRow(row int) {
	if m.inTeamChat() && row == 0 {
		m.reattachStreamToLiveTail()
	}
	m.moveSelection(func(_, length int) int {
		if row == 0 {
			return length - 1
		}
		return min(row, length) - 1
	})
	if m.panel == discussionChatPanel {
		if row == 0 {
			m.chatFollow = true
		} else if row == 1 {
			m.chatFollow = false
		}
		m.ensureChatSelectionVisible()
	}
	if m.inTeamChat() {
		if row == 0 {
			m.streamFollow = true
		} else if row == 1 {
			m.streamFollow = false
		}
	}
}

func (m *model) moveBy(delta int) {
	m.moveSelection(func(index, length int) int {
		return max(0, min(index+delta, length-1))
	})
	if m.panel == discussionChatPanel && delta < 0 {
		m.chatFollow = false
	}
	if m.inTeamChat() && delta < 0 {
		m.streamFollow = false
	}
}

func (m *model) moveSelection(update func(index, length int) int) {
	switch {
	case m.team == "":
		if len(m.pickerTeams) > 0 {
			m.picker = update(m.picker, len(m.pickerTeams))
		}
	case m.panel == discussionsPanel:
		if discs := m.visibleDiscussions(); len(discs) > 0 {
			m.discIndex = update(min(m.discIndex, len(discs)-1), len(discs))
		}
	case m.browsing():
		if docs := m.documents(); len(docs) > 0 {
			m.fileIndex = update(min(m.fileIndex, len(docs)-1), len(docs))
		}
	case m.panel == tasksPanel:
		tasks := m.visibleTasks()
		if len(tasks) > 0 {
			m.task = tasks[update(indexOfTask(tasks, m.task), len(tasks))].ID
		}
	case m.panel == workersPanel:
		workers := m.visibleWorkers()
		if len(workers) > 0 {
			m.worker = workers[update(indexOfWorker(workers, m.worker), len(workers))].ID
		}
	default:
		last := max(0, len(m.documentLines())-m.pageSize())
		next := update(min(m.scroll, last), last+1)
		m.scroll = next
		if m.panel == discussionChatPanel {
			m.chatFollow = next >= last
		}
		if m.inTeamChat() {
			m.streamFollow = !m.streamDetached && !m.streamHasNewer && next >= last
		}
	}
}
