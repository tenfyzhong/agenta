package dashboard

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func panelName(p panel) string {
	switch p {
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

func (m *model) document() []string {
	var rows []string
	switch m.panel {
	case detailsPanel:
		if m.list == workersPanel {
			rows = m.workerDetails(m.selectedWorker())
		} else {
			rows = m.taskDetails(m.selectedTask())
		}
	case graphPanel:
		rows = m.graph()
	case eventsPanel:
		rows = m.events()
	default:
		rows = helpRows()
	}
	var wrapped []string
	for _, row := range rows {
		wrapped = append(wrapped, strings.Split(ansi.Wrap(row, max(1, m.width), ""), "\n")...)
	}
	return wrapped
}

func detail(label, value string) string {
	return muted.Render(label+"  ") + CleanText(fallback(value, "—"))
}

// Keep identifiers together when they fit on a line of their own.
func (m *model) teamDetails(width int, titleClipped bool) []string {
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
	add("Team ID", team.ID)
	add("Main agent", team.MainAgent)
	add("Main session ID", team.MainSession)
	flush()
	if titleClipped {
		add("Team title", team.DisplayTitle())
		flush()
	}
	if team.HasDistinctSessionTitle() {
		add("Main session title", team.Title)
		flush()
	}
	add("Created", fullTime(team.Created))
	if m.showHistory || !team.Active() {
		add("Finished", fullTime(team.Finished))
	}
	flush()
	return rows
}

func (m *model) taskDetails(task board.Task) []string {
	if task.ID == "" {
		return []string{muted.Render("Select a task to view details")}
	}
	worker := m.findWorker(task.Worker)
	state := stateLabel(task.State)
	if task.Hold && task.State != "paused" {
		state += " · Held"
	}
	rows := []string{
		primary.Render(CleanText(m.taskLabel(task.ID))),
		detail("Status", state),
	}
	if task.Reason != "" {
		rows = append(rows, detail("Reason", task.Reason))
	}
	rows = append(rows, detail("Worker", m.workerName(worker)), detail("Task ID", task.ID))
	if task.Result != "" {
		rows = append(rows, detail("Result", task.Result))
	}
	if task.Parent != "" {
		rows = append(rows, detail("Parent task", m.taskLabel(task.Parent)))
	}
	if task.Branch != "" {
		rows = append(rows, detail("Branch", task.Branch))
	}
	if task.Commit != "" {
		rows = append(rows, detail("Commit", task.Commit))
	}
	if len(task.Dependencies) > 0 {
		rows = append(rows, detail("Depends on", m.taskLabels(task.Dependencies)))
	}
	if len(task.WaitingFor) > 0 {
		rows = append(rows, detail("Waiting for", m.taskLabels(task.WaitingFor)))
	}
	rows = append(rows,
		detail("Created", fullTime(task.Created)),
		detail("Assigned", fullTime(task.Assigned)),
		detail("Started", fullTime(task.Started)),
		detail("Finished", fullTime(task.Finished)),
		detail("Elapsed since start", durationLabel(unixTime(task.Started), unixTime(task.Finished), m.now)),
	)
	if worker.Active != "" && worker.Active != task.ID {
		rows = append(rows, detail("Worker is now assigned to", m.taskLabel(worker.Active)))
	}
	return rows
}

func (m *model) workerDetails(worker board.Worker) []string {
	if worker.ID == "" {
		return []string{muted.Render("Select a worker to view details")}
	}
	terminal := fallback(m.terminalStates[worker.Block], worker.Terminal)
	if worker.Block == "" || !worker.Online {
		terminal = "Unavailable"
	} else if terminal == "" {
		terminal = "Unknown"
	} else {
		terminal = wordsLabel(terminal)
	}
	rows := []string{
		primary.Render(CleanText(m.workerName(worker))),
		detail("Activity", worker.Activity()),
		detail("Current task", m.taskLabel(worker.Active)),
		detail("Worker ID", worker.ID),
		detail("Provider", worker.Provider),
		detail("Role", worker.Role),
		detail("Model", worker.Model),
		detail("Effort", worker.Effort),
		detail("Mode", worker.Mode),
		detail("Directory", worker.Directory),
		detail("Terminal", terminal),
		detail("Completed tasks", fmt.Sprint(worker.Completed)),
		detail("Last activity", fullTime(worker.Updated)),
	}
	if worker.Held && worker.Activity() != "Held" {
		rows = append(rows, detail("Delivery", "Held"))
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

func (m *model) graph() []string {
	selected := m.selectedTask()
	if selected.ID == "" {
		return []string{muted.Render("Select a task to inspect its dependencies")}
	}
	tasks := make(map[string]board.Task, len(m.snapshot.Tasks))
	children := make(map[string][]string, len(m.snapshot.Tasks))
	for _, task := range m.snapshot.Tasks {
		tasks[task.ID] = task
		for _, dependency := range task.Dependencies {
			children[dependency] = append(children[dependency], task.ID)
		}
	}
	blocking := make(map[string]bool, len(selected.WaitingFor))
	for _, id := range selected.WaitingFor {
		blocking[id] = true
	}
	rows := []string{primary.Render("› "+CleanText(m.taskLabel(selected.ID))) + "  " + taskStyle(selected).Render(CleanText(stateLabel(selected.State)))}
	rows = append(rows, "", accent.Render("Upstream · Depends on"))
	rows = append(rows, m.graphTree(selected.ID, tasks, func(id string) []string {
		return tasks[id].Dependencies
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
		detail("Tab", "Switch between Tasks and Workers"),
		detail("Enter", "Open the selected worker terminal"),
		detail("d", "Show details"),
		detail("g", "Press once to show task dependencies"),
		detail("e", "Show recent activity"),
		detail("b", "Toggle tasks requiring attention"),
		detail("/", "Filter the team list or the task and worker lists"),
		detail("n / N", "Next or previous match in the filtered list"),
		detail("Esc", "Return to the list or clear search"),
		detail("a", "Choose another team"),
		detail("q", "Go back one level or quit from the team list"),
		detail("Ctrl+D / Ctrl+C", "Exit the dashboard from any view"),
	}
}
