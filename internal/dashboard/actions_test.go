package dashboard

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type actionFixture struct {
	fixtureClient
	calls []board.Action
	err   error
}

func (f *actionFixture) Act(_ context.Context, action board.Action) (board.ActionResult, error) {
	f.calls = append(f.calls, action)
	return board.ActionResult{Event: "audit"}, f.err
}

func TestDashboardComposeConfirmAndRetryKeepsRequest(t *testing.T) {
	f := &actionFixture{err: errors.New("connection closed")}
	m := newModel(t.Context(), f, "team", false)
	t.Cleanup(m.cancel)
	m.loaded = true
	m.snapshot.Discussions = []board.Discussion{{ID: "d1", Title: "Agree on API", State: "awaiting_reply", ActionRevision: "draft1"}}
	m.panel, m.chatDiscID = discussionChatPanel, "d1"
	runKey := func(name string) tea.Cmd {
		t.Helper()
		return m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(name)})
	}
	runKey("x")
	if !strings.Contains(ansi.Strip(m.View()), "Continue discussion") {
		t.Fatal(m.View())
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Use the existing paging contract"), Paste: true})
	// A new snapshot arrives while the old target is open for confirmation.
	m.snapshot.Discussions[0].ActionRevision = "newer"
	if cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || len(f.calls) != 0 {
		t.Fatal("typing or reviewing the text issued a request")
	}
	if cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("repeated Enter must not confirm a mutation")
	}
	cmd := runKey("y")
	if cmd == nil {
		t.Fatal("expected confirmed request")
	}
	m.send(cmd())
	if len(f.calls) != 1 || f.calls[0] != (board.Action{
		Team: "team", Target: "d1", Kind: "guide", Revision: "draft1",
		RequestID: f.calls[0].RequestID, Confirmed: true, Text: "Use the existing paging contract",
	}) || f.calls[0].RequestID == "" {
		t.Fatalf("sent a different action from the one reviewed: %+v", f.calls)
	}
	f.err = nil
	cmd = runKey("y")
	if cmd == nil {
		t.Fatal("expected explicit retry")
	}
	m.send(cmd())
	if len(f.calls) != 2 || f.calls[0] != f.calls[1] || !strings.Contains(ansi.Strip(m.View()), "Discussion guidance sent") {
		t.Fatalf("retry changed the action: %+v, %s", f.calls, m.View())
	}
}

func TestDashboardOffersActionsForTheSelectedTarget(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*model)
		want []string
	}{
		{"task awaiting independent review", func(m *model) {
			m.panel, m.task = tasksPanel, "t"
			m.snapshot.Tasks = []board.Task{{ID: "t", State: "review", ActionRevision: "guard"}}
		}, []string{"pause", "resume", "retry"}},
		{"task ready for acceptance", func(m *model) {
			m.panel, m.task = tasksPanel, "t"
			m.snapshot.Tasks = []board.Task{{ID: "t", State: "review", ActionRevision: "guard", CanAccept: true}}
		}, []string{"pause", "resume", "retry", "accept"}},
		{"nested task", func(m *model) {
			m.panel, m.task = tasksPanel, "t"
			m.snapshot.Tasks = []board.Task{{ID: "t"}}
		}, nil},
		{"root's worker", func(m *model) {
			m.panel, m.worker = workersPanel, "a"
			m.snapshot.Workers = []board.Worker{{ID: "a", ActionRevision: "guard", CanControl: true}}
		}, []string{"question", "hold", "release", "handback"}},
		{"nested worker", func(m *model) {
			m.panel, m.worker = workersPanel, "a"
			m.snapshot.Workers = []board.Worker{{ID: "a", ActionRevision: "guard"}}
		}, []string{"question"}},
		{"discussion after synthesis", func(m *model) {
			m.panel, m.chatDiscID = discussionChatPanel, "d"
			m.snapshot.Discussions = []board.Discussion{{ID: "d", State: "synthesized", ActionRevision: "guard"}}
		}, []string{"guide"}},
		{"discussion still synthesizing", func(m *model) {
			m.panel, m.chatDiscID = discussionChatPanel, "d"
			m.snapshot.Discussions = []board.Discussion{{ID: "d", State: "synthesizing", ActionRevision: "guard"}}
		}, nil},
		{"discussion closed", func(m *model) {
			m.panel, m.chatDiscID = discussionChatPanel, "d"
			m.snapshot.Discussions = []board.Discussion{{ID: "d", State: "concluded", ActionRevision: "guard"}}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(t.Context(), &actionFixture{}, "team", false)
			t.Cleanup(m.cancel)
			m.loaded = true
			tc.set(m)
			var kinds []string
			for _, item := range m.actionChoices() {
				kinds = append(kinds, item.action.Kind)
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("choices = %v, want %v", kinds, tc.want)
			}
		})
	}
}
