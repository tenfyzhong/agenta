package dashboard

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func discussionSnapshot() board.Snapshot {
	snap := fixtureSnapshot()
	snap.Team.Discussions = 2
	snap.Team.ActiveDiscussions = 1
	snap.Tasks[0].Discussion = "dc1"
	snap.Tasks[0].DiscussionRound = 2
	snap.Tasks[0].Participant = "arch"
	snap.Tasks[0].Stance = "agree"
	snap.Documents = append(snap.Documents,
		board.Document{
			Ref: "f-topic-1", Name: "topic.md", Kind: "discussion_topic",
			Path: "/tmp/agenta/discussions/g1/dc1/topic.md", Digest: "dig1",
			Title: "Cache Invalidation Debate", State: "converged", Discussion: "dc1",
		},
		board.Document{
			Ref: "f-sum-1", Name: "summary-r2.md", Kind: "discussion_summary",
			Path: "/tmp/agenta/discussions/g1/dc1/summary-r2.md", Digest: "dig2",
			Title: "Cache Invalidation Debate — Summary", State: "converged", Discussion: "dc1",
		},
	)
	snap.Discussions = []board.Discussion{
		{
			ID: "dc1", Title: "Cache Invalidation Debate", State: "converged",
			Mode: "parallel", Round: 2, MaxRounds: 3, PlanRef: "p1",
			TopicRef: "f-topic-1", SummaryRef: "f-sum-1",
			Participants: []board.DiscussionParticipant{
				{Key: "arch", Member: "a1", Provider: "codex", Role: "architect", LatestStance: "agree"},
				{Key: "backend", Member: "a2", Provider: "claude", Role: "backend", LatestStance: "agree"},
			},
			Rounds: []board.DiscussionRound{
				{
					Round: 1, DocRef: "f-r1",
					Turns: []board.DiscussionTurn{
						{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Write-through"},
						{Participant: "backend", Task: "t2", State: "done", Stance: "concerns", Summary: "Check stale reads"},
					},
				},
				{
					Round: 2, DocRef: "f-r2",
					Turns: []board.DiscussionTurn{
						{Participant: "arch", Task: "t3", State: "done", Stance: "agree", Summary: "Hybrid approach"},
						{Participant: "backend", Task: "t4", State: "done", Stance: "agree", Summary: "Agreed"},
					},
				},
			},
		},
		{
			ID: "dc2", Title: "Storage Lock Ordering", State: "running",
			Mode: "sequential", Round: 1, MaxRounds: 3, TopicRef: "f-topic-2",
			Participants: []board.DiscussionParticipant{
				{Key: "db", Member: "a1", Provider: "pi", Role: "storage", LatestStance: "propose"},
				{Key: "sec", Member: "a2", Provider: "agy", Role: "security"},
			},
		},
	}
	return snap
}

func TestDashboardDiscussionPanelNavigationAndPreview(t *testing.T) {
	client := &fixtureClient{}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 32
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: discussionSnapshot()})

	// Task detail view displays discussion metadata.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	detailView := ansi.Strip(m.View())
	for _, want := range []string{"Discussion", "dc1", "Round", "Participant", "arch", "Stance", "agree"} {
		if !strings.Contains(detailView, want) {
			t.Fatalf("task detail missing %q:\n%s", want, detailView)
		}
	}

	// Open discussions panel with 'c'.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	view := ansi.Strip(m.View())
	for _, want := range []string{"DISCUSSIONS", "Cache Invalidation Debate", "Storage Lock Ordering", "Converged", "R2/3", "arch:agree", "backend:agree", "R1", "propose", "concerns"} {
		if !strings.Contains(view, want) {
			t.Fatalf("discussions panel missing %q:\n%s", want, view)
		}
	}

	// Move to second discussion with 'j'.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	view2 := ansi.Strip(m.View())
	if !strings.Contains(view2, "sequential") || !strings.Contains(view2, "db:propose") {
		t.Fatalf("moving to second discussion did not update preview:\n%s", view2)
	}

	// Move back to first discussion and press Enter to preview its summary document.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter on discussion should trigger document preview")
	}
	m.send(cmd())
	if m.panel != previewPanel || m.previewDoc.Ref != "f-sum-1" {
		t.Fatalf("expected preview of summary-r2.md, got panel=%d doc=%+v", m.panel, m.previewDoc)
	}

	// Pressing 'q' in preview returns to discussionsPanel.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionsPanel {
		t.Fatalf("expected q in preview to return to discussionsPanel, got %d", m.panel)
	}

	// Pressing 'q' again returns to overview list.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != tasksPanel {
		t.Fatalf("expected q in discussionsPanel to return to tasksPanel, got %d", m.panel)
	}
}
