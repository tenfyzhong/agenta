package dashboard

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

var (
	primary = lipgloss.NewStyle().Bold(true)
	accent  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	link    = lipgloss.NewStyle().Underline(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	muted   = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "247"})
	good    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "28", Dark: "120"})
	notice  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "130", Dark: "221"})
	danger  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "124", Dark: "210"})
)

func (m *model) frame(width, height int) (header, footer []string, table teamTable) {
	title := "Agenta / Active teams"
	switch {
	case m.team == "" && m.showHistory:
		title = "Agenta / All teams"
	case m.team != "":
		title = "Agenta / " + shortID(m.team)
		if m.loaded {
			title = "Agenta / " + m.snapshot.Team.DisplayTitle()
			if stop := m.snapshot.BudgetStop; stop != "" {
				title = "Budget reached (" + stop + ") / " + title
			}
		}
	}
	status := m.connection()
	statusWidth := ansi.StringWidth(status)
	inlineStatus := width >= 40 && (m.team != "" || ansi.StringWidth(title)+statusWidth+2 <= width)
	titleWidth := width
	if inlineStatus {
		titleWidth -= statusWidth + 2
	}
	line := accent.Render(fitText(title, titleWidth))
	if inlineStatus {
		line = columns(line, status, width, statusWidth)
	}
	header = []string{line}
	if m.team == "" {
		table = newTeamTable(width, m.showHistory, m.pickerWidths)
		header = append(header, accent.Render(table.row(teamCells{
			name: "  TEAM TITLE", agent: "MAIN AGENT", session: "SESSION", id: "ID",
			progress: "PROGRESS", created: "CREATED", finished: "FINISHED",
		})))
	}
	header = append(header, muted.Render(strings.Repeat("─", width)))
	if query := m.searchQuery(); m.editing || len(query) > 0 {
		caret := ""
		if m.editing {
			caret = "▏"
		}
		footer = append(footer, accent.Render("Search ")+CleanText(string(query))+caret)
	}
	if m.notice != "" {
		for _, line := range strings.Split(ansi.Wrap(CleanText(m.notice), width, ""), "\n") {
			footer = append(footer, notice.Render(line))
		}
	}
	footer = append(footer, muted.Render(m.controls()))
	if !inlineStatus && (m.team != "" || height > len(header)+len(footer)+1) {
		header = append(header, status)
	}
	if m.team != "" && m.loaded {
		header = append(header, m.progress(width))
	}
	return header, footer, table
}

// Page movement uses the same layout as the rendered viewport, including
// wrapped metadata, search, the selected session and the worker preview.
func (m *model) pageSize() int {
	width, height := max(1, m.width), max(1, m.height)
	header, footer, table := m.frame(width, height)
	room := max(1, height-len(header)-len(footer))
	switch {
	case m.team == "":
		if len(m.pickerTeams) > 0 {
			room -= len(table.selectedSession(m.pickerTeams[m.picker], room-1))
		}
	case m.panel == chatPanel:
		room--
	case m.panel == m.list:
		room -= len(m.overviewPreview(width, room))
		room -= tableHeadingCount(room)
	default:
		room--
	}
	return max(1, room)
}

func (m *model) View() string {
	width, height := max(1, m.width), max(1, m.height)
	header, footer, table := m.frame(width, height)
	room := max(0, height-len(header)-len(footer))
	var body []string
	if room > 0 {
		switch {
		case m.team == "":
			body = m.pickerRows(table, room)
		case !m.loaded:
			body = []string{"Waiting for team data"}
			if m.problem != nil {
				body = append(body, CleanText(m.problem.Error()))
			}
		case m.action != nil:
			body = m.action.view(width, room)
		case m.panel == chatPanel:
			body = m.streamView(width, room)
		case m.panel == tasksPanel || m.panel == workersPanel:
			body = m.overview(width, room)
		case m.panel == discussionsPanel:
			body = m.discussionRows(width, room)
		case m.browsing():
			body = m.documentRows(room)
		default:
			doc := m.documentLines()
			body = append(body, accent.Render(panelName(m.panel)))
			start, end := renderedDocRange(len(doc), m.scroll, max(0, room-1))
			for _, line := range doc[start:end] {
				body = append(body, line.text)
			}
		}
	}
	// Reserve the last row for controls even when the terminal is too short
	// to show the full header, search prompt and notice.
	lines := make([]string, height)
	footer = footer[max(0, len(footer)-height):]
	content := lines[:height-len(footer)]
	n := copy(content, header)
	copy(content[n:], body)
	copy(lines[len(content):], footer)
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *model) connection() string {
	if m.problem != nil {
		if m.lastGood.IsZero() {
			return notice.Render("○ Reconnecting")
		}
		return notice.Render("○ Reconnecting · " + m.lastGood.Format("15:04:05"))
	}
	if !m.loaded {
		return muted.Render("○ Connecting")
	}
	return good.Render("● LIVE") + muted.Render("  "+m.lastGood.Format("15:04:05"))
}

func (m *model) progress(width int) string {
	team := m.snapshot.Team
	percent, eligible := team.Progress()
	count := fmt.Sprintf("%d/%d done", team.Done, eligible)
	if eligible > 0 {
		count = fmt.Sprintf("%s · %d%%", count, percent)
	} else if team.Cancelled > 0 {
		count = "All tasks cancelled"
	} else {
		count = "No tasks"
	}
	if width >= 78 && eligible > 0 {
		completed := percent * 16 / 100
		count = good.Render(strings.Repeat("━", completed)) + muted.Render(strings.Repeat("┄", 16-completed)) + "  " + count
	}
	totals := []string{primary.Render(count)}
	for _, entry := range []struct {
		count int
		label string
		style lipgloss.Style
	}{
		{team.Running, "running", accent},
		{team.Blocked, "blocked", notice},
		{team.Waiting, "waiting", muted},
		{team.Failed, "failed", danger},
		{team.Cancelled, "cancelled", muted},
		{team.SessionInbox, "unread session messages", accent},
	} {
		if entry.count > 0 {
			totals = append(totals, entry.style.Render(fmt.Sprintf("%d %s", entry.count, entry.label)))
		}
	}
	if width >= 95 && team.Created > 0 {
		totals = append(totals, muted.Render(durationLabel(unixTime(team.Created), unixTime(team.Finished), m.now)))
	}
	return strings.Join(totals, "  ")
}

func (m *model) controls() string {
	if m.action != nil {
		return m.action.controls()
	}
	if m.pendingG != nil {
		if m.pendingG.count > 0 {
			return fmt.Sprintf("%dg   g Go to row %d   Esc Cancel", m.pendingG.count, m.pendingG.count)
		}
		if m.team == "" {
			return "g   g First team   Esc Cancel"
		}
		return "g   g Top   Wait for graph   Esc Cancel"
	}
	if m.count > 0 {
		return fmt.Sprintf("%d   j/k Move   G Go to row   Esc Cancel", m.count)
	}
	var keys string
	var hints []string
	search := "/ Search"
	if m.hasSearch() {
		search = "n/N Matches   / then Esc Clear"
	}
	switch {
	case m.editing:
		keys = "Enter Apply   Esc Clear"
	case m.team == "":
		action := "Show history"
		if m.showHistory {
			action = "Active only"
		}
		keys = "Esc/q Quit   h " + action + "   j/k Move   l/o/Enter Open"
		hints = []string{search, "gg/G Top/End", "Ctrl+F/B Page", "? Help"}
	case m.panel == chatPanel:
		keys = "↑↓ Task   j/k Scroll   d Details   w Workers   ? Help"
		if m.width < 54 {
			keys = "↑↓ Task  j/k Scroll  d Info  ? Help"
		}
		hints = []string{search, "q Teams", "t Tasks", "i Team", "x Actions"}
		if m.streamHasMore {
			hints = append([]string{"O Older"}, hints...)
		}
		if len(m.chatErrors) > 0 || len(m.chatDeferred) > 0 {
			hints = append([]string{"R Retry"}, hints...)
		}
	case m.panel == m.list:
		if m.panel == workersPanel {
			keys = "h/Esc/q Back   j/k Move   d Details   Enter Focus"
		} else {
			keys = "Enter Task Chat   h/Esc/q Back   j/k Move   d Details"
			if m.width < ansi.StringWidth(keys) {
				keys = "Enter Task Chat  q Back"
				hints = []string{"d Details", "j/k Move"}
			}
		}
		hints = append(hints, "x Actions", "p Docs", "r Results", "c Discussions", search, "? Help", "gg/G Top/End", "g Graph", "e Events", "Ctrl+F/B Page")
	case m.panel == discussionsPanel:
		keys = "q Back   j/k Move   Enter Chatroom   x Actions   / Search   p Docs   r Results"
	case m.panel == discussionChatPanel:
		mode := "Compact"
		if m.chatCompact {
			mode = "Full"
		}
		keys = "q Back   r Results   p Doc   s Summary"
		hints = []string{"x Actions", "Space/z Fold", "J/K Card", "f " + mode, "j/k Scroll", "G Tail"}
		if len(m.chatErrors) > 0 || len(m.chatDeferred) > 0 {
			hints = append([]string{"R Retry"}, hints...)
		}
	case m.browsing():
		keys = "q Back   j/k Move   Enter Preview   / Search   p Docs   r Results"
	case m.panel == previewPanel:
		keys = "q Back   j/k Scroll   p Editor   Ctrl+F/B Page"
	case m.panel == detailsPanel:
		keys = "h/Esc/q Back   j/k Scroll   p Docs   r Results   Enter Focus"
		if !m.detailsShowsWorker() {
			keys = "h/Esc/q Back   j/k Files   Enter Preview   PgUp/PgDn Scroll"
		}
		hints = []string{"x Actions", "gg/G Top/End", "Ctrl+F/B Page", "? Help", "a Teams", "g Graph", "e Events"}
	default:
		keys = "h/Esc/q Back   j/k Scroll   gg/G Top/End"
		hints = []string{"Ctrl+F/B Page", "? Help", "a Teams", "d Details", "g Graph", "e Events"}
	}
	if m.team != "" && m.panel != chatPanel || m.editing {
		hints = append(hints, "Ctrl+D/Ctrl+C Quit")
	}
	for _, hint := range hints {
		if ansi.StringWidth(keys)+3+ansi.StringWidth(hint) <= m.width {
			keys += "   " + hint
		}
	}
	return keys
}

func (m *model) pickerRange(table teamTable, room int) (int, int) {
	if len(m.pickerTeams) == 0 {
		return 0, 0
	}
	main := table.selectedSession(m.pickerTeams[m.picker], room-1)
	return rowRange(len(m.pickerTeams), m.picker, room-len(main))
}

func (m *model) pickerRows(table teamTable, room int) []string {
	if len(m.pickerTeams) == 0 {
		switch {
		case m.problem != nil:
			return []string{CleanText(m.problem.Error())}
		case !m.loaded:
			return []string{"Waiting for the Agenta service"}
		case m.hasSearch():
			return []string{"No matching teams"}
		case m.showHistory:
			return []string{"No Agenta teams yet"}
		default:
			return nil
		}
	}
	main := table.selectedSession(m.pickerTeams[m.picker], room-1)
	start, end := m.pickerRange(table, room)
	rows := make([]string, 0, end-start+len(main))
	for i := start; i < end; i++ {
		team := m.pickerTeams[i]
		name := CleanText(team.DisplayTitle())
		if m.width < 44 && team.TeamTitle == "" && team.Title == "" {
			name = shortID(team.ID)
		}
		rows = append(rows, table.row(teamCells{
			name:     arrow(i == m.picker) + name,
			agent:    fallback(CleanText(team.MainAgent), "—"),
			session:  muted.Render(fallback(CleanText(team.MainSession), "—")),
			id:       muted.Render(shortID(team.ID)),
			progress: muted.Render(table.progress(team)),
			created:  formatTime(team.Created, table.timeFormat),
			finished: formatTime(team.Finished, table.timeFormat),
		}))
	}
	for _, line := range main {
		rows = append(rows, muted.Render(line))
	}
	return rows
}

// Keep the selected session readable when it cannot fit in the table.
func (t teamTable) selectedSession(team board.Summary, room int) []string {
	session := CleanText(team.MainSession)
	if room <= 0 || (t.sessionWidth > 0 && ansi.StringWidth(session) <= t.sessionWidth) {
		return nil
	}
	if t.sessionWidth == 0 {
		label := MainSessionLabel(team)
		if label == "" {
			return nil
		}
		if ansi.StringWidth(label) <= t.width || session == "" {
			return []string{label}
		}
	}
	var lines []string
	if ansi.StringWidth(session)+len("Session  ") <= t.width {
		lines = []string{"Session  " + session}
	} else {
		lines = strings.Split(ansi.Hardwrap(session, t.width, true), "\n")
	}
	if t.sessionWidth == 0 && len(lines) < room {
		lines = append([]string{"Main agent  " + fallback(CleanText(team.MainAgent), "—")}, lines...)
	}
	return lines[:min(room, len(lines))]
}

type teamCells struct {
	name, agent, session, id, progress, created, finished string
}

type teamTable struct {
	width, sessionWidth, progressWidth int
	history                            bool
	timeFormat, gap                    string
}

const (
	teamIDWidth     = 8
	teamAgentWidth  = 11
	minTeamTitle    = 12
	minTeamProgress = 8
)

type teamWidths struct {
	session, progress int
}

// Measure both filters together once per refresh so scrolling and switching
// views keep the same column positions.
func measureTeams(teams []board.Summary) teamWidths {
	var sizes teamWidths
	for _, team := range teams {
		sizes.session = max(sizes.session, ansi.StringWidth(CleanText(team.MainSession)))
		sizes.progress = max(sizes.progress, len(teamProgress(team)))
	}
	return sizes
}

func newTeamTable(width int, history bool, sizes teamWidths) teamTable {
	progress := max(minTeamProgress, sizes.progress)
	t := teamTable{width: width, history: history, progressWidth: min(22, progress), timeFormat: "01-02 15:04", gap: " "}
	if width < 80 {
		return t
	}
	if width >= 124 {
		t.timeFormat = time.DateTime
	}
	// Reserve both timestamps before widening gaps or expanding progress.
	const gaps = 6
	available := width - minTeamTitle - teamAgentWidth - teamIDWidth - 2*len(t.timeFormat)
	session := max(8, sizes.session)
	// Only longer counts and failure summaries need the full compact width.
	minProgress := min(12, progress)
	if width >= 106 && available >= session+minProgress+2*gaps {
		t.gap = "  "
	}
	available -= gaps * len(t.gap)
	t.sessionWidth = min(session, available-minProgress)
	t.progressWidth = min(progress, available-t.sessionWidth)
	return t
}

func teamProgress(team board.Summary) string {
	_, total := team.Progress()
	if total == 0 && team.Cancelled > 0 {
		return "Cancelled"
	}
	if team.Failed == 0 {
		return fmt.Sprintf("%d/%d done", team.Done, total)
	}
	return fmt.Sprintf("%d/%d done  %d failed", team.Done, total, team.Failed)
}

func (t teamTable) progress(team board.Summary) string {
	full := teamProgress(team)
	if team.Failed > 0 && len(full) > t.progressWidth {
		_, total := team.Progress()
		return fmt.Sprintf("%d/%d %d fail", team.Done, total, team.Failed)
	}
	return full
}

// Reserve fixed columns for the creator and progress before allocating space
// to the title. Timestamps are either visible in full or omitted.
func (t teamTable) row(r teamCells) string {
	if t.width < 26 {
		return r.name
	}
	if t.width < 44 {
		return pad(r.name, t.width/2) + "  " + r.progress
	}
	nameWidth := t.width
	var fields string
	add := func(value string, width int) {
		fields += t.gap + pad(value, width)
		nameWidth -= len(t.gap) + width
	}
	if t.sessionWidth > 0 {
		add(r.agent, teamAgentWidth)
		add(r.session, t.sessionWidth)
	}
	add(r.id, teamIDWidth)
	add(r.progress, t.progressWidth)
	timeWidth := len(t.timeFormat)
	if nameWidth >= minTeamTitle+len(t.gap)+timeWidth {
		add(r.created, timeWidth)
	}
	if reserved := len(t.gap) + timeWidth; nameWidth >= minTeamTitle+reserved {
		if t.history {
			add(r.finished, timeWidth)
		} else {
			// Match the widths of the columns shared with the history view.
			nameWidth -= reserved
		}
	}
	return pad(r.name, nameWidth) + fields
}

func (m *model) overview(width, room int) []string {
	lines := m.overviewLines(width, room)
	rows := make([]string, len(lines))
	for i, line := range lines {
		rows[i] = line.text
	}
	return rows
}

func overviewSplit(width, room int) int {
	if width < 104 || room < 7 {
		return 0
	}
	return (width - 3) * 59 / 100
}

// Preserve the actual IDs alongside the cells, including on filtered,
// scrolled and partially populated rows of a split table.
type overviewLine struct {
	docLine
	task, worker string
	all          bool
}

func (m *model) pickAt(x, y, room int) (tea.Cmd, bool) {
	rows := m.overviewLines(m.width, room)
	if y >= len(rows) {
		return nil, true
	}
	r := rows[y]
	if r.planPath != "" {
		return m.openPlan(r.planPath), true
	}
	left := overviewSplit(m.width, room)
	if (r.task != "" || r.all) && (left == 0 || x < left) {
		return m.selectConversation(r.task), true
	}
	if r.worker != "" && (left == 0 || x >= left+3) {
		return m.focusWorker(m.findWorker(r.worker), ""), true
	}
	return nil, true
}

func (m *model) overviewLines(width, room int) []overviewLine {
	leftWidth := overviewSplit(width, room)
	if leftWidth == 0 {
		if m.panel == workersPanel {
			return m.workerRows(width, room)
		}
		return m.taskRows(width, room)
	}

	rightWidth := width - 3 - leftWidth
	preview := m.overviewPreviewLines(width, room)
	rowRoom := room - len(preview)
	tasks := m.taskRows(leftWidth, rowRoom)
	workers := m.workerRows(rightWidth, rowRoom)
	rows := make([]overviewLine, 0, room)
	for i := 0; i < max(len(tasks), len(workers)); i++ {
		var left, right overviewLine
		if i < len(tasks) {
			left = tasks[i]
		}
		if i < len(workers) {
			right = workers[i]
		}
		line := docLine{text: pad(left.text, leftWidth) + muted.Render(" │ ") + right.text}
		rows = append(rows, overviewLine{docLine: line, task: left.task, worker: right.worker, all: left.all})
	}
	for _, l := range preview {
		rows = append(rows, overviewLine{docLine: l})
	}
	return rows
}

func (m *model) overviewPreview(width, room int) []string {
	lines := m.overviewPreviewLines(width, room)
	rows := make([]string, len(lines))
	for i, line := range lines {
		rows[i] = line.text
	}
	return rows
}

func (m *model) overviewPreviewLines(width, room int) []docLine {
	if width < 104 || room < 13 {
		return nil
	}
	heading := accent.Render("SELECTED TASK")
	lines := m.taskDetailLines(m.selectedTask())
	if m.list == workersPanel {
		heading = accent.Render("SELECTED WORKER")
		lines = m.workerDetailLines(m.selectedWorker())
	}
	preview := []docLine{
		{text: muted.Render(strings.Repeat("─", width))},
		{text: heading},
	}
	return append(preview, lines[:min(3, len(lines))]...)
}

func rowRange(length, selected, room int) (int, int) {
	room = max(0, room)
	start := min(max(0, length-room), max(0, selected-room/2))
	return start, min(length, start+room)
}

func tableHeadingCount(room int) int {
	return min(2, max(0, room-1))
}

func tableHeadings(room int, title, columnNames string) []overviewLine {
	var rows []overviewLine
	if tableHeadingCount(room) == 2 {
		rows = append(rows, overviewLine{docLine: docLine{text: title}})
	}
	if tableHeadingCount(room) > 0 {
		rows = append(rows, overviewLine{docLine: docLine{text: primary.Render(columnNames)}})
	}
	return rows
}

func (m *model) taskRows(width, room int) []overviewLine {
	tasks := m.visibleTasks()
	all := " · All conversations"
	if m.attention {
		all = " · Attention · All conversations"
	}
	heading := viewHeading("TASKS", m.list == tasksPanel, len(tasks), all)
	rows := tableHeadings(room, heading, taskColumns(width, "  TASK", "STATUS", "WORKER", "ELAPSED"))
	if len(rows) == 2 {
		rows[0].all = true
	}
	if len(tasks) == 0 && len(rows) < room {
		return append(rows, overviewLine{docLine: docLine{text: muted.Render("No matching tasks")}})
	}
	start, end := rowRange(len(tasks), indexOfTask(tasks, m.task), room-len(rows))
	for _, task := range tasks[start:end] {
		rows = append(rows, overviewLine{docLine: docLine{text: m.taskRow(task, width)}, task: task.ID})
	}
	return rows
}

func (m *model) taskRow(task board.Task, width int) string {
	active := task.ID == m.task && m.list == tasksPanel
	state := taskStyle(task).Render(CleanText(stateLabel(task.State)))
	title := m.taskLabel(task.ID)
	if task.ReviewPaused {
		state = notice.Render("Paused") + " " + state
	} else if task.ReviewRound > 0 {
		state += fmt.Sprintf(" R%d", task.ReviewRound)
	}
	if task.Hold && task.State != "paused" {
		state = notice.Render("Held") + " " + state
	}
	elapsed := muted.Render(durationLabel(unixTime(task.Started), unixTime(task.Finished), m.now))
	worker := m.workerNames[task.Worker]
	return taskColumns(width, arrow(active)+CleanText(title), state, worker, elapsed)
}

func taskColumns(width int, task, state, worker, elapsed string) string {
	if width < 54 {
		stateWidth := max(8, width/3)
		return columns(task, pad(state, stateWidth), width, stateWidth)
	}
	meta := pad(state, 19) + pad(elapsed, 9)
	if width >= 65 {
		meta = pad(state, 21) + pad(fitText(worker, 12), 13) + pad(elapsed, 9)
	}
	return columns(task, meta, width, ansi.StringWidth(meta))
}

func (m *model) workerRows(width, room int) []overviewLine {
	workers := m.visibleWorkers()
	var working int
	for _, worker := range m.snapshot.Workers {
		if worker.Activity() == "Working" {
			working++
		}
	}
	meta := fmt.Sprintf(" · %d working", working)
	heading := viewHeading("WORKERS", m.list == workersPanel, len(workers), meta)
	nameHeading := "  WORKER"
	if width >= 33 {
		nameHeading += " / TASK"
	}
	rows := tableHeadings(room, heading, workerColumns(width, nameHeading, "MODEL", "ACTIVITY"))
	if len(workers) == 0 && len(rows) < room {
		return append(rows, overviewLine{docLine: docLine{text: muted.Render("No matching workers")}})
	}
	start, end := rowRange(len(workers), indexOfWorker(workers, m.worker), room-len(rows))
	for _, worker := range workers[start:end] {
		rows = append(rows, overviewLine{docLine: docLine{text: m.workerRow(worker, width)}, worker: worker.ID})
	}
	return rows
}

func (m *model) workerRow(worker board.Worker, width int) string {
	active := worker.ID == m.worker && m.list == workersPanel
	activity := worker.Activity()
	status := workerStyle(activity).Render(activity)
	if worker.Online && !worker.NeedsInput && m.terminalStates[worker.Block] == "blocked" {
		status = notice.Render("Rex blocked") + " · " + status
	}
	label := m.workerName(worker)
	role := worker.Role
	if width >= 46 && role != "" {
		label += " / " + role
	}
	if width >= 24 {
		label += " · " + m.taskLabel(worker.Active)
	}
	return workerColumns(width, arrow(active)+CleanText(label), muted.Render(fitText(worker.Model, 16)), status)
}

func workerColumns(width int, worker, model, activity string) string {
	meta := pad(activity, min(22, max(8, width/2)))
	if width >= 61 {
		meta = pad(model, 18) + meta
	}
	return columns(worker, meta, width, ansi.StringWidth(meta))
}

func viewHeading(label string, active bool, count int, note string) string {
	style := primary
	marker := "  "
	if active {
		style = accent
		marker = "▰ "
	}
	return style.Render(marker+label) + muted.Render(fmt.Sprintf("  %d%s", count, note))
}

func arrow(active bool) string {
	if active {
		return accent.Render("› ")
	}
	return "  "
}

func pad(value string, width int) string {
	value = ansi.Truncate(value, max(1, width), "…")
	return value + strings.Repeat(" ", max(0, width-ansi.StringWidth(value)))
}

func columns(left, right string, width, rightWidth int) string {
	leftWidth := width - rightWidth - 2
	if leftWidth <= 0 {
		return ansi.Truncate(left, width, "…")
	}
	return pad(left, leftWidth) + "  " + right
}

func taskStyle(task board.Task) lipgloss.Style {
	switch {
	case task.State == "done":
		return good
	case task.State == "failed":
		return danger
	case task.Hold || board.NeedsAttention(task.State) || task.State == "review":
		return notice
	case task.State == "running" || task.State == "integrating":
		return accent
	default:
		return muted
	}
}

func workerStyle(activity string) lipgloss.Style {
	switch activity {
	case "Working":
		return good
	case "Held", "Needs Input", "Human Control":
		return notice
	case "Starting":
		return accent
	default:
		return muted
	}
}

func stateLabel(state string) string {
	switch state {
	case "preparing":
		return "Preparing"
	case "awaiting_children":
		return "Waiting for Children"
	case "awaiting_result":
		return "Waiting for Result"
	case "awaiting_plan":
		return "Waiting for Plan"
	case "waiting_reply", "awaiting_reply":
		return "Waiting for Reply"
	case "review":
		return "Pending Review"
	case "stale":
		return "Needs Refresh"
	case "pending_integration":
		return "Pending Integration"
	case "integration_blocked":
		return "Integration Blocked"
	default:
		return wordsLabel(state)
	}
}

func wordsLabel(value string) string {
	parts := strings.FieldsFunc(value, func(r rune) bool { return r == '_' || r == '.' })
	for i, part := range parts {
		if first := []rune(part); len(first) > 0 {
			parts[i] = strings.ToUpper(string(first[0])) + string(first[1:])
		}
	}
	return strings.Join(parts, " ")
}

func taskTitle(task board.Task) string {
	return fallback(task.Title, fallback(task.Key, shortID(task.ID)))
}

func workerLabel(worker board.Worker) string {
	return fallback(worker.Name, fallback(worker.Provider, shortID(worker.ID)))
}

func shortID(id string) string {
	runes := []rune(id)
	return string(runes[:min(len(runes), 8)])
}

func fallback(value, alternate string) string {
	if value == "" {
		return alternate
	}
	return value
}
