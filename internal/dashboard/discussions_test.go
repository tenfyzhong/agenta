package dashboard

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type chatClient struct {
	fixtureClient
	snap   board.Snapshot
	bodies map[string]string
}

func (c *chatClient) Watch(ctx context.Context, _ string, _ int64) (board.Snapshot, error) {
	if c.snap.Team.ID != "" {
		return c.snap, nil
	}
	return c.fixtureClient.Watch(ctx, "g1", 0)
}

func (c *chatClient) Preview(doc board.Document) (string, error) {
	if body, ok := c.bodies[doc.Ref]; ok {
		return body, nil
	}
	return c.fixtureClient.Preview(doc)
}

func drainCmd(m *model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			drainCmd(m, sub)
		}
		return
	}
	if msg != nil {
		m.send(msg)
	}
}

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
			Path: "/tmp/agenta/discussions/g1/dc1/topic.md", Digest: "dig-topic",
			Title: "Cache Invalidation Debate", State: "converged", Discussion: "dc1",
		},
		board.Document{
			Ref: "f-guide-2", Name: "guidance-r2.md", Kind: "discussion_guidance",
			Path: "/tmp/agenta/discussions/g1/dc1/guidance-r2.md", Digest: "dig-guide",
			Title: "Guidance before Round 2", State: "converged", Discussion: "dc1",
		},
		board.Document{
			Ref: "r-turn-1", Name: "result.md", Kind: "result",
			Path: "/tmp/agenta/results/g1/t1/x1/result.md", Digest: "dig-r1",
			Title: "Arch R1", Task: "t1",
		},
		board.Document{
			Ref: "r-turn-2", Name: "result.md", Kind: "result",
			Path: "/tmp/agenta/results/g1/t2/x1/result.md", Digest: "dig-r2",
			Title: "Backend R1", Task: "t2",
		},
		board.Document{
			Ref: "r-turn-3", Name: "result.md", Kind: "result",
			Path: "/tmp/agenta/results/g1/t3/x1/result.md", Digest: "dig-r3",
			Title: "Arch R2", Task: "t3",
		},
		board.Document{
			Ref: "f-sum-1", Name: "summary-r2.md", Kind: "discussion_summary",
			Path: "/tmp/agenta/discussions/g1/dc1/summary-r2.md", Digest: "dig-sum",
			Title: "Cache Invalidation Debate — Summary", State: "converged", Discussion: "dc1",
		},
	)
	snap.Discussions = []board.Discussion{
		{
			ID: "dc1", Title: "Cache Invalidation Debate", State: "running",
			Mode: "parallel", Round: 2, MaxRounds: 3, PlanRef: "p1",
			TopicRef: "f-topic-1", SummaryRef: "f-sum-1",
			Participants: []board.DiscussionParticipant{
				{Key: "arch", Member: "a1", Provider: "codex", Role: "architect", LatestStance: "agree"},
				{Key: "backend", Member: "a2", Provider: "claude", Role: "backend", LatestStance: "concerns"},
			},
			Guidance: []board.DiscussionGuidance{
				{BeforeRound: 2, Ref: "f-guide-2", CreatedAt: 1700000150},
			},
			Rounds: []board.DiscussionRound{
				{
					Round: 1, DocRef: "f-r1",
					Turns: []board.DiscussionTurn{
						{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Write-through", ResultRef: "r-turn-1", CompletedAt: 1700000100},
						{Participant: "backend", Task: "t2", State: "done", Stance: "concerns", Summary: "Check stale reads", ResultRef: "r-turn-2", CompletedAt: 1700000120},
					},
				},
				{
					Round: 2,
					Turns: []board.DiscussionTurn{
						{Participant: "arch", Task: "t3", State: "done", Stance: "agree", Summary: "Hybrid approach", ResultRef: "r-turn-3", CompletedAt: 1700000200},
						{Participant: "backend", Task: "t4", State: "running"},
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

func TestDashboardDiscussionPanelAndLiveChatroom(t *testing.T) {
	client := &chatClient{
		bodies: map[string]string{
			"f-topic-1": "# Cache Invalidation Debate\n\n## Topic\nShould we use write-through or event-driven invalidation?",
			"f-guide-2": "# Steering Guidance before Round 2\n\n## Guidance\nPrefer zero external brokers.",
			"r-turn-1":  "Write-through keeps reads simple and avoids stale reads.",
			"r-turn-2":  "Write-through hurts write latency on cold keys.",
			"r-turn-3":  "Let us use write-through for hot keys and TTL for cold keys.",
			"r-turn-4":  "Agreed on hot write-through plus cold TTL.",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 44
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
	for _, want := range []string{"DISCUSSIONS", "Cache Invalidation Debate", "Storage Lock Ordering", "R2/3", "arch:agree", "backend:concerns", "R1", "propose", "concerns"} {
		if !strings.Contains(view, want) {
			t.Fatalf("discussions panel missing %q:\n%s", want, view)
		}
	}

	// Move to second discussion with 'j', then back with 'k'.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	view2 := ansi.Strip(m.View())
	if !strings.Contains(view2, "sequential") || !strings.Contains(view2, "db:propose") {
		t.Fatalf("moving to second discussion did not update preview:\n%s", view2)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})

	// Press Enter to open the live Discussion Chatroom!
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != discussionChatPanel {
		t.Fatalf("Enter on discussion should open discussionChatPanel, got %d", m.panel)
	}
	drainCmd(m, cmd)
	chatView := ansi.Strip(m.View())
	for _, want := range []string{
		"CHATROOM",
		"Should we use write-through or event-driven invalidation?",
		"Round 1",
		"Write-through keeps reads simple",
		"Write-through hurts write latency",
		"Steering Guidance",
		"Prefer zero external brokers.",
		"Round 2",
		"hot keys and TTL for cold keys",
		"backend",
		"Working",
	} {
		if !strings.Contains(chatView, want) {
			t.Fatalf("chatroom missing %q:\n%s", want, chatView)
		}
	}

	// Press 'f' to switch to compact (summary-only) mode.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	compactView := ansi.Strip(m.View())
	if !strings.Contains(compactView, "Hybrid approach") || strings.Contains(compactView, "hot keys and TTL for cold keys") {
		t.Fatalf("compact mode should show summaries instead of full body:\n%s", compactView)
	}
	// Toggle back to full mode.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})

	// Live update: backend finishes Round 2 while user is inside the chatroom!
	updated := discussionSnapshot()
	updated.Team.Version = 99
	updated.Discussions[0].State = "converged"
	updated.Discussions[0].Participants[1].LatestStance = "agree"
	updated.Discussions[0].Rounds[1].Turns[1] = board.DiscussionTurn{
		Participant: "backend", Task: "t4", State: "done", Stance: "agree",
		Summary: "Agreed", ResultRef: "r-turn-4", CompletedAt: 1700000240,
	}
	updated.Documents = append(updated.Documents, board.Document{
		Ref: "r-turn-4", Name: "result.md", Kind: "result",
		Path: "/tmp/agenta/results/g1/t4/x1/result.md", Digest: "dig-r4",
		Title: "Backend R2", Task: "t4",
	})
	client.snap = updated
	updateCmd := m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: updated})
	drainCmd(m, updateCmd)
	liveView := ansi.Strip(m.View())
	if !strings.Contains(liveView, "Agreed on hot write-through plus cold TTL.") || !strings.Contains(liveView, "Converged") {
		t.Fatalf("live chatroom did not auto-load new message:\n%s", liveView)
	}

	// Scrolling up pauses live tail; pressing G re-enables live tail.
	m.height = 14
	m.snapChatScroll()
	if !m.chatFollow {
		t.Fatal("expected live tail active initially")
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if m.chatFollow {
		t.Fatal("scrolling up should pause live tail")
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if !m.chatFollow {
		t.Fatal("pressing G should re-enable live tail")
	}
	m.height = 44

	// Press 's' inside chatroom to open compiled summary preview, and 'q' returns to chatroom.
	sumCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.panel != previewPanel || m.previewDoc.Ref != "f-sum-1" {
		t.Fatalf("expected 's' to open summary preview, got panel=%d doc=%+v", m.panel, m.previewDoc)
	}
	drainCmd(m, sumCmd)
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionChatPanel {
		t.Fatalf("expected 'q' in summary preview to return to discussionChatPanel, got %d", m.panel)
	}

	// Press 'q' in chatroom -> back to discussionsPanel -> 'q' -> back to tasksPanel.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionsPanel {
		t.Fatalf("expected 'q' in chatroom to return to discussionsPanel, got %d", m.panel)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != tasksPanel {
		t.Fatalf("expected 'q' in discussionsPanel to return to tasksPanel, got %d", m.panel)
	}
}
