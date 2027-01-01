package dashboard

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/tenfyzhong/agenta/internal/board"
)

// TaskID is the committed conversation. The task picker cursor can move
// independently until the user confirms it or backs out.
func (m *model) selectConversation(id string) tea.Cmd {
	if id == m.snapshot.TaskID {
		if !m.inTeamChat() {
			return m.returnToStreamChat()
		}
		return nil
	}
	// Retain the team lists while replacing the watch. Never render the old
	// conversation under the new heading, even during a reconnect.
	m.resetConversation(id)
	return m.refresh()
}

func (m *model) stepTask(delta int) tea.Cmd {
	tasks := m.snapshot.Tasks
	i := max(-1, min(len(tasks)-1, indexOfTask(tasks, m.snapshot.TaskID)+delta))
	if i < 0 {
		return m.selectConversation("")
	}
	return m.selectConversation(tasks[i].ID)
}

func (m *model) openPicker(workers bool) {
	if m.inTeamChat() {
		m.task = m.snapshot.TaskID
		m.query = nil
		m.attention = false
	}
	target := tasksPanel
	if workers {
		target = workersPanel
	}
	m.switchView(target)
	m.syncSelection()
}

type navRow struct {
	text  string
	panel panel
	id    string
}

const (
	tasksLink   = "[t] Tasks"
	workersLink = "[w] Workers"
)

type sidebarWindow struct {
	start, end, lastStart int
}

func newSidebarWindow(length, room, offset int) sidebarWindow {
	last := max(0, length-room)
	start := max(0, min(offset, last))
	return sidebarWindow{start, min(length, start+room), last}
}

func (w sidebarWindow) scroll(delta int) int {
	return max(0, min(w.start+delta, w.lastStart))
}

type sidebarLayout struct {
	rows           []navRow
	tasks, workers sidebarWindow
}

func (m *model) sidebar(room int) sidebarLayout {
	if room <= 0 {
		return sidebarLayout{}
	}
	tasks, workers := m.snapshot.Tasks, m.snapshot.Workers
	// Reserve a third of the available rows for workers, and let either
	// list use spare space when the other one is short.
	available := max(0, room-4)
	workerRoom := min(max(1, len(workers)), max(1, available/3, available-len(tasks)))
	taskRoom := max(0, available-workerRoom)
	start := m.sidebarTasks
	if start < 0 {
		start, _ = rowRange(len(tasks), indexOfTask(tasks, m.snapshot.TaskID), taskRoom)
	}
	tw := newSidebarWindow(len(tasks), taskRoom, start)
	ww := newSidebarWindow(len(workers), workerRoom, m.sidebarWorkers)
	rows := []navRow{
		{text: accent.Render(fmt.Sprintf("TASKS (%d)", len(tasks))), panel: tasksPanel},
		{text: arrow(m.snapshot.TaskID == "") + "All conversations", panel: tasksPanel, id: ""},
	}
	for _, task := range tasks[tw.start:tw.end] {
		mark := "○"
		switch {
		case task.Hold || task.ReviewPaused || board.NeedsAttention(task.State):
			mark = "▲"
		case task.State == "done":
			mark = "✓"
		case task.State == "running" || task.State == "integrating":
			mark = "●"
		}
		selected := task.ID == m.snapshot.TaskID
		title := fitText(taskTitle(task), streamSidebarWidth-4)
		if selected {
			title = accent.Render(title)
		}
		rows = append(rows, navRow{arrow(selected) + taskStyle(task).Render(mark) + " " + title, tasksPanel, task.ID})
	}
	for len(rows) < 2+taskRoom {
		rows = append(rows, navRow{panel: tasksPanel})
	}
	rows = append(rows, navRow{text: muted.Render(strings.Repeat("─", streamSidebarWidth))}, navRow{text: accent.Render(fmt.Sprintf("WORKERS (%d)", len(workers))), panel: workersPanel})
	for _, w := range workers[ww.start:ww.end] {
		status := w.Activity()
		label := m.workerName(w)
		if w.Role != "" {
			label += " / " + w.Role
		}
		line := columns("  "+CleanText(label), workerStyle(status).Render(status), streamSidebarWidth, len(status))
		rows = append(rows, navRow{line, workersPanel, w.ID})
	}
	if len(workers) == 0 {
		rows = append(rows, navRow{text: muted.Render("  No workers yet")})
	}
	return sidebarLayout{rows[:min(room, len(rows))], tw, ww}
}

func (m *model) navigationMouse(msg tea.MouseMsg) (tea.Cmd, bool) {
	click := msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress
	delta := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		delta = -3
	case tea.MouseButtonWheelDown:
		delta = 3
	}
	if !click && delta == 0 {
		return nil, false
	}
	header, footer, table := m.frame(m.width, m.height)
	room := m.height - len(header) - len(footer)
	x, y := msg.X, msg.Y-len(header)
	if y < 0 || y >= room || x < 0 || x >= m.width {
		return nil, true
	}
	switch {
	case m.team == "" && click:
		start, end := m.pickerRange(table, room)
		if start+y < end {
			m.picker = start + y
			return m.handlePicker("enter"), true
		}
		return nil, true
	case m.inTeamChat():
		if !m.streamIsSplit(m.width, m.height) {
			if y == 0 && click {
				switch {
				case x < len(tasksLink):
					m.openPicker(false)
				case x >= len(tasksLink)+1 && x < len(tasksLink)+1+len(workersLink):
					m.openPicker(true)
				}
				return nil, true
			}
			return nil, false
		}
		if x >= streamSidebarWidth+streamDividerWidth {
			return nil, false
		}
		if x >= streamSidebarWidth {
			return nil, true
		}
		side := m.sidebar(room)
		if y >= len(side.rows) {
			return nil, true
		}
		row := side.rows[y]
		if delta != 0 {
			switch row.panel {
			case tasksPanel:
				m.sidebarTasks = side.tasks.scroll(delta)
			case workersPanel:
				m.sidebarWorkers = side.workers.scroll(delta)
			}
			return nil, true
		}
		switch row.panel {
		case tasksPanel:
			if y == 0 {
				m.openPicker(false)
			} else if y == 1 || row.id != "" {
				return m.selectConversation(row.id), true
			}
		case workersPanel:
			if row.id != "" {
				return m.focusWorker(m.findWorker(row.id), ""), true
			}
			m.openPicker(true)
		}
		return nil, true
	case (m.panel == tasksPanel || m.panel == workersPanel) && click:
		return m.pickAt(x, y, room)
	case m.panel == detailsPanel && click:
		lines := m.documentLines()
		start, end := renderedDocRange(len(lines), m.scroll, room-1)
		i := start + y - 1
		if i >= start && i < end {
			if lines[i].file != nil {
				return m.previewDetail(*lines[i].file), true
			}
			if lines[i].planPath != "" {
				return m.openPlan(lines[i].planPath), true
			}
		}
	}
	return nil, false
}
