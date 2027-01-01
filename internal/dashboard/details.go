package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type docLine struct {
	text     string
	file     *board.Document
	planPath string
	anchor   string
}

func panelName(p panel) string {
	switch p {
	case teamPanel:
		return "TEAM DETAILS"
	case chatPanel:
		return "CHAT"
	case plansPanel:
		return "DOCUMENTS"
	case resultsPanel:
		return "RESULTS"
	case discussionsPanel:
		return "DISCUSSIONS"
	case discussionChatPanel:
		return "DISCUSSION CHATROOM"
	case previewPanel:
		return "MARKDOWN"
	case detailsPanel:
		return "DETAILS"
	case graphPanel:
		return "TASK DEPENDENCIES"
	case eventsPanel:
		return "RECENT ACTIVITY"
	default:
		return "KEYBOARD SHORTCUTS"
	}
}

func (m *model) detailsShowsWorker() bool {
	return m.list == workersPanel
}

func (m *model) documentLines() []docLine {
	var rows []docLine
	switch m.panel {
	case teamPanel:
		return plainDocLines(m.teamDetails(max(1, m.width)))
	case previewPanel:
		return m.previewLines()
	case chatPanel:
		return m.streamLines(m.streamViewportWidth())
	case discussionChatPanel:
		return m.chatLines()
	case detailsPanel:
		if m.detailsShowsWorker() {
			rows = m.workerDetailLines(m.selectedWorker())
		} else {
			rows = m.taskDetailLines(m.selectedTask())
		}
	case graphPanel:
		rows = plainDocLines(m.graph())
	case eventsPanel:
		rows = plainDocLines(m.events())
	default:
		rows = plainDocLines(helpRows())
	}
	return wrapDocLines(rows, max(1, m.width))
}

func plainDocLines(rows []string) []docLine {
	lines := make([]docLine, len(rows))
	for i, row := range rows {
		lines[i] = docLine{text: row}
	}
	return lines
}

func wrapDocLines(rows []docLine, width int) []docLine {
	var wrapped []docLine
	for _, row := range rows {
		for _, part := range strings.Split(ansi.Wrap(row.text, max(1, width), ""), "\n") {
			wrapped = append(wrapped, docLine{text: part, planPath: row.planPath, file: row.file})
		}
	}
	return wrapped
}

func detail(label, value string) string {
	return muted.Render(label+"  ") + CleanText(fallback(value, "—"))
}

func (m *model) appendTaskDocument(rows []docLine, task board.Task) []docLine {
	label, path := m.taskDocument(task)
	if path == "" {
		return rows
	}
	text := muted.Render(label+"  ") + link.Render(CleanText(planDisplayLabel(task.PlanVersion, path))) + muted.Render("  [click to open]")
	return append(rows, docLine{text: text, planPath: path})
}

func planDisplayLabel(version int, path string) string {
	display := path
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if path == home {
			display = "~"
		} else if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
			display = "~" + string(filepath.Separator) + rest
		}
	}
	if version > 0 {
		return fmt.Sprintf("v%d · %s", version, display)
	}
	return display
}

// Keep identifiers together when they fit on a line of their own.
func (m *model) teamDetails(width int) []string {
	team := m.snapshot.Team
	var rows []string
	var line string
	flush := func() {
		if line != "" {
			rows = append(rows, line)
			line = ""
		}
	}
	add := func(label, value string) {
		field := detail(label, value)
		if line != "" && ansi.StringWidth(line)+3+ansi.StringWidth(field) <= width {
			line += "   " + field
			return
		}
		flush()
		if ansi.StringWidth(field) <= width {
			line = field
			return
		}
		rows = append(rows, muted.Render(label))
		value = CleanText(fallback(value, "—"))
		rows = append(rows, strings.Split(ansi.Hardwrap(value, width, true), "\n")...)
	}
	add("Team title", team.DisplayTitle())
	add("Main session title", team.Title)
	flush()
	add("Team ID", team.ID)
	add("Main agent", team.MainAgent)
	add("Main session ID", team.MainSession)
	flush()
	add("Created", fullTime(team.Created))
	if m.showHistory || !team.Active() {
		add("Finished", fullTime(team.Finished))
	}
	if m.snapshot.Usage.Assignments > 0 {
		add("Reported usage", usageText(m.snapshot.Usage))
	}
	flush()
	return rows
}

func usageText(u board.Usage) string {
	format := func(value, missing int64, cost bool) string {
		if missing == u.Assignments {
			return "unknown"
		}
		s := fmt.Sprint(value)
		if cost {
			s = fmt.Sprintf("$%d.%06d", value/1_000_000, value%1_000_000)
		}
		if missing > 0 {
			s += fmt.Sprintf(" (+%d unknown)", missing)
		}
		return s
	}
	return fmt.Sprintf("%d assignments · input %s · output %s · cache read %s · cost %s", u.Assignments,
		format(u.Input, u.MissingInput, false), format(u.Output, u.MissingOutput, false),
		format(u.CacheRead, u.MissingCacheRead, false), format(u.Cost, u.MissingCost, true))
}

func (m *model) taskDetailLines(task board.Task) []docLine {
	if task.ID == "" {
		return []docLine{{text: muted.Render("Select a task to view details")}}
	}
	worker := m.findWorker(task.Worker)
	state := stateLabel(task.State)
	if task.Hold && task.State != "paused" {
		state += " · Held"
	}
	rows := []docLine{
		{text: primary.Render(CleanText(m.taskLabel(task.ID)))},
		{text: detail("Status", state)},
	}
	if task.ReviewRound > 0 {
		label := fmt.Sprintf("%d · %s", task.ReviewRound, m.workerName(m.findWorker(task.Reviewer)))
		if task.ReviewPaused {
			label += " · paused"
		}
		rows = append(rows, docLine{text: detail("Review round", label)})
		for i, round := range task.ReviewHistory {
			value := fallback(round.Verdict, "pending") + " · " + shortID(round.Commit)
			if round.Report != "" {
				value += " · " + round.Report
			}
			rows = append(rows, docLine{text: detail(fmt.Sprintf("Round %d", i+1), value)})
		}
	}
	if task.Reason != "" {
		rows = append(rows, docLine{text: detail("Reason", task.Reason)})
	}
	if task.AwaitingReply != "" {
		rows = append(rows, docLine{text: detail("Waiting for question", task.AwaitingReply)})
	}
	if task.Discussion != "" {
		rows = append(rows,
			docLine{text: detail("Discussion", task.Discussion)},
			docLine{text: detail("Round", fmt.Sprint(task.DiscussionRound))},
			docLine{text: detail("Participant", task.Participant)},
		)
		if task.Stance != "" {
			rows = append(rows, docLine{text: detail("Stance", task.Stance)})
		}
	}
	if m.panel == detailsPanel && !m.detailsShowsWorker() {
		rows = m.appendFiles(rows, task)
	} else {
		rows = m.appendTaskDocument(rows, task)
	}
	rows = append(rows, docLine{text: detail("Worker", m.workerName(worker))}, docLine{text: detail("Task ID", task.ID)})
	if task.Result != "" {
		rows = append(rows, docLine{text: detail("Result", task.Result)})
	}
	if task.Parent != "" {
		rows = append(rows, docLine{text: detail("Parent task", m.taskLabel(task.Parent))})
	}
	if task.Branch != "" {
		rows = append(rows, docLine{text: detail("Branch", task.Branch)})
	}
	if task.Commit != "" {
		rows = append(rows, docLine{text: detail("Commit", task.Commit)})
	}
	if len(task.Dependencies) > 0 {
		rows = append(rows, docLine{text: detail("Depends on", m.taskLabels(task.Dependencies))})
	}
	if len(task.WaitingFor) > 0 {
		rows = append(rows, docLine{text: detail("Waiting for", m.taskLabels(task.WaitingFor))})
	}
	for _, input := range task.ArtifactInputs {
		status := "Waiting for artifact"
		if input.Ready {
			status = "Artifact available"
		}
		rows = append(rows, docLine{text: detail(status, input.Key+" from "+m.taskLabel(input.Task))})
	}
	rows = append(rows,
		docLine{text: detail("Created", fullTime(task.Created))},
		docLine{text: detail("Assigned", fullTime(task.Assigned))},
		docLine{text: detail("Started", fullTime(task.Started))},
		docLine{text: detail("Finished", fullTime(task.Finished))},
		docLine{text: detail("Elapsed since start", durationLabel(unixTime(task.Started), unixTime(task.Finished), m.now))},
	)
	if worker.Active != "" && worker.Active != task.ID {
		rows = append(rows, docLine{text: detail("Worker is now assigned to", m.taskLabel(worker.Active))})
	}
	return rows
}

func (m *model) workerDetailLines(worker board.Worker) []docLine {
	if worker.ID == "" {
		return []docLine{{text: muted.Render("Select a worker to view details")}}
	}
	terminal := fallback(m.terminalStates[worker.Block], worker.Terminal)
	if worker.Block == "" || !worker.Online {
		terminal = "Unavailable"
	} else if terminal == "" {
		terminal = "Unknown"
	} else {
		terminal = wordsLabel(terminal)
	}
	rows := []docLine{
		{text: primary.Render(CleanText(m.workerName(worker)))},
		{text: detail("Activity", worker.Activity())},
		{text: detail("Current task", m.taskLabel(worker.Active))},
	}
	rows = m.appendTaskDocument(rows, m.findTask(worker.Active))
	rows = append(rows,
		docLine{text: detail("Worker ID", worker.ID)},
		docLine{text: detail("Provider", worker.Provider)},
		docLine{text: detail("Role", worker.Role)},
		docLine{text: detail("Model", worker.Model)},
		docLine{text: detail("Effort", worker.Effort)},
		docLine{text: detail("Mode", worker.Mode)},
		docLine{text: detail("Directory", worker.Directory)},
		docLine{text: detail("Terminal", terminal)},
		docLine{text: detail("Completed tasks", fmt.Sprint(worker.Completed))},
		docLine{text: detail("Last activity", fullTime(worker.Updated))},
	)
	if worker.Held && worker.Activity() != "Held" {
		rows = append(rows, docLine{text: detail("Delivery", "Held")})
	}
	if worker.Usage.Assignments > 0 {
		rows = append(rows, docLine{text: detail("Reported usage", usageText(worker.Usage))})
	}
	return rows
}

func (m *model) taskLabels(ids []string) string {
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		labels = append(labels, m.taskLabel(id))
	}
	return strings.Join(labels, " · ")
}

func graphDependencies(task board.Task) []string {
	deps := slices.Clone(task.Dependencies)
	for _, input := range task.ArtifactInputs {
		if !slices.Contains(deps, input.Task) {
			deps = append(deps, input.Task)
		}
	}
	return deps
}

func (m *model) graph() []string {
	selected := m.selectedTask()
	if selected.ID == "" {
		return []string{muted.Render("Select a task to inspect its dependencies")}
	}
	tasks := make(map[string]board.Task, len(m.snapshot.Tasks))
	children := make(map[string][]string, len(m.snapshot.Tasks))
	for _, task := range m.snapshot.Tasks {
		tasks[task.ID] = task
		for _, dependency := range graphDependencies(task) {
			children[dependency] = append(children[dependency], task.ID)
		}
	}
	blocking := make(map[string]bool, len(selected.WaitingFor))
	for _, id := range selected.WaitingFor {
		blocking[id] = true
	}
	for _, input := range selected.ArtifactInputs {
		if !input.Ready {
			blocking[input.Task] = true
		}
	}
	rows := []string{primary.Render("› "+CleanText(m.taskLabel(selected.ID))) + "  " + taskStyle(selected).Render(CleanText(stateLabel(selected.State)))}
	rows = append(rows, "", accent.Render("Upstream · Depends on"))
	rows = append(rows, m.graphTree(selected.ID, tasks, func(id string) []string {
		return graphDependencies(tasks[id])
	}, blocking)...)
	rows = append(rows, "", accent.Render("Downstream · Required by"))
	rows = append(rows, m.graphTree(selected.ID, tasks, func(id string) []string {
		return children[id]
	}, nil)...)
	return rows
}

func (m *model) graphTree(root string, tasks map[string]board.Task, neighbors func(string) []string, blocking map[string]bool) []string {
	var rows []string
	seen := map[string]bool{root: true}
	var visit func(string, string)
	visit = func(id, prefix string) {
		edges := neighbors(id)
		for i, edge := range edges {
			branch, nested := "├─ ", "│  "
			if i == len(edges)-1 {
				branch, nested = "└─ ", "   "
			}
			task, known := tasks[edge]
			label := shortID(edge)
			if known {
				label = m.taskLabel(task.ID)
			}
			suffix := ""
			if known {
				suffix = "  " + taskStyle(task).Render(CleanText(stateLabel(task.State)))
			}
			if blocking[edge] {
				suffix += " · " + notice.Render("Blocking")
			}
			if seen[edge] {
				suffix += " · " + muted.Render("Shown above")
			}
			rows = append(rows, muted.Render(prefix+branch)+CleanText(label)+suffix)
			if seen[edge] {
				continue
			}
			seen[edge] = true
			indent := prefix + nested
			if ansi.StringWidth(indent) > 23 {
				indent = "  … " + ansi.TruncateLeft(indent, 23, "")
			}
			visit(edge, indent)
		}
	}
	visit(root, "  ")
	if len(rows) == 0 {
		rows = append(rows, muted.Render("  None"))
	}
	return rows
}

func (m *model) events() []string {
	if len(m.snapshot.Events) == 0 {
		return []string{muted.Render("No activity recorded for this team")}
	}
	rows := make([]string, 0, len(m.snapshot.Events))
	for _, event := range m.snapshot.Events {
		var label, actor string
		if event.Task != "" {
			label = m.taskLabel(event.Task)
		}
		if event.Worker != "" {
			actor = fallback(m.workerName(m.findWorker(event.Worker)), shortID(event.Worker))
		}
		when := "—"
		at := unixTime(event.Time)
		if !at.IsZero() {
			layout := "15:04:05"
			if at.Format("2006-01-02") != m.now.Format("2006-01-02") {
				layout = "Jan 02 15:04"
			}
			when = at.Format(layout)
		}
		row := muted.Render(when) + "  " + primary.Render(CleanText(wordsLabel(event.Kind)))
		for _, field := range []string{label, actor, event.Text} {
			if field != "" {
				row += "  ·  " + CleanText(field)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func helpRows() []string {
	return []string{
		detail("j / k / ↑ / ↓", "Move down or up. Try 5j to move five rows"),
		detail("gg / G", "First or last row. Try 12G to jump to row 12"),
		detail("Ctrl+F / Ctrl+B", "Page down or up, like Page Down / Page Up"),
		detail("l / o", "Open a team or inspect the selected task or worker"),
		detail("h", "Go back inside a team. Toggle history in the team list"),
		detail("↑ / ↓ in Chat", "Switch task conversations. Above the first task is All conversations"),
		detail("t / w / i", "Tasks / Workers / Team details"),
		detail("J / K or ] / [", "Jump to next or previous message/card in Chat or Discussion Chatroom"),
		detail("Space / z / Click", "Collapse or expand the selected (or clicked) message card in Chat or Chatroom"),
		detail("Enter", "Open message, select task, focus worker, or preview selected file"),
		detail("x", "Open actions for the current selection. Review the target and press y to confirm"),
		detail("p / r", "Browse documents or results. Press Enter or click a file to preview it"),
		detail("c", "Show proposal discussions, stance matrix and Enter for single-discussion chatroom"),
		detail("f / G / O / R in chat", "Toggle full/compact (f), follow live tail (G), load older history (O), or retry failed previews (R)"),
		detail("p in preview", "Open the current file read-only in your default editor"),
		detail("d", "Show details"),
		detail("g", "Press once to show task dependencies"),
		detail("e", "Show recent activity"),
		detail("b", "Toggle tasks requiring attention"),
		detail("/", "Filter the team list or the task and worker lists"),
		detail("n / N", "Next or previous match in the filtered list"),
		detail("/ then Esc", "Clear the filter"),
		detail("a", "Choose another team"),
		detail("Esc / q", "Go back one level or quit from the team list"),
		detail("Ctrl+D / Ctrl+C", "Exit the dashboard from any view"),
	}
}
