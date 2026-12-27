package dashboard

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func TestTeamPickerTimesFollowHistoryAndResize(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	created := time.Date(2026, 12, 27, 9, 8, 7, 0, time.Local).Unix()
	finished := time.Date(2026, 12, 28, 10, 11, 12, 0, time.Local).Unix()
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "live", Title: "Active", MainAgent: "Codex", MainSession: "thread-A", Total: 1, Running: 1, Created: created, Directory: "/work/one"},
		{ID: "done", Title: strings.Repeat("Import 📁 ", 28), MainAgent: "Antigravity", MainSession: "thread-B", Total: 1, Done: 1, Created: created, Finished: finished, Directory: "/work/two"},
		{ID: "old", Title: "Legacy", Total: 1, Cancelled: 1, Updated: finished},
	}})
	for _, tc := range []struct {
		width             int
		created, finished string
	}{
		{156, "2026-12-27 09:08:07", "2026-12-28 10:11:12"},
		{80, "12-27 09:08", "12-28 10:11"},
		{156, "2026-12-27 09:08:07", "2026-12-28 10:11:12"},
	} {
		m.send(tea.WindowSizeMsg{Width: tc.width, Height: 10})
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		assertColumn(t, rows[1], "CREATED", rows[3], tc.created)
		assertColumn(t, rows[1], "MAIN AGENT", rows[3], "Codex")
		assertColumn(t, rows[1], "SESSION", rows[3], "thread-A")
		if strings.Contains(rows[1], "FINISHED") || strings.Contains(rows[3], "—") {
			t.Fatalf("active view shows a finish column: %q", rows)
		}
		activeHeader := rows[1]

		m.key('h')
		rows = strings.Split(ansi.Strip(m.View()), "\n")
		for _, heading := range []string{"TEAM TITLE", "MAIN AGENT", "SESSION", "ID", "PROGRESS", "CREATED"} {
			assertColumn(t, activeHeader, heading, rows[1], heading)
		}
		assertColumn(t, rows[1], "CREATED", rows[3], tc.created)
		assertColumn(t, rows[1], "CREATED", rows[4], tc.created)
		assertColumn(t, rows[1], "FINISHED", rows[3], "—")
		assertColumn(t, rows[1], "FINISHED", rows[4], tc.finished)
		assertColumn(t, rows[1], "MAIN AGENT", rows[4], "Antigravity")
		assertColumn(t, rows[1], "SESSION", rows[4], "thread-B")
		if strings.Contains(m.View(), "DIRECTORY") || strings.Contains(m.View(), "/work/") {
			t.Fatalf("team list exposed a workspace path: %q", rows)
		}
		if strings.Count(rows[5], "—") != 4 {
			t.Fatalf("missing agent, session and timestamps should be unknown: %q", rows[5])
		}
		m.key('h')
	}
}

func TestTeamPickerKeepsHeaderWhileScrolling(t *testing.T) {
	m := newModel(t.Context(), &fixtureClient{}, "", false)
	defer m.cancel()
	const width, height = 100, 6
	m.send(tea.WindowSizeMsg{Width: width, Height: height})
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "first", Title: "First team", Running: 1, Total: 1},
		{ID: "second", Title: "Second team", Running: 1, Total: 1},
		{ID: "third", Title: "Third team", Running: 1, Total: 1},
		{ID: "last", Title: "Last team", Running: 1, Total: 1},
	}})
	before := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.HasPrefix(before[0], "Agenta / Active teams") || !strings.HasPrefix(strings.TrimSpace(before[1]), "TEAM TITLE") ||
		before[2] != strings.Repeat("─", width) || !strings.Contains(before[3], "First team") {
		t.Fatalf("team table starts with invalid header or rows: %q", before)
	}
	m.key('j')
	m.key('j')
	m.key('j')
	after := strings.Split(ansi.Strip(m.View()), "\n")
	for i := range 3 {
		if before[i] != after[i] {
			t.Errorf("header line %d moved when scrolling: %q -> %q", i+1, before[i], after[i])
		}
	}
	if !strings.Contains(after[4], "› Last team") || strings.Contains(strings.Join(after, "\n"), "First team") ||
		after[height-1] != m.controls() {
		t.Fatalf("selected row or shortcuts shifted out of the expected region: %q", after)
	}
}

func TestTeamColumnsUseDisplayCellsAndStayAligned(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.key('h')
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "g1234", Title: "meshx", MainAgent: "Claude Code", MainSession: "sessionA", Total: 2, Cancelled: 2},
		{ID: "g987654321", Title: strings.Repeat("Import 📁 ", 28), MainAgent: "Pi", MainSession: "sessionB", Total: 17, Done: 10, Failed: 2},
	}})
	for _, width := range []int{156, 80, 56, 36} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 10})
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		var first, second string
		for _, row := range rows {
			switch {
			case strings.Contains(row, "meshx"):
				first = row
			case strings.Contains(row, "Import"):
				second = row
			}
		}
		if !strings.Contains(second, "…") || !strings.Contains(second, "Import") {
			t.Fatalf("long team name should be truncated in its column at %d: %q", width, second)
		}
		assertColumn(t, first, "Cancelled", second, "10/17")
		if width >= 56 {
			assertColumn(t, first, "g1234", second, "g9876543")
		}
		if width >= 80 {
			assertColumn(t, first, "Claude Code", second, "Pi")
			assertColumn(t, first, "sessionA", second, "sessionB")
		}
	}
}

func TestTeamPickerUsesOnlyRequiredProgressWidth(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.send(tea.WindowSizeMsg{Width: 156, Height: 10})
	const session = "12345678-abcd-4321-8765-123456789abc"
	created := time.Date(2026, 12, 27, 9, 8, 7, 0, time.Local).Unix()
	team := board.Summary{ID: "ga1234567", MainSession: session, Total: 3, Created: created}
	team.Running = 3
	m.send(listMsg{generation: m.generation, teams: []board.Summary{team}})
	active := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.Contains(active[3], session+"  ga123456  0/3 done  2026-12-27 09:08:07") {
		t.Errorf("extra padding after active progress: %q", active[3])
	}
	team.Running, team.Cancelled = 0, 3
	m.send(listMsg{generation: m.generation, teams: []board.Summary{team}})
	m.key('h')
	history := strings.Split(ansi.Strip(m.View()), "\n")
	if !strings.Contains(history[3], session+"  ga123456  Cancelled  2026-12-27 09:08:07") {
		t.Errorf("extra padding after cancelled progress: %q", history[3])
	}
	assertColumn(t, history[1], "ID", history[3], "ga123456")
	assertColumn(t, history[1], "PROGRESS", history[3], "Cancelled")
	assertColumn(t, active[1], "CREATED", history[1], "CREATED")
}

func TestTeamPickerMakesRoomForFullSessionIDs(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	const uuid = "12345678-abcd-4321-8765-123456789abc"
	const longer = "thread-12345678-abcd-4321-8765-fedcba987654"
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "ga1234567", Title: strings.Repeat("Import 📁 ", 28), MainAgent: "Antigravity", MainSession: uuid, Total: 3, Running: 1, Done: 2},
		{ID: "gb1234567", Title: "History", MainAgent: "Codex", MainSession: longer, Total: 1, Cancelled: 1},
	}})
	for _, width := range []int{156, 120, 108, 124, 132, 156} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 9})
		active := strings.Split(ansi.Strip(m.View()), "\n")
		assertColumn(t, active[1], "SESSION", active[3], uuid)
		m.key('h')
		rows := strings.Split(ansi.Strip(m.View()), "\n")
		for _, heading := range []string{"SESSION", "ID", "PROGRESS", "CREATED"} {
			assertColumn(t, active[1], heading, rows[1], heading)
		}
		assertColumn(t, rows[1], "SESSION", rows[3], uuid)
		assertColumn(t, rows[1], "ID", rows[3], "ga123456")
		assertColumn(t, rows[1], "PROGRESS", rows[3], "2/3 done")
		assertColumn(t, rows[1], "PROGRESS", rows[4], "Cancelled")
		if width >= 156 {
			assertColumn(t, rows[1], "SESSION", rows[4], longer)
		}
		if !strings.Contains(rows[1], "FINISHED") || !strings.Contains(rows[3], "Import") ||
			!strings.Contains(rows[3], "…") || strings.Count(strings.Join(rows, "\n"), uuid) != 1 {
			t.Fatalf("unexpected columns or duplicate selected ID at width %d: %q", width, rows)
		}
		m.key('h')
	}
}

func TestTeamPickerNarrowSelectionKeepsTheFullSessionID(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	const first = "12345678-abcd-4321-8765-123456789abc"
	const second = "12345678-abcd-4321-8765-fedcba987654"
	teams := []board.Summary{
		{ID: "first", Title: "Build", MainAgent: "Antigravity", MainSession: first, Total: 1, Running: 1},
		{ID: "second", Title: "Test", MainAgent: "Codex", MainSession: second, Total: 1, Running: 1},
	}
	m.send(listMsg{generation: m.generation, teams: teams})
	for _, width := range []int{100, 80, 56, 42} {
		m.send(tea.WindowSizeMsg{Width: width, Height: 9})
		for i, team := range teams {
			if i > 0 {
				m.key('j')
			}
			view := ansi.Strip(m.View())
			if !strings.Contains(view, team.MainSession) || !strings.Contains(view, team.MainAgent) ||
				!strings.Contains(view, "› "+team.Title) || strings.Contains(view, teams[1-i].MainSession) {
				t.Fatalf("wrong selected session at width %d:\n%s", width, view)
			}
		}
		m.key('k')
	}
}

func TestTeamPickerNarrowSelectionIdentifiesCreator(t *testing.T) {
	m := fixtureModel(t)
	m.key('a')
	m.send(tea.WindowSizeMsg{Width: 60, Height: 10})
	m.send(listMsg{generation: m.generation, teams: []board.Summary{
		{ID: "first", MainAgent: "Codex", MainSession: "a", Total: 1, Running: 1},
		{ID: "second", MainAgent: "Pi", MainSession: "b", Total: 1, Running: 1},
	}})
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Main agent  Codex   Session  a") {
		t.Fatal(view)
	}
	m.key('j')
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Main agent  Pi   Session  b") || strings.Contains(view, "Codex") {
		t.Fatal(view)
	}
}

func TestControlsStayOnLastTerminalLine(t *testing.T) {
	for _, panel := range []string{"empty", "history", "overview", "details", "search", "notice"} {
		t.Run(panel, func(t *testing.T) {
			m := fixtureModel(t)
			switch panel {
			case "empty", "history":
				m.key('a')
				m.send(listMsg{generation: m.generation, teams: []board.Summary{{ID: "one", Total: 1, Done: 1}}})
				if panel == "history" {
					m.key('h')
				}
			case "details":
				m.key('d')
			case "search":
				m.key('/')
				m.key('x')
			case "notice":
				m.notice = "Window unavailable"
			}
			for _, size := range []tea.WindowSizeMsg{
				{Width: 156, Height: 63}, {Width: 45, Height: 9},
				{Width: 28, Height: 3}, {Width: 10, Height: 1}, {Width: 96, Height: 31},
			} {
				m.send(size)
				rows := strings.Split(ansi.Strip(m.View()), "\n")
				want := ansi.Truncate(m.controls(), size.Width, "…")
				if len(rows) != size.Height || rows[len(rows)-1] != want {
					t.Fatalf("wanted %q on line %d at width %d, got %q on line %d", want, size.Height,
						size.Width, rows[len(rows)-1], len(rows))
				}
				for _, row := range rows {
					if ansi.StringWidth(row) > size.Width {
						t.Fatalf("row overflows terminal: %q", row)
					}
				}
				if panel == "notice" && size.Height > 2 && !strings.Contains(rows[len(rows)-2], m.notice) {
					t.Fatalf("notice should be immediately above controls: %q", rows[len(rows)-2])
				}
			}
		})
	}
}
