// Package dashboard renders the local Agenta team monitor.
package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/tenfyzhong/agenta/internal/board"
)

type Client interface {
	List(context.Context) ([]board.Summary, error)
	Watch(ctx context.Context, team string, version int64) (board.Snapshot, error)
	Focus(ctx context.Context, session, block string) error
	Terminals(ctx context.Context, session string, blocks []string) (map[string]string, error)
}

func Run(ctx context.Context, client Client, team string, showHistory bool) error {
	m := newModel(ctx, client, team, showHistory)
	defer m.cancel()
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithAltScreen()).Run()
	return err
}

type panel uint8

const (
	tasksPanel panel = iota
	workersPanel
	detailsPanel
	graphPanel
	eventsPanel
	helpPanel
)

type model struct {
	ctx       context.Context
	request   context.Context
	cancel    context.CancelFunc
	stopWatch context.CancelFunc
	client    Client

	team       string
	generation int
	snapshot   board.Snapshot
	version    int64
	retries    int
	loaded     bool
	problem    error
	lastGood   time.Time
	now        time.Time

	teams        []board.Summary
	pickerTeams  []board.Summary
	pickerWidths teamWidths
	showHistory  bool

	width, height  int
	panel, list    panel
	task, worker   string
	picker         int
	scroll         int
	attention      bool
	editing        bool
	query          []rune
	notice         string
	focusPending   bool
	terminalStates map[string]string
	workerNames    map[string]string
	taskLabelsByID map[string]string
	nextTerminals  time.Time
	readingTerms   bool
}

type snapshotMsg struct {
	team       string
	generation int
	snapshot   board.Snapshot
	err        error
}

type listMsg struct {
	generation int
	teams      []board.Summary
	err        error
}

type retryMsg struct{ generation int }
type tickMsg time.Time
type focusMsg struct {
	generation int
	label      string
	note       string
	err        error
}

type terminalsMsg struct {
	generation int
	states     map[string]string
}

func newModel(ctx context.Context, client Client, team string, showHistory bool) *model {
	ctx, cancel := context.WithCancel(ctx)
	m := &model{ctx: ctx, cancel: cancel, client: client, showHistory: showHistory, width: 100, height: 30, now: time.Now()}
	m.setTeam(team)
	return m
}

func (m *model) setTeam(team string) {
	if m.stopWatch != nil {
		m.stopWatch()
	}
	m.request, m.stopWatch = context.WithCancel(m.ctx)
	m.generation++
	m.team, m.version = team, -1
	m.retries, m.loaded, m.problem, m.lastGood = 0, false, nil, time.Time{}
	m.snapshot = board.Snapshot{}
	m.workerNames = nil
	m.panel, m.list, m.scroll = tasksPanel, tasksPanel, 0
	m.task, m.worker, m.notice = "", "", ""
	m.editing, m.attention, m.query = false, false, nil
	m.readingTerms, m.terminalStates, m.nextTerminals = false, nil, time.Time{}
	m.focusPending = false
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(tea.SetWindowTitle("Agenta Dashboard"), tick(), m.refresh())
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) refresh() tea.Cmd {
	ctx, team, generation, version, client := m.request, m.team, m.generation, m.version, m.client
	if team == "" {
		return func() tea.Msg {
			teams, err := client.List(ctx)
			return listMsg{generation: generation, teams: teams, err: err}
		}
	}
	return func() tea.Msg {
		snapshot, err := client.Watch(ctx, team, version)
		return snapshotMsg{team: team, generation: generation, snapshot: snapshot, err: err}
	}
}

func (m *model) scheduleRefresh(delay time.Duration) tea.Cmd {
	generation := m.generation
	return tea.Tick(delay, func(time.Time) tea.Msg { return retryMsg{generation: generation} })
}

func (m *model) failed(err error) tea.Cmd {
	m.problem, m.version = err, -1
	m.retries = min(m.retries+1, 4)
	return m.scheduleRefresh(time.Second << (m.retries - 1))
}

func (m *model) connected() {
	m.loaded, m.problem, m.retries = true, nil, 0
	m.lastGood = time.Now()
}

func (m *model) readTerminals() tea.Cmd {
	if m.readingTerms || m.nextTerminals.After(m.now) || m.snapshot.Team.Session == "" {
		return nil
	}
	var blocks []string
	for _, worker := range m.snapshot.Workers {
		if worker.Online && worker.Block != "" {
			blocks = append(blocks, worker.Block)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	m.readingTerms = true
	m.nextTerminals = m.now.Add(4 * time.Second)
	generation, request, client, session := m.generation, m.request, m.client, m.snapshot.Team.Session
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(request, 3*time.Second)
		defer cancel()
		states, err := client.Terminals(ctx, session, blocks)
		if err != nil {
			states = nil
		}
		return terminalsMsg{generation: generation, states: states}
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		return m, m.handleKey(msg)
	case tickMsg:
		m.now = time.Time(msg)
		return m, tea.Batch(tick(), m.readTerminals())
	case snapshotMsg:
		if msg.generation != m.generation || msg.team != m.team {
			break
		}
		if msg.err != nil {
			return m, m.failed(msg.err)
		}
		m.snapshot, m.version = msg.snapshot, msg.snapshot.Team.Version
		m.indexLabels()
		m.connected()
		m.syncSelection()
		return m, tea.Batch(m.refresh(), m.readTerminals())
	case listMsg:
		if msg.generation != m.generation {
			break
		}
		if msg.err != nil {
			return m, m.failed(msg.err)
		}
		selected := m.selectedTeam()
		m.teams = msg.teams
		m.pickerWidths = measureTeams(msg.teams)
		m.updateTeamPicker(selected)
		m.connected()
		return m, m.scheduleRefresh(2 * time.Second)
	case retryMsg:
		if msg.generation == m.generation {
			return m, m.refresh()
		}
	case terminalsMsg:
		if msg.generation == m.generation {
			m.terminalStates = msg.states
			m.readingTerms = false
		}
	case focusMsg:
		if msg.generation == m.generation {
			m.focusPending = false
			if msg.err != nil {
				m.notice = "Cannot open terminal · " + msg.err.Error()
			} else if msg.note != "" {
				m.notice = msg.note
			} else {
				m.notice = "Opened " + msg.label
			}
		}
	}
	return m, nil
}

func (m *model) handleKey(key tea.KeyMsg) tea.Cmd {
	k := key.String()
	m.notice = ""
	if k == "ctrl+c" || k == "ctrl+d" || (k == "q" && m.team == "") {
		m.cancel()
		return tea.Quit
	}
	if m.editing {
		m.handleSearch(key)
		return nil
	}
	if m.team == "" {
		return m.handlePicker(k)
	}
	switch k {
	case "a", "q":
		if k == "q" && m.panel != m.list {
			m.switchView(m.list)
			break
		}
		m.setTeam("")
		return m.refresh()
	case "tab", "shift+tab":
		if m.list == workersPanel {
			m.switchView(tasksPanel)
		} else {
			m.switchView(workersPanel)
		}
	case "esc":
		if m.panel != m.list {
			m.switchView(m.list)
		} else {
			m.query = nil
			m.syncSelection()
		}
	case "d", "g", "e", "?":
		m.switchView(map[string]panel{"d": detailsPanel, "g": graphPanel, "e": eventsPanel, "?": helpPanel}[k])
	case "b":
		m.attention = !m.attention
		m.switchView(tasksPanel)
		m.syncSelection()
	case "/":
		m.editing = true
		m.switchView(m.list)
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-max(1, m.height-12))
	case "pgdown":
		m.move(max(1, m.height-12))
	case "enter":
		if m.panel == tasksPanel || m.panel == workersPanel || m.panel == detailsPanel {
			return m.focus()
		}
	}
	return nil
}

func (m *model) switchView(p panel) {
	m.panel = p
	m.scroll = 0
	if p == tasksPanel || p == workersPanel {
		m.list = p
	}
}

func (m *model) handleSearch(key tea.KeyMsg) {
	switch key.Type {
	case tea.KeyEsc:
		m.query = nil
		m.editing = false
	case tea.KeyEnter:
		m.editing = false
	case tea.KeyBackspace, tea.KeyDelete:
		if n := len(m.query); n > 0 {
			m.query = m.query[:n-1]
		}
	case tea.KeyRunes, tea.KeySpace:
		runes := key.Runes
		if key.Type == tea.KeySpace {
			runes = []rune{' '}
		}
		m.query = append(m.query, runes[:min(len(runes), max(0, 120-len(m.query)))]...)
	}
	m.syncSelection()
}

func (m *model) selectedTeam() string {
	if m.picker < len(m.pickerTeams) && m.picker >= 0 {
		return m.pickerTeams[m.picker].ID
	}
	return ""
}

func (m *model) updateTeamPicker(selected string) {
	if m.showHistory {
		m.pickerTeams = m.teams
	} else {
		m.pickerTeams = nil
		for _, team := range m.teams {
			if team.Active() {
				m.pickerTeams = append(m.pickerTeams, team)
			}
		}
	}
	m.picker = max(0, min(m.picker, len(m.pickerTeams)-1))
	for i, team := range m.pickerTeams {
		if team.ID == selected {
			m.picker = i
			return
		}
	}
}

func (m *model) handlePicker(k string) tea.Cmd {
	switch k {
	case "up", "k":
		m.picker = max(0, m.picker-1)
	case "down", "j":
		m.picker = max(0, min(len(m.pickerTeams)-1, m.picker+1))
	case "h":
		selected := m.selectedTeam()
		m.showHistory = !m.showHistory
		m.updateTeamPicker(selected)
	case "o", "enter":
		if team := m.selectedTeam(); team != "" {
			m.setTeam(team)
			return m.refresh()
		}
	case "?":
		m.notice = "Use j/k to choose a team, o or Enter to open it, or h to toggle history."
	}
	return nil
}

func (m *model) focus() tea.Cmd {
	if m.focusPending {
		return nil
	}
	if m.problem != nil {
		m.notice = "Terminal routing will resume when the service reconnects"
		return nil
	}
	worker, note := m.selectedWorker(), ""
	if m.list == tasksPanel {
		task := m.selectedTask()
		worker = m.findWorker(task.Worker)
		if worker.ID == "" {
			m.notice = "No worker is assigned to this task"
			return nil
		}
		if worker.Active != "" && worker.Active != task.ID {
			note = "Opened worker · now assigned to " + m.taskLabel(worker.Active)
		}
	}
	if worker.Block == "" || m.snapshot.Team.Session == "" {
		m.notice = "This worker has no Rex terminal to open"
		return nil
	}
	m.focusPending = true
	ctx, client, generation := m.request, m.client, m.generation
	session, block, label := m.snapshot.Team.Session, worker.Block, m.workerName(worker)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		err := client.Focus(ctx, session, block)
		return focusMsg{generation: generation, label: label, note: note, err: err}
	}
}

func (m *model) move(delta int) {
	switch m.panel {
	case tasksPanel:
		tasks := m.visibleTasks()
		if len(tasks) > 0 {
			m.task = tasks[moveIndex(indexOfTask(tasks, m.task), delta, len(tasks))].ID
		}
	case workersPanel:
		workers := m.visibleWorkers()
		if len(workers) > 0 {
			m.worker = workers[moveIndex(indexOfWorker(workers, m.worker), delta, len(workers))].ID
		}
	default:
		m.scroll = moveIndex(m.scroll, delta, len(m.document()))
	}
}

func (m *model) syncSelection() {
	tasks := m.visibleTasks()
	workers := m.visibleWorkers()
	if len(tasks) > 0 && indexOfTask(tasks, m.task) < 0 {
		m.task = tasks[0].ID
	}
	if len(workers) > 0 && indexOfWorker(workers, m.worker) < 0 {
		m.worker = workers[0].ID
	}
}

func moveIndex(index, delta, length int) int {
	return max(0, min(index+delta, length-1))
}

func indexOfTask(tasks []board.Task, id string) int {
	for i, task := range tasks {
		if task.ID == id {
			return i
		}
	}
	return -1
}

func indexOfWorker(workers []board.Worker, id string) int {
	for i, worker := range workers {
		if worker.ID == id {
			return i
		}
	}
	return -1
}

func (m *model) visibleTasks() []board.Task {
	query := strings.ToLower(strings.TrimSpace(string(m.query)))
	var visible []board.Task
	for _, task := range m.snapshot.Tasks {
		if m.attention && !task.Hold && !board.NeedsAttention(task.State) {
			continue
		}
		if query != "" {
			worker := m.findWorker(task.Worker)
			if !match(query, m.taskLabel(task.ID), task.Key, task.ID, task.State, task.Reason, m.workerName(worker), worker.Role, worker.Model) {
				continue
			}
		}
		visible = append(visible, task)
	}
	return visible
}

func (m *model) visibleWorkers() []board.Worker {
	query := strings.ToLower(strings.TrimSpace(string(m.query)))
	var visible []board.Worker
	for _, worker := range m.snapshot.Workers {
		if query == "" || match(query, m.workerName(worker), worker.ID, worker.Title, worker.Model, worker.Role, m.taskLabel(worker.Active), worker.Activity()) {
			visible = append(visible, worker)
		}
	}
	return visible
}

func match(query string, fields ...string) bool {
	return strings.Contains(strings.ToLower(strings.Join(fields, " ")), query)
}

func (m *model) selectedTask() board.Task {
	for _, task := range m.visibleTasks() {
		if task.ID == m.task {
			return task
		}
	}
	return board.Task{}
}

func (m *model) selectedWorker() board.Worker {
	for _, worker := range m.visibleWorkers() {
		if worker.ID == m.worker {
			return worker
		}
	}
	return board.Worker{}
}

func (m *model) findWorker(id string) board.Worker {
	for _, worker := range m.snapshot.Workers {
		if worker.ID == id {
			return worker
		}
	}
	return board.Worker{}
}

func (m *model) taskLabel(id string) string {
	if id == "" {
		return "—"
	}
	if label, ok := m.taskLabelsByID[id]; ok {
		return label
	}
	return fmt.Sprintf("Task %s", shortID(id))
}

func (m *model) indexLabels() {
	m.taskLabelsByID = make(map[string]string, len(m.snapshot.Tasks))
	for i, task := range m.snapshot.Tasks {
		m.taskLabelsByID[task.ID] = fmt.Sprintf("T%d  %s", i+1, taskTitle(task))
	}
	counts := make(map[string]int, len(m.snapshot.Workers))
	for _, worker := range m.snapshot.Workers {
		counts[workerLabel(worker)]++
	}
	m.workerNames = make(map[string]string, len(m.snapshot.Workers))
	for _, worker := range m.snapshot.Workers {
		label := workerLabel(worker)
		if counts[label] > 1 {
			label += " (" + shortID(worker.ID) + ")"
		}
		m.workerNames[worker.ID] = label
	}
}

func (m *model) workerName(worker board.Worker) string {
	return fallback(m.workerNames[worker.ID], workerLabel(worker))
}
