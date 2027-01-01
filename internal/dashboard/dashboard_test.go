package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type fixtureClient struct {
	watched chan struct {
		team    string
		version int64
	}
	focused      [2]string
	openedPlan   string
	openedDigest string
}

func fixtureTeams() []board.Summary {
	return []board.Summary{{ID: "g1", Title: "Team One", Running: 1}, {ID: "g2", Title: "Team Two", Waiting: 1}}
}

func (*fixtureClient) WatchList(context.Context, int64) ([]board.Summary, int64, error) {
	return fixtureTeams(), 0, nil
}

type pickerClient struct {
	fixtureClient
	teams []board.Summary
	after int64
}

func (c *pickerClient) WatchList(_ context.Context, after int64) ([]board.Summary, int64, error) {
	c.after = after
	return c.teams, after + 1, nil
}

func TestReviewLoopDisplay(t *testing.T) {
	m := newModel(t.Context(), &fixtureClient{}, "g", false)
	t.Cleanup(m.cancel)
	task := board.Task{ID: "w", Title: "Writer", State: "review", ReviewRound: 2, Reviewer: "a", ReviewPaused: true, ReviewHistory: []board.ReviewRound{{Commit: "abc123456789", Verdict: "gaps", Report: "r123"}, {Commit: "def456789101"}}}
	m.snapshot.Tasks = []board.Task{task}
	m.snapshot.Workers = []board.Worker{{ID: "a", Provider: "agy"}}
	m.indexLabels()
	m.attention = true
	if len(m.visibleTasks()) != 1 || !strings.Contains(ansi.Strip(m.taskRow(task, 100)), "Paused") {
		t.Fatal("review pause hidden from attention list")
	}
	var text string
	for _, line := range m.taskDetailLines(task) {
		if strings.HasSuffix(strings.TrimSpace(ansi.Strip(line.text)), "·") {
			t.Fatal(line.text)
		}
		text += ansi.Strip(line.text) + "\n"
	}
	for _, want := range []string{"Review round", "2 · agy", "paused", "gaps", "abc12345", "r123", "pending"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
}

func TestPickerFollowsTeamActivityWithoutInput(t *testing.T) {
	for _, history := range []bool{false, true} {
		client := &pickerClient{}
		m := newModel(t.Context(), client, "", history)
		t.Cleanup(m.cancel)
		cmd := m.refresh()
		refresh := func(after int64, teams ...board.Summary) string {
			t.Helper()
			client.teams = teams
			if cmd == nil {
				t.Fatal("picker stopped watching")
			}
			msg := cmd()
			if _, ok := msg.(listMsg); !ok || client.after != after {
				t.Fatalf("expected list watch after %d, got %T after %d", after, msg, client.after)
			}
			cmd = m.send(msg)
			return ansi.Strip(m.View())
		}
		refresh(-1)
		team := board.Summary{ID: "g1", TeamTitle: "Build", Total: 1, Running: 1}
		if view := refresh(0, team); !strings.Contains(view, "Build") || m.selectedTeam() != "g1" {
			t.Fatalf("new team missing from picker: %s", view)
		}
		team.Running, team.Done = 0, 1
		view := refresh(1, team)
		if m.showHistory != history || strings.Contains(view, "Build") != history || strings.Contains(view, "1/1 done") != history {
			t.Fatalf("picker did not reflect completion (history=%t): %s", history, view)
		}
	}
}

func (f *fixtureClient) Watch(ctx context.Context, team, task string, version int64) (board.Snapshot, error) {
	if f.watched != nil {
		f.watched <- struct {
			team    string
			version int64
		}{team, version}
		<-ctx.Done()
		return board.Snapshot{}, ctx.Err()
	}
	return fixtureSnapshot(), nil
}

func (f *fixtureClient) Focus(_ context.Context, session, block string) error {
	f.focused = [2]string{session, block}
	return nil
}

func (*fixtureClient) Terminals(context.Context, string, []string) (map[string]string, error) {
	return map[string]string{"block:1": "working"}, nil
}

func (f *fixtureClient) OpenPlan(path, digest string) (*exec.Cmd, func(), error) {
	f.openedPlan = path
	f.openedDigest = digest
	return nil, nil, nil
}

func (*fixtureClient) ChatPage(context.Context, string, string, string, string, int) (board.ChatPage, error) {
	return board.ChatPage{}, nil
}

func fixtureSnapshot() board.Snapshot {
	return board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Team One", Version: 12, Session: "session:1", Total: 3, Done: 1, Blocked: 1, Waiting: 1},
		Tasks: []board.Task{
			{ID: "t1", Key: "schema", Title: "Design schema", State: "done", Worker: "w1"},
			{ID: "t2", Key: "query", Title: "Implement query", State: "blocked", Reason: "Permission missing", Worker: "w1", Dependencies: []string{"t1"}},
			{ID: "t3", Key: "test", Title: "Test query", State: "waiting", Dependencies: []string{"t2"}, WaitingFor: []string{"t2"}},
		},
		Workers: []board.Worker{
			{ID: "w1", Provider: "codex", Block: "block:1", Active: "t2", Online: true},
		},
		Events: []board.Event{
			{Time: 42, Task: "t2", Worker: "w1", Kind: "task.blocked", Text: "Permission missing"},
		},
	}
}

func (m *model) send(msg tea.Msg) tea.Cmd {
	_, cmd := m.Update(msg)
	return cmd
}

func (m *model) key(value rune) tea.Cmd {
	return m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{value}})
}

func fixtureModel(t *testing.T) *model {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := newModel(ctx, &fixtureClient{}, "g1", false)
	m.switchView(tasksPanel)
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: fixtureSnapshot()})
	return m
}

func TestFilterDetailsDependenciesAndTimeline(t *testing.T) {
	m := fixtureModel(t)
	m.key('b')
	if tasks := m.visibleTasks(); len(tasks) != 1 || tasks[0].ID != "t2" {
		t.Fatalf("attention filter matched %+v", tasks)
	}
	m.key('d')
	if got := ansi.Strip(m.View()); !strings.Contains(got, "Permission missing") {
		t.Fatalf("missing task details in %s", got)
	}
	m.key('g')
	m.send(m.pendingG)
	if got := ansi.Strip(m.View()); !strings.Contains(got, "Design schema") || !strings.Contains(got, "Test query") {
		t.Fatalf("missing dependencies in %s", got)
	}
	m.key('e')
	if got := ansi.Strip(m.View()); !strings.Contains(got, "Permission missing") {
		t.Fatalf("missing recent event in %s", got)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEsc})
	m.key('b')
	m.key('/')
	m.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("test")})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if tasks := m.visibleTasks(); len(tasks) != 1 || tasks[0].ID != "t3" {
		t.Fatalf("search matched %+v", tasks)
	}
}

func TestFocusAndWorkerView(t *testing.T) {
	m := fixtureModel(t)
	m.key('w')
	cmd := m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("worker failed to trigger terminal focus")
	}
	m.send(cmd())
	if got := m.client.(*fixtureClient).focused; got != [2]string{"session:1", "block:1"} {
		t.Fatalf("focus = %v", got)
	}
	m.key('t')
	m.key('j')
	m.key('j')
	m.key('d')
	if cmd := m.send(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || !strings.Contains(m.notice, "No worker") {
		t.Fatalf("focus for unassigned task returned a command or lacks an explanation: %q", m.notice)
	}
}

func TestReconnectKeepsSnapshotAndRestartsWithFullVersion(t *testing.T) {
	m := fixtureModel(t)
	m.send(snapshotMsg{team: m.team, generation: m.generation, err: errors.New("socket unavailable")})
	if m.snapshot.Team.Version != 12 || !strings.Contains(m.View(), "Reconnecting") {
		t.Fatalf("stale status and last snapshot should be visible: %s", m.View())
	}

	request := make(chan struct {
		team    string
		version int64
	}, 1)
	m.client = &fixtureClient{watched: request}
	cmd := m.send(retryMsg{generation: m.generation})
	finished := make(chan tea.Msg, 1)
	go func() { finished <- cmd() }()
	select {
	case got := <-request:
		if got.team != "g1" || got.version != -1 {
			t.Fatalf("watch = %+v, want g1 and full snapshot version", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no watch request")
	}
	m.send(tea.KeyMsg{Type: tea.KeyCtrlD})
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("watch should stop when dashboard quits")
	}
}

func TestSelectionSurvivesRefreshAndResize(t *testing.T) {
	m := fixtureModel(t)
	m.key('j')
	snapshot := fixtureSnapshot()
	snapshot.Tasks = []board.Task{snapshot.Tasks[2], snapshot.Tasks[1], snapshot.Tasks[0]}
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: snapshot})
	if selected := m.selectedTask(); selected.ID != "t2" {
		t.Fatalf("selected %+v after refresh", selected)
	}
	m.send(tea.WindowSizeMsg{Width: 34, Height: 11})
	for i, line := range strings.Split(m.View(), "\n") {
		if width := ansi.StringWidth(line); width > 34 || i >= 11 {
			t.Fatalf("line %d exceeds terminal dimensions: %q (%d cells)", i, line, width)
		}
	}
}

func TestTeamPickerCancelsThePriorWatchAndIgnoresLateData(t *testing.T) {
	m := fixtureModel(t)
	request := m.request
	generation := m.generation
	m.key('a')
	if request.Err() == nil {
		t.Fatal("old team watch was not cancelled")
	}
	m.send(snapshotMsg{team: "g1", generation: generation, snapshot: fixtureSnapshot()})
	if m.loaded || m.team != "" {
		t.Fatal("late snapshot changed the team picker")
	}
	teams := fixtureTeams()
	m.send(listMsg{generation: m.generation, teams: teams})
	m.key('j')
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.team != "g2" || m.version != -1 {
		t.Fatalf("selected team %q version %d", m.team, m.version)
	}
}

func TestTeamPickerOpenShortcut(t *testing.T) {
	for _, history := range []bool{false, true} {
		m := newModel(t.Context(), &fixtureClient{}, "", history)
		t.Cleanup(m.cancel)
		if m.key('o') != nil || m.team != "" {
			t.Fatal("empty picker opened a team")
		}
		m.send(listMsg{generation: m.generation, teams: []board.Summary{
			{ID: "first", Total: 1, Running: 1},
			{ID: "past", Total: 1, Cancelled: 1},
			{ID: "active", Total: 1, Waiting: 1},
		}})
		want := "active"
		if history {
			want = "past"
		}
		m.key('j')
		m.key('?')
		if !strings.Contains(m.controls(), "o/Enter Open") || !strings.Contains(m.notice, "o or Enter") {
			t.Errorf("picker does not advertise both open keys: %q, %q", m.controls(), m.notice)
		}
		cmd := m.key('o')
		if cmd == nil || m.team != want || m.showHistory != history {
			t.Fatalf("o opened %q in history mode %t, want %q in mode %t", m.team, m.showHistory, want, history)
		}
		if msg := cmd().(snapshotMsg); msg.team != want || msg.generation != m.generation {
			t.Fatalf("unexpected watch for %q at generation %d", msg.team, msg.generation)
		}
		if m.key('o') != nil {
			t.Fatal("o in a team should not focus a worker")
		}
		m.key('/')
		m.key('o')
		if string(m.searchQuery()) != "o" {
			t.Fatal("o was not entered into the search field")
		}
	}
}

func TestTeamPickerDefaultsToActiveTeamsAndTogglesHistory(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	teams := []board.Summary{
		{ID: "done", Title: "Completed team", Total: 1, Done: 1},
		{ID: "active", Title: "Running team", Total: 1, Running: 1},
		{ID: "cancelled", Title: "Cancelled team", Total: 1, Cancelled: 1},
		{ID: "blocked", Title: "Blocked team", Total: 1, Blocked: 1},
		{ID: "waiting", Title: "Waiting team", Total: 1, Waiting: 1},
		{ID: "failed", Title: "Failed team", Total: 1, Failed: 1},
	}
	m.send(listMsg{generation: m.generation, teams: teams})
	view := ansi.Strip(m.View())
	for _, title := range []string{"Running team", "Blocked team", "Waiting team", "h Show history"} {
		if !strings.Contains(view, title) {
			t.Errorf("active view missing %q in %s", title, view)
		}
	}
	for _, title := range []string{"Completed team", "Cancelled team", "Failed team"} {
		if strings.Contains(view, title) {
			t.Errorf("active view unexpectedly shows %q in %s", title, view)
		}
	}
	if m.selectedTeam() != "active" {
		t.Fatalf("default selected team = %q", m.selectedTeam())
	}
	m.key('h')
	view = ansi.Strip(m.View())
	for _, title := range []string{"Completed team", "Cancelled team", "Failed team", "h Active only"} {
		if !strings.Contains(view, title) {
			t.Errorf("history view missing %q in %s", title, view)
		}
	}
	if m.selectedTeam() != "active" {
		t.Fatalf("selection changed on enabling history: %q", m.selectedTeam())
	}
	m.key('k')
	if m.selectedTeam() != "done" {
		t.Fatalf("history cannot select a completed team: %q", m.selectedTeam())
	}
	m.key('h')
	if m.selectedTeam() != "active" {
		t.Fatalf("selection did not move to a visible active team: %q", m.selectedTeam())
	}
	teams[1].Running, teams[1].Done = 0, 1
	m.send(listMsg{generation: m.generation, teams: teams})
	if m.selectedTeam() != "blocked" {
		t.Fatalf("refreshed selection = %q, want next active team", m.selectedTeam())
	}
	teams[3], teams[4] = teams[4], teams[3]
	m.send(listMsg{generation: m.generation, teams: teams})
	if m.selectedTeam() != "blocked" {
		t.Fatalf("selection after reordering = %q, want prior active team", m.selectedTeam())
	}
}

func TestTeamPickerWithHistoryAndNoActiveTeams(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	team := board.Summary{ID: "done", Title: "Completed team", Total: 1, Done: 1}
	m.send(listMsg{generation: m.generation, teams: []board.Summary{team}})
	rows := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.HasPrefix(rows[0], "Agenta / Active teams") || !strings.HasPrefix(strings.TrimSpace(rows[1]), "TEAM TITLE") ||
		!strings.Contains(rows[1], "CREATED") || strings.Contains(rows[1], "FINISHED") ||
		rows[2] != strings.Repeat("─", m.width) || m.selectedTeam() != "" {
		t.Fatalf("empty active list has an invalid header or selection: %q", rows[:3])
	}
	if strings.TrimSpace(strings.Join(rows[3:len(rows)-1], "\n")) != "" {
		t.Fatalf("empty active list shows body text: %q", rows[3:len(rows)-1])
	}
	if cmd := m.send(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("the empty list unexpectedly opened a team")
	}
	m.key('h')
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.team != "done" {
		t.Fatalf("history selection did not open the completed team: %q", m.team)
	}
	m.key('a')
	if m.selectedTeam() != "done" || !strings.HasPrefix(ansi.Strip(m.View()), "Agenta / All teams") {
		t.Fatalf("history filter was reset on returning to the picker: %s", m.View())
	}
}

func TestTeamPickerCanStartInHistory(t *testing.T) {
	m := newModel(t.Context(), &fixtureClient{}, "", true)
	defer m.cancel()
	m.send(listMsg{generation: m.generation, teams: []board.Summary{{ID: "done", Total: 1, Done: 1}}})
	if m.selectedTeam() != "done" || !strings.HasPrefix(ansi.Strip(m.View()), "Agenta / All teams") {
		t.Fatalf("expected initial history view, got %s", m.View())
	}
}

func TestTeamPickerKeepsHeaderWhenLoadingOrUnavailable(t *testing.T) {
	m := newModel(t.Context(), &fixtureClient{}, "", false)
	defer m.cancel()
	check := func(title, message string) {
		t.Helper()
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		if !strings.HasPrefix(rows[0], title) || !strings.HasPrefix(strings.TrimSpace(rows[1]), "TEAM TITLE") ||
			rows[2] != strings.Repeat("─", m.width) || rows[3] != message {
			t.Fatalf("want header and message %q, got %q", message, rows[:4])
		}
	}
	check("Agenta / Active teams", "Waiting for the Agenta service")
	m.send(listMsg{generation: m.generation, err: errors.New("Service unavailable")})
	check("Agenta / Active teams", "Service unavailable")
	m.send(listMsg{generation: m.generation})
	m.key('h')
	check("Agenta / All teams", "No Agenta teams yet")
}

func TestWorkerListDistinguishesDuplicateNames(t *testing.T) {
	m := fixtureModel(t)
	snapshot := fixtureSnapshot()
	snapshot.Workers = append(snapshot.Workers, board.Worker{ID: "w2", Provider: "codex", Online: true})
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: snapshot})
	m.key('w')
	got := ansi.Strip(m.View())
	for _, want := range []string{"codex (w1)", "codex (w2)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker list missing %q in %s", want, got)
		}
	}
}

type terminalFixture struct {
	fixtureClient
	blocks []string
}

func (f *terminalFixture) Terminals(_ context.Context, _ string, blocks []string) (map[string]string, error) {
	f.blocks = blocks
	return map[string]string{}, nil
}

func TestOverviewShowsTaskNumbersAndBlockedTerminal(t *testing.T) {
	m := fixtureModel(t)
	m.send(tea.WindowSizeMsg{Width: 132, Height: 25})
	m.send(terminalsMsg{generation: m.generation, states: map[string]string{"block:1": "blocked"}})
	view := ansi.Strip(m.View())
	for _, want := range []string{"T1  Design schema", "T2  Implement query", "Rex blocked"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in %s", want, view)
		}
	}
	m.key('b')
	if !strings.Contains(ansi.Strip(m.View()), "T2  Implement query") {
		t.Error("filter changed task numbers")
	}
	m.key('w')
	m.key('d')
	if !strings.Contains(ansi.Strip(m.View()), "Activity  Waiting") {
		t.Error("terminal status changed the worker lifecycle")
	}
	m.key('e')
	if got := ansi.Strip(m.View()); !strings.Contains(got, "codex") || !strings.Contains(got, "Implement query") {
		t.Errorf("event missing actor or task: %s", got)
	}
}

func TestTeamHeaderIdentifiesMainSessionWithoutWorkspace(t *testing.T) {
	m := fixtureModel(t)
	m.key('i')
	m.send(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.snapshot.Team.Title = "Review the release"
	m.snapshot.Team.MainAgent = "Codex"
	m.snapshot.Team.MainSession = "12345678-abcd-4321-8765-123456789abc"
	m.snapshot.Team.Session = "session:rex-workers"
	m.snapshot.Team.Directory = "/src/meshx"
	view := ansi.Strip(m.View())
	for _, want := range []string{"Review the release", "Codex", m.snapshot.Team.MainSession} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	m.send(tea.WindowSizeMsg{Width: 56, Height: 16})
	if narrow := ansi.Strip(m.View()); !strings.Contains(narrow, m.snapshot.Team.MainSession) {
		t.Fatalf("main ID truncated in the team view: %s", narrow)
	}
	m.snapshot.Team.Title = ""
	view = ansi.Strip(m.View())
	if strings.Contains(view, "meshx") || strings.Contains(view, "session:rex-workers") || strings.Count(view, m.snapshot.Team.ID) != 1 {
		t.Fatalf("an untitled team should show its ID exactly once: %s", view)
	}
}

func TestTeamTitlesDistinguishWorkInOneConversation(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.key('h')
	var teams []board.Summary
	if err := json.Unmarshal([]byte(`[
  {"id":"index","title":"Performance review","main_session":"same","team_title":"SQL tuning","total":1,"done":1},
  {"id":"tree","title":"Performance review","main_session":"same","team_title":"Lazy trees","total":1,"cancelled":1}
]`), &teams); err != nil {
		t.Fatal(err)
	}
	m.send(listMsg{generation: m.generation, teams: teams})
	for _, width := range []int{156, 80, 36} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 17})
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "TEAM TITLE") || strings.Contains(view, "Performance review") ||
			!strings.Contains(view, "SQL tuning") || !strings.Contains(view, "Lazy trees") {
			t.Fatalf("teams share a label at width %d:\n%s", width, view)
		}
	}
	m.send(tea.WindowSizeMsg{Width: 80, Height: 17})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: board.Snapshot{Team: teams[0]}})
	m.key('i')
	view := ansi.Strip(m.View())
	for _, want := range []string{"Agenta / SQL tuning", "Team title  SQL tuning", "Main session title  Performance review", "Main session ID  same"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in team details:\n%s", want, view)
		}
	}
}

func TestTeamDetailsAlwaysLabelBothTitles(t *testing.T) {
	m := fixtureModel(t)
	m.key('i')
	for _, tc := range []struct {
		team, session, wantTeam, wantSession string
	}{
		{"Check plans", "Release review", "Check plans", "Release review"},
		{"Release", "Release", "Release", "Release"},
		{"", "Parent only", "Parent only", "Parent only"},
		{"Tasks only", "", "Tasks only", "—"},
		{"", "", "—", "—"},
	} {
		snapshot := fixtureSnapshot()
		snapshot.Team.TeamTitle, snapshot.Team.Title = tc.team, tc.session
		m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: snapshot})
		for _, width := range []int{156, 42} {
			m.send(tea.WindowSizeMsg{Width: width, Height: 18})
			view := ansi.Strip(m.View())
			for _, field := range []string{"Team title  " + tc.wantTeam, "Main session title  " + tc.wantSession} {
				if strings.Count(view, field) != 1 {
					t.Fatalf("expected one %q at width %d:\n%s", field, width, view)
				}
			}
		}
	}
}

func TestTeamTitleSurvivesNarrowWindowsWithoutConversationTitle(t *testing.T) {
	m := fixtureModel(t)
	team := board.Summary{ID: "g123", TeamTitle: "Directory pagination and lookup", Total: 1, Running: 1}
	m.key('a')
	m.send(listMsg{generation: m.generation, teams: []board.Summary{team}})
	m.send(tea.WindowSizeMsg{Width: 36, Height: 18})
	if got := ansi.Strip(m.View()); !strings.Contains(got, "Directory") || strings.Contains(got, "g123") {
		t.Fatalf("team ID replaced the title: %s", got)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	m.send(snapshotMsg{team: m.team, generation: m.generation, snapshot: board.Snapshot{Team: team}})
	m.key('i')
	m.send(tea.WindowSizeMsg{Width: 42, Height: 18})
	if got := ansi.Strip(m.View()); !strings.Contains(got, team.TeamTitle) {
		t.Fatalf("full team title missing from narrow view: %s", got)
	}
}

func TestTeamDetailsShowPickerFieldsAndFullMainSession(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.key('h')
	snap := fixtureSnapshot()
	snap.Team = board.Summary{
		ID: "g1234567890abcdef12345678", Title: "Review release", Total: 3, Done: 3,
		MainAgent: "Codex", MainSession: "12345678-abcd-4321-8765-123456789abc",
		Session: "session:workers", Directory: "/private/project",
		Created:  time.Date(2026, 12, 27, 8, 9, 10, 0, time.Local).Unix(),
		Finished: time.Date(2026, 12, 28, 9, 10, 11, 0, time.Local).Unix(),
	}
	m.send(listMsg{generation: m.generation, teams: []board.Summary{snap.Team}})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	m.send(snapshotMsg{generation: m.generation, team: snap.Team.ID, snapshot: snap})
	m.key('i')
	for _, width := range []int{156, 80, 56, 42} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 20})
		view := ansi.Strip(m.View())
		for _, want := range []string{
			snap.Team.Title, "Team ID  " + snap.Team.ID, "Main agent  Codex",
			"Main session ID", snap.Team.MainSession, "3/3 done",
			"Created  2026-12-27 08:09:10", "Finished  2026-12-28 09:10:11",
		} {
			if !strings.Contains(view, want) {
				t.Fatalf("missing %q at width %d:\n%s", want, width, view)
			}
		}
		if strings.Contains(view, snap.Team.Session) || strings.Contains(view, snap.Team.Directory) {
			t.Fatalf("unexpected worker session or directory:\n%s", view)
		}
	}
}

func TestTeamDetailsRefreshAndMissingMetadata(t *testing.T) {
	m := fixtureModel(t)
	m.key('i')
	snap := fixtureSnapshot()
	view := ansi.Strip(m.View())
	for _, want := range []string{"Team ID  g1", "Main agent  —", "Main session ID  —", "Created  —"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	if strings.Contains(view, "Finished  ") {
		t.Fatal("active teams should not show a finish time")
	}
	snap.Team.Waiting, snap.Team.Blocked, snap.Team.Done = 0, 0, 3
	snap.Team.Version++
	m.send(snapshotMsg{generation: m.generation, team: m.team, snapshot: snap})
	if got := ansi.Strip(m.View()); !strings.Contains(got, "Finished  —") {
		t.Fatalf("finished team with no recorded time: %s", got)
	}
}

func TestTerminalPollingSkipsHistoricalWorkers(t *testing.T) {
	m := fixtureModel(t)
	client := &terminalFixture{}
	m.client = client
	m.snapshot.Workers = append(m.snapshot.Workers, board.Worker{
		ID: "w3", Block: "block:3", Online: false,
	})
	m.readingTerms = false
	m.nextTerminals = time.Time{}
	if cmd := m.readTerminals(); cmd == nil {
		t.Fatal("expected live terminal query")
	} else {
		cmd()
	}
	if len(client.blocks) != 1 || client.blocks[0] != "block:1" {
		t.Fatalf("terminal query included historical workers: %v", client.blocks)
	}
}

func TestOpenAssignmentWithoutImplementationPlan(t *testing.T) {
	m := fixtureModel(t)
	m.send(tea.WindowSizeMsg{Width: 120, Height: 26})
	task := board.Document{Kind: "assignment", Ref: "f1", Task: "t1", Path: "/assignments/g1/t1/task.md", Digest: "first"}
	active := board.Document{Kind: "assignment", Ref: "f2", Task: "t2", Path: "/assignments/g1/t2/task.md", Digest: "second"}
	m.snapshot.Documents = []board.Document{
		{Kind: "result", Task: "t1", Path: "/results/g1/t1/result.md"},
		active, task,
	}
	client := m.client.(*fixtureClient)
	checkOpen := func(cmd tea.Cmd, want board.Document) {
		t.Helper()
		if cmd == nil {
			t.Fatalf("no editor command for %s: %s", want.Task, m.notice)
		}
		m.send(cmd())
		if m.panel == previewPanel {
			if m.previewDoc.Ref != want.Ref {
				t.Fatal("wrong assignment")
			}
			m.send(m.key('p')())
			m.key('q')
		}
		if client.openedPlan != want.Path || client.openedDigest != want.Digest {
			t.Fatalf("opened %q (%s), want %q (%s)", client.openedPlan, client.openedDigest, want.Path, want.Digest)
		}
	}
	for _, want := range []board.Document{task, active} {
		m.key('d')
		view := ansi.Strip(m.View())
		clicked := false
		for y, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "Assignment") && strings.Contains(line, want.Path) {
				checkOpen(m.send(tea.MouseMsg{X: 12, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}), want)
				clicked = true
				break
			}
		}
		if !clicked {
			t.Fatalf("missing assignment link in details:\n%s", view)
		}
		m.key('h')
		m.key('w')
	}
	m.key('t')
	m.key('j')
	m.key('j')
	m.key('d')
	if strings.Contains(ansi.Strip(m.View()), "task.md") {
		t.Fatal("task without documents shows another task's assignment")
	}
}

func TestDetailsClickOpensPlanReadOnly(t *testing.T) {
	const planPath = "/tmp/agenta/plans/g1/pplan1/v1/plan.md"
	m := fixtureModel(t)
	snap := fixtureSnapshot()
	snap.Documents = []board.Document{{Kind: "assignment", Ref: "f1", Task: "t1", Path: "/assignments/g1/t1/task.md"}}
	snap.Documents = append(snap.Documents, board.Document{Ref: "pplan1", Kind: "plan", Version: 1, Path: planPath})
	snap.Tasks[0].PlanRef = "pplan1"
	snap.Tasks[0].PlanVersion = 1
	snap.Tasks[0].PlanPath = planPath
	snap.Tasks[1].PlanRef = "pplan1"
	snap.Tasks[1].PlanVersion = 1
	snap.Tasks[1].PlanPath = planPath
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.send(tea.WindowSizeMsg{Width: 120, Height: 24})

	// Wide-screen overview preview shows Plan and opens it when clicked.
	overviewLines := strings.Split(ansi.Strip(m.View()), "\n")
	previewY := -1
	for i, line := range overviewLines {
		if strings.Contains(line, "plan.md") {
			previewY = i
			break
		}
	}
	if previewY < 0 {
		t.Fatalf("expected plan link in overview preview:\n%s", strings.Join(overviewLines, "\n"))
	}
	cmd := m.send(tea.MouseMsg{X: 10, Y: previewY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if cmd == nil {
		t.Fatal("clicking plan row in overview preview did not trigger OpenPlan")
	}
	m.send(cmd())
	fc := m.client.(*fixtureClient)
	if fc.openedPlan != planPath {
		t.Fatalf("openedPlan = %q, want %q", fc.openedPlan, planPath)
	}
	fc.openedPlan = ""

	// Clicking a non-plan row should do nothing.
	if cmd := m.send(tea.MouseMsg{X: 4, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}); cmd != nil {
		t.Fatal("clicking header unexpectedly triggered an action")
	}

	// Open Details panel and click the Plan row.
	m.key('d')
	detailLines := strings.Split(ansi.Strip(m.View()), "\n")
	planY := -1
	for i, line := range detailLines {
		if strings.Contains(line, "plan.md") {
			planY = i
			break
		}
	}
	if planY < 0 {
		t.Fatalf("expected plan row in details view:\n%s", strings.Join(detailLines, "\n"))
	}
	cmd = m.send(tea.MouseMsg{X: 10, Y: planY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if cmd == nil {
		t.Fatal("clicking plan row in details view did not trigger OpenPlan")
	}
	m.send(cmd())
	if m.panel != previewPanel || m.previewDoc.Ref != "pplan1" {
		t.Fatal(m.View())
	}
	m.send(m.key('p')())
	m.key('q')
	if fc.openedPlan != planPath {
		t.Fatalf("details click openedPlan = %q, want %q", fc.openedPlan, planPath)
	}
	fc.openedPlan = ""

	// Even with a plan attached, p browses the team's documents.
	if cmd := m.key('p'); cmd != nil || m.panel != plansPanel {
		t.Fatal("p in details should browse documents")
	}

	m.key('h')
	m.key('w')
	m.key('d')
	if got := ansi.Strip(m.View()); !strings.Contains(got, "plan.md") {
		t.Fatalf("worker details missing active task plan:\n%s", got)
	}
	if cmd := m.key('r'); cmd != nil || m.panel != resultsPanel {
		t.Fatal("r in worker details should browse results")
	}

	// Narrow wrapped and scrolled details keep click hit-testing aligned.
	m.key('h')
	m.key('t')
	m.key('d')
	m.send(tea.WindowSizeMsg{Width: 36, Height: 14})
	m.key('j')
	narrowLines := strings.Split(ansi.Strip(m.View()), "\n")
	wrappedY := -1
	for i, line := range narrowLines {
		if strings.Contains(line, "/v1/plan.") {
			wrappedY = i
		}
	}
	if wrappedY < 0 {
		t.Fatalf("expected wrapped plan line in narrow scrolled details:\n%s", strings.Join(narrowLines, "\n"))
	}
	cmd = m.send(tea.MouseMsg{X: 4, Y: wrappedY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if cmd == nil {
		t.Fatal("clicking wrapped scrolled plan line did not trigger OpenPlan")
	}
	m.send(cmd())
	if m.panel != previewPanel || m.previewDoc.Ref != "pplan1" {
		t.Fatal(m.View())
	}
	m.send(m.key('p')())
	m.key('q')
	if fc.openedPlan != planPath {
		t.Fatalf("wrapped click openedPlan = %q, want %q", fc.openedPlan, planPath)
	}
}

func (f *fixtureClient) Preview(doc board.Document) (string, error) { return "body of " + doc.Ref, nil }

func TestDocumentBrowser(t *testing.T) {
	m := fixtureModel(t)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 22})
	m.snapshot.Documents = []board.Document{{Kind: "section", Ref: "f1", Name: "sections/api.md", State: "approved", Version: 2, Path: "api.md"}, {Kind: "result", Ref: "r1", Name: "result.md", Path: "result.md"}}
	m.key('p')
	if got := m.View(); !strings.Contains(got, "sections/api.md") || !strings.Contains(got, "approved") || strings.Contains(got, "body of") {
		t.Fatal(got)
	}
	cmd := m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no preview")
	}
	m.send(cmd())
	if !strings.Contains(m.View(), "body of f1") {
		t.Fatal(m.View())
	}
	m.key('q')
	m.key('r')
	if !strings.Contains(m.View(), "result.md") || strings.Contains(m.View(), "api.md") {
		t.Fatal(m.View())
	}
	if cmd := m.key('p'); cmd != nil || m.panel != plansPanel {
		t.Fatal("p in the results list should switch to documents")
	}
}

func TestLowercaseDocumentShortcuts(t *testing.T) {
	for _, tc := range []struct {
		key   rune
		list  panel
		title string
		want  board.Document
	}{
		{'p', plansPanel, "DOCUMENTS", board.Document{Kind: "assignment", Ref: "a2", Name: "task.md", Path: "t2/task.md", Digest: "assignment"}},
		{'r', resultsPanel, "RESULTS", board.Document{Kind: "result", Ref: "r2", Name: "result.md", Path: "t2/result.md", Digest: "report"}},
	} {
		t.Run(tc.title, func(t *testing.T) {
			m := fixtureModel(t)
			m.send(tea.WindowSizeMsg{Width: 120, Height: 26})
			m.snapshot.Documents = []board.Document{
				{Kind: "plan", Ref: "p1", Name: "plan.md", Path: "plan.md"},
				{Kind: "result", Ref: "r1", Name: "result.md", Path: "t1/result.md"},
				tc.want,
			}
			if cmd := m.key(unicode.ToUpper(tc.key)); cmd != nil || m.panel != tasksPanel {
				t.Fatalf("only lowercase %c should open %s", tc.key, tc.title)
			}
			if cmd := m.key(tc.key); cmd != nil || m.panel != tc.list || !strings.Contains(m.View(), tc.title) {
				t.Fatalf("%c should show %s without opening the editor", tc.key, tc.title)
			}
			m.key('j')
			cmd := m.send(tea.KeyMsg{Type: tea.KeyEnter})
			if cmd == nil || m.panel != previewPanel {
				t.Fatal("Enter did not preview the selected file")
			}
			m.send(cmd())
			if !strings.Contains(m.View(), "body of "+tc.want.Ref) {
				t.Fatal(m.View())
			}
			cmd = m.key('p')
			if cmd == nil {
				t.Fatal("p in preview did not open the editor")
			}
			m.send(cmd())
			client := m.client.(*fixtureClient)
			if client.openedPlan != tc.want.Path || client.openedDigest != tc.want.Digest {
				t.Fatalf("wrong editor file: %q (%s)", client.openedPlan, client.openedDigest)
			}
			m.send(tea.KeyMsg{Type: tea.KeyEsc})
			if m.panel != tc.list || m.fileIndex != 1 {
				t.Fatal("Esc did not restore the selection")
			}
			m.key('/')
			m.key('p')
			m.key('r')
			if m.panel != tc.list || string(m.fileQuery) != "pr" {
				t.Fatal("shortcuts interrupted file search")
			}
		})
	}
}

func TestFocusErrorNoticeWrapsWithoutTruncation(t *testing.T) {
	m := fixtureModel(t)
	m.send(tea.WindowSizeMsg{Width: 72, Height: 20})
	m.send(focusMsg{
		generation: m.generation,
		err:        errors.New("Rex.app is not accepting actions. Turn on Remote Control in its Settings under General."),
	})
	view := ansi.Strip(m.View())
	normalized := strings.Join(strings.Fields(view), " ")
	for _, want := range []string{"Cannot open terminal", "Rex.app is not accepting actions.", "Turn on Remote Control in its Settings under General."} {
		if !strings.Contains(normalized, want) {
			t.Fatalf("wrapped notice missing %q:\n%s", want, view)
		}
	}
	lines := strings.Split(view, "\n")
	if len(lines) != 20 {
		t.Fatalf("rendered %d lines, want 20", len(lines))
	}
	for i, line := range lines {
		if width := ansi.StringWidth(line); width > 72 {
			t.Fatalf("line %d exceeds terminal width: %q (%d cells)", i, line, width)
		}
	}
}
