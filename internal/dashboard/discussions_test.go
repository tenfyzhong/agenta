package dashboard

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type chatClient struct {
	fixtureClient
	snap         board.Snapshot
	bodies       map[string]string
	errs         map[string]error
	pages        map[string]board.ChatPage
	pageFn       func(before, after string, limit int) board.ChatPage
	pageCtxFn    func(ctx context.Context, before, after string, limit int) (board.ChatPage, error)
	pageCalls    []string
	previewCalls []string
	openedPaths  []string
}

func (c *chatClient) ChatPage(ctx context.Context, _, before, after string, limit int) (board.ChatPage, error) {
	c.pageCalls = append(c.pageCalls, before)
	if c.pageCtxFn != nil {
		return c.pageCtxFn(ctx, before, after, limit)
	}
	if c.pageFn != nil {
		return c.pageFn(before, after, limit), nil
	}
	if p, ok := c.pages[before]; ok {
		return p, nil
	}
	return board.ChatPage{}, nil
}

func (c *chatClient) OpenPlan(path, _ string) (*exec.Cmd, func(), error) {
	c.openedPaths = append(c.openedPaths, path)
	return nil, nil, nil
}

func (c *chatClient) Watch(ctx context.Context, _ string, _ int64) (board.Snapshot, error) {
	if c.snap.Team.ID != "" {
		return c.snap, nil
	}
	return c.fixtureClient.Watch(ctx, "g1", 0)
}

func (c *chatClient) Preview(doc board.Document) (string, error) {
	c.previewCalls = append(c.previewCalls, doc.Ref)
	if err, ok := c.errs[doc.Ref]; ok && err != nil {
		return "", err
	}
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
		next := m.send(msg)
		if _, isChat := msg.(chatDocMsg); isChat && next != nil {
			drainCmd(m, next)
		}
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

	// Press 'q' in chatroom -> back to discussionsPanel -> 'q' -> back to chatPanel.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionsPanel {
		t.Fatalf("expected 'q' in chatroom to return to discussionsPanel, got %d", m.panel)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != chatPanel {
		t.Fatalf("expected 'q' in discussionsPanel to return to chatPanel, got %d", m.panel)
	}
}

func TestChatroomBoundedConcurrencyCompactSkipAndErrorRetry(t *testing.T) {
	snap := discussionSnapshot()
	bodies := map[string]string{
		"f-topic-1": "# Debate\n\n## Topic\nMain topic\n\n## Constraints\nMust stay bounded.",
		"f-guide-2": "# Guidance\n\n## Guidance\nStep 1\n\n## Acceptance\nNo truncation.",
	}
	// Create 10 completed turns across 2 rounds to verify concurrency cap (<=4).
	snap.Discussions[0].Rounds = nil
	for r := 1; r <= 2; r++ {
		rd := board.DiscussionRound{Round: r}
		for i := 1; i <= 5; i++ {
			ref := fmt.Sprintf("r-t-%d-%d", r, i)
			snap.Documents = append(snap.Documents, board.Document{
				Ref: ref, Name: "result.md", Kind: "result", Path: "/tmp/" + ref + ".md",
			})
			bodies[ref] = fmt.Sprintf("Full body for round %d turn %d", r, i)
			rd.Turns = append(rd.Turns, board.DiscussionTurn{
				Participant: fmt.Sprintf("p%d", i), Task: fmt.Sprintf("t-%d-%d", r, i),
				State: "done", Stance: "propose", Summary: fmt.Sprintf("Short summary %d-%d", r, i),
				ResultRef: ref, CompletedAt: 1700000100, CompletedOrder: 6 - i,
			})
		}
		snap.Discussions[0].Rounds = append(snap.Discussions[0].Rounds, rd)
	}

	client := &chatClient{
		snap:   snap,
		bodies: bodies,
		errs:   map[string]error{"r-t-2-1": errors.New("temporary read error")},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 44
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Enable compact mode BEFORE entering chatroom -> turn result bodies must NOT be fetched.
	m.chatCompact = true
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainCmd(m, cmd)
	for _, ref := range client.previewCalls {
		if strings.HasPrefix(ref, "r-t-") {
			t.Fatalf("compact mode should not fetch turn result %q (calls=%v)", ref, client.previewCalls)
		}
	}

	// L3: Multi-section Topic and Guidance headings must NOT be truncated.
	// Scroll to top to inspect Topic card, then verify Guidance as well.
	m.goToRow(1)
	topView := ansi.Strip(m.View())
	if !strings.Contains(topView, "## Constraints") || !strings.Contains(topView, "Must stay bounded.") {
		t.Fatalf("topic truncated at nested ## heading:\n%s", topView)
	}
	m.goToRow(0)
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "## Acceptance") || !strings.Contains(view, "No truncation.") {
		t.Fatalf("guidance truncated at nested ## heading:\n%s", view)
	}

	// M4: chatLines() caches rendered layout across unchanged calls.
	lines1 := m.chatLines()
	lines2 := m.chatLines()
	if len(lines1) == 0 || &lines1[0] != &lines2[0] {
		t.Fatal("expected chatLines() to return cached slice on unchanged state")
	}

	// L1: Same-second turns sort by CompletedOrder (p5 has order 1, p1 has order 5).
	idxP5 := strings.Index(view, "Short summary 1-5")
	idxP1 := strings.Index(view, "Short summary 1-1")
	if idxP5 < 0 || idxP1 < 0 || idxP5 >= idxP1 {
		t.Fatalf("same-second turns did not sort by CompletedOrder (p5=%d p1=%d):\n%s", idxP5, idxP1, view)
	}

	// Toggle 'f' to Full mode -> must dispatch bounded batch (<= 4 pending at once).
	fullCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	if len(m.chatPending) == 0 || len(m.chatPending) > 4 {
		t.Fatalf("expected bounded concurrency 1..4 pending fetches, got %d", len(m.chatPending))
	}
	// Drain all waves (each chatDocMsg may schedule the next wave).
	for wave := 0; wave < 20 && fullCmd != nil; wave++ {
		next := fullCmd
		fullCmd = nil
		msg := next()
		var deliver func(tea.Msg)
		deliver = func(item tea.Msg) {
			if batch, ok := item.(tea.BatchMsg); ok {
				for _, sub := range batch {
					if sub != nil {
						deliver(sub())
					}
				}
				return
			}
			if item != nil {
				if c := m.send(item); c != nil {
					if fullCmd == nil {
						fullCmd = c
					} else {
						fullCmd = tea.Batch(fullCmd, c)
					}
				}
			}
		}
		deliver(msg)
	}

	// Failed preview must NOT poison chatBodies; it must show error & retry cleanly on 'R'.
	if _, poisoned := m.chatBodies["r-t-2-1"]; poisoned {
		t.Fatalf("preview error poisoned chatBodies: %q", m.chatBodies["r-t-2-1"])
	}
	errView := ansi.Strip(m.View())
	if !strings.Contains(errView, "temporary read error") {
		t.Fatalf("expected preview error notice in chatroom:\n%s", errView)
	}
	delete(client.errs, "r-t-2-1")
	retryCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	drainCmd(m, retryCmd)
	retriedView := ansi.Strip(m.View())
	if !strings.Contains(retriedView, "Full body for round 2 turn 1") {
		t.Fatalf("pressing R did not retry failed preview:\n%s", retriedView)
	}
}

func TestChatroomPreservesScrollAcrossPreviewResizeAndMousePreviewFrom(t *testing.T) {
	snap := discussionSnapshot()
	longBody := strings.Repeat("Detailed architectural reasoning line.\n", 20)
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nLong debate",
			"f-guide-2": "# Guidance\n\n## Guidance\nCheck details",
			"r-turn-1":  longBody,
			"r-turn-2":  longBody,
			"r-turn-3":  longBody,
			"f-sum-1":   "# Summary\n\nFinal outcome.",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 20
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Open chatroom, drain all docs so cache is warm, and verify live tail scrolls to bottom.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainCmd(m, cmd)
	bottomScroll := m.scroll
	if bottomScroll == 0 || !m.chatFollow {
		t.Fatalf("expected live tail at bottom (>0), got scroll=%d follow=%v", m.scroll, m.chatFollow)
	}

	// M7 case 1: While in live tail with warm cache, 's' -> 'q' must restore live tail at bottom (NOT scroll=0).
	sumCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	drainCmd(m, sumCmd)
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionChatPanel || !m.chatFollow || m.scroll != bottomScroll {
		t.Fatalf("s->q lost live tail position: panel=%d follow=%v scroll=%d want=%d", m.panel, m.chatFollow, m.scroll, bottomScroll)
	}

	// M7 case 2: User scrolls up manually (pauses follow), then 's' -> 'q' must restore exact scroll & follow=false.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	savedScroll := m.scroll
	if m.chatFollow || savedScroll == 0 || savedScroll == bottomScroll {
		t.Fatalf("expected paused manual scroll, got scroll=%d follow=%v", savedScroll, m.chatFollow)
	}
	sumCmd = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	drainCmd(m, sumCmd)
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.chatFollow || m.scroll != savedScroll {
		t.Fatalf("s->q lost manual scroll: follow=%v scroll=%d want=%d", m.chatFollow, m.scroll, savedScroll)
	}

	// M7 case 3: WindowSizeMsg resize in live-tail re-snaps to new bottom, and in manual mode clamps to valid range.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	m.send(tea.WindowSizeMsg{Width: 60, Height: 16})
	wantBottom := max(0, len(m.chatLines())-m.pageSize())
	if !m.chatFollow || m.scroll != wantBottom {
		t.Fatalf("resize in live-tail did not re-snap: scroll=%d want=%d follow=%v", m.scroll, wantBottom, m.chatFollow)
	}

	// M7 case 4: Mouse click in resultsPanel must set previewFrom=resultsPanel (not inherit discussionChatPanel).
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.panel != resultsPanel {
		t.Fatalf("expected resultsPanel, got %d", m.panel)
	}
	header, _, _ := m.frame(m.width, m.height)
	clickY := len(header) + 1
	clickCmd := m.handleMouse(tea.MouseMsg{X: 2, Y: clickY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.panel != previewPanel {
		t.Fatalf("mouse click in resultsPanel did not open previewPanel (got %d)", m.panel)
	}
	drainCmd(m, clickCmd)
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != resultsPanel {
		t.Fatalf("q after mouse-opened result preview returned to panel %d instead of resultsPanel (%d)", m.panel, resultsPanel)
	}
}

func drainAllChatWaves(t *testing.T, m *model, cmd tea.Cmd, maxWaves int) int {
	t.Helper()
	waves := 0
	for cmd != nil {
		waves++
		if waves > maxWaves {
			t.Fatalf("chatroom preview command queue did not quiesce within %d waves (thrashing detected)", maxWaves)
		}
		next := cmd
		cmd = nil
		var deliver func(tea.Msg)
		deliver = func(item tea.Msg) {
			if batch, ok := item.(tea.BatchMsg); ok {
				for _, sub := range batch {
					if sub != nil {
						deliver(sub())
					}
				}
				return
			}
			if item != nil {
				if c := m.send(item); c != nil {
					if _, isChat := item.(chatDocMsg); isChat {
						if cmd == nil {
							cmd = c
						} else {
							cmd = tea.Batch(cmd, c)
						}
					}
				}
			}
		}
		deliver(next())
	}
	return waves
}

func TestChatroomByteBudgetQuiescesAndScrollLoadsOlderTurns(t *testing.T) {
	t.Run("two_5MiB_bodies_do_not_thrash", func(t *testing.T) {
		snap := discussionSnapshot()
		fiveMiB := strings.Repeat("A", 5*1024*1024)
		fiveMiB2 := strings.Repeat("B", 5*1024*1024)
		snap.Discussions[0].Guidance = nil
		snap.Discussions[0].Rounds = []board.DiscussionRound{
			{
				Round: 1,
				Turns: []board.DiscussionTurn{
					{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "First huge turn", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
					{Participant: "backend", Task: "t2", State: "done", Stance: "concerns", Summary: "Second huge turn", ResultRef: "r-turn-2", CompletedAt: 1700000101, CompletedOrder: 2},
				},
			},
		}
		client := &chatClient{
			snap: snap,
			bodies: map[string]string{
				"f-topic-1": "# Huge Debate\n\n## Topic\nBudget check",
				"r-turn-1":  fiveMiB,
				"r-turn-2":  fiveMiB2,
			},
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 30
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
		// Must terminate cleanly without infinite eviction/re-fetch loop.
		drainAllChatWaves(t, m, cmd, 10)
		if len(client.previewCalls) > 6 {
			t.Fatalf("too many preview calls (%d), expected bounded non-thrashing fetch: %v", len(client.previewCalls), client.previewCalls)
		}
		if m.chatBodyBytes > maxChatCacheBytes {
			t.Fatalf("cache bytes %d exceeded budget %d", m.chatBodyBytes, maxChatCacheBytes)
		}
	})

	t.Run("scroll_loads_turns_beyond_cache_limit", func(t *testing.T) {
		snap := discussionSnapshot()
		snap.Discussions[0].Guidance = nil
		snap.Discussions[0].Rounds = nil
		bodies := map[string]string{
			"f-topic-1": "# Long Debate\n\n## Topic\nSixty turns",
		}
		for i := 1; i <= 60; i++ {
			ref := fmt.Sprintf("r-long-%02d", i)
			snap.Documents = append(snap.Documents, board.Document{
				Ref: ref, Name: "result.md", Kind: "result", Path: "/tmp/" + ref + ".md",
			})
			bodies[ref] = fmt.Sprintf("FULL_BODY_TURN_%02d", i)
			snap.Discussions[0].Rounds = append(snap.Discussions[0].Rounds, board.DiscussionRound{
				Round: i,
				Turns: []board.DiscussionTurn{
					{
						Participant: "arch", Task: fmt.Sprintf("t-long-%02d", i), State: "done",
						Stance: "propose", Summary: fmt.Sprintf("Summary %02d", i),
						ResultRef: ref, CompletedAt: int64(1700000000 + i), CompletedOrder: 1,
					},
				},
			})
		}
		client := &chatClient{snap: snap, bodies: bodies}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 24
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
		drainAllChatWaves(t, m, cmd, 30)
		// Tail turn 60 should be loaded.
		if !strings.Contains(ansi.Strip(m.View()), "FULL_BODY_TURN_60") {
			t.Fatalf("expected tail turn 60 loaded:\n%s", ansi.Strip(m.View()))
		}
		// Now scroll to top (gg) -> Turn 01 (outside initial 48) MUST load lazily and stabilize!
		scrollCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
		drainAllChatWaves(t, m, scrollCmd, 30)
		if !strings.Contains(ansi.Strip(m.View()), "FULL_BODY_TURN_01") {
			t.Fatalf("scrolling to top did not lazily load older turn 01:\n%s", ansi.Strip(m.View()))
		}
	})
}

func TestChatroomManualScrollAnchorsToMessageAcrossAsyncExpansionAndResize(t *testing.T) {
	snap := discussionSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nAnchor test",
			"f-guide-2": "# Guidance\n\n## Guidance\nStay anchored",
			"r-turn-1":  strings.Repeat("Expanded line in turn 1.\n", 30),
			"r-turn-2":  strings.Repeat("Expanded line in turn 2.\n", 20),
			"r-turn-3":  "TARGET_MESSAGE_TURN_3_BODY\n" + strings.Repeat("Trailing line in turn 3.\n", 20),
			"f-sum-1":   "# Summary\n\nSummary body.",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 22
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Enter chatroom and ONLY load turn 3 + topic first (leave turn 1 & 2 unloaded as 1-line summaries).
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	m.send(chatDocMsg{team: "g1", ref: "f-topic-1", body: client.bodies["f-topic-1"]})
	m.send(chatDocMsg{team: "g1", ref: "f-guide-2", body: client.bodies["f-guide-2"]})
	m.send(chatDocMsg{team: "g1", ref: "r-turn-3", body: client.bodies["r-turn-3"]})

	// Position manual scroll right on turn 3 (paused live tail).
	lines := m.chatLines()
	turn3Line := -1
	for i, l := range lines {
		if strings.Contains(ansi.Strip(l.text), "TARGET_MESSAGE_TURN_3_BODY") {
			turn3Line = i
			break
		}
	}
	if turn3Line < 0 {
		t.Fatal("could not find turn 3 line")
	}
	m.chatFollow = false
	m.scroll = turn3Line

	// Async expansion ABOVE viewport (turn 1 expands by 30 lines!) must keep viewport anchored on turn 3!
	m.send(chatDocMsg{team: "g1", ref: "r-turn-1", body: client.bodies["r-turn-1"]})
	if !strings.Contains(ansi.Strip(m.View()), "TARGET_MESSAGE_TURN_3_BODY") {
		t.Fatalf("async expansion above viewport shifted user away from turn 3:\n%s", ansi.Strip(m.View()))
	}

	// Open 's' summary preview, resize window narrower while in preview, then press 'q' -> still on turn 3!
	sumCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	drainCmd(m, sumCmd)
	m.send(tea.WindowSizeMsg{Width: 64, Height: 18})
	// Also deliver turn 2 body while in preview!
	m.send(chatDocMsg{team: "g1", ref: "r-turn-2", body: client.bodies["r-turn-2"]})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != discussionChatPanel || m.chatFollow {
		t.Fatalf("expected manual discussionChatPanel after s->resize->q, got panel=%d follow=%v", m.panel, m.chatFollow)
	}
	if !strings.Contains(ansi.Strip(m.View()), "TARGET_MESSAGE_TURN_3_BODY") {
		t.Fatalf("s->resize->async->q lost message anchor to turn 3:\n%s", ansi.Strip(m.View()))
	}
}

func TestChatroomEightMiBVisibleTurnEvictsTopicAndQuiesces(t *testing.T) {
	snap := discussionSnapshot()
	marker := "EIGHT_MIB_VISIBLE_HEAD_MARKER"
	eightMiB := marker + "\n" + strings.Repeat("X", maxChatCacheBytes-len(marker)-1)
	snap.Discussions[0].Guidance = nil
	snap.Discussions[0].Rounds = []board.DiscussionRound{
		{
			Round: 1,
			Turns: []board.DiscussionTurn{
				{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Huge summary", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
			},
		},
	}
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Eight MiB Debate\n\n## Topic\nSingle max-size turn must render",
			"r-turn-1":  eightMiB,
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 30
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainAllChatWaves(t, m, cmd, 10)
	if _, ok := m.chatBodies["r-turn-1"]; !ok {
		t.Fatalf("8 MiB visible turn was not cached (deferred=%v, bytes=%d)", m.chatDeferred, m.chatBodyBytes)
	}
	if m.chatBodyBytes > maxChatCacheBytes {
		t.Fatalf("cache bytes %d exceeded budget %d", m.chatBodyBytes, maxChatCacheBytes)
	}
	if !strings.Contains(ansi.Strip(m.View()), "preview truncated in chatroom") {
		t.Fatalf("8 MiB visible turn did not show truncation footer at tail:\n%s", ansi.Strip(m.View()))
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	if !strings.Contains(ansi.Strip(m.View()), marker) {
		t.Fatalf("8 MiB visible turn head marker missing:\n%s", ansi.Strip(m.View()))
	}
}

func TestChatroomScrollingWithinSameMessageDoesNotRefetchDeferredPeer(t *testing.T) {
	snap := discussionSnapshot()
	snap.Discussions[0].Guidance = nil
	snap.Discussions[0].Rounds = nil
	bodies := map[string]string{
		"f-topic-1": "# Scroll Budget\n\n## Topic\nNo per-line thrash",
	}
	// Create 52 turns (> maxChatCacheDocs=48) so oldest turns are deferred while
	// scrolling line-by-line inside a tall 120-line newest turn.
	for i := 1; i <= 52; i++ {
		ref := fmt.Sprintf("r-scroll-%02d", i)
		snap.Documents = append(snap.Documents, board.Document{
			Ref: ref, Name: "result.md", Kind: "result", Path: "/tmp/" + ref + ".md",
		})
		if i == 52 {
			bodies[ref] = "TURN52_HEAD\n" + strings.Repeat("Tail turn content line.\n", 120)
		} else {
			bodies[ref] = fmt.Sprintf("TURN_%02d_FULL_BODY", i)
		}
		snap.Discussions[0].Rounds = append(snap.Discussions[0].Rounds, board.DiscussionRound{
			Round: i,
			Turns: []board.DiscussionTurn{
				{
					Participant: "arch", Task: fmt.Sprintf("t-scroll-%02d", i), State: "done",
					Stance: "propose", Summary: fmt.Sprintf("Summary %02d", i),
					ResultRef: ref, CompletedAt: int64(1700000000 + i), CompletedOrder: 1,
				},
			},
		})
	}
	client := &chatClient{snap: snap, bodies: bodies}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 24
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainAllChatWaves(t, m, cmd, 30)
	if _, loaded := m.chatBodies["r-scroll-01"]; loaded {
		t.Fatalf("expected oldest turn r-scroll-01 to be outside initial 48-doc cache")
	}

	callsBefore := len(client.previewCalls)
	// Scroll up line-by-line and with mouse wheel strictly inside the 120-line r-scroll-52 body.
	for range 5 {
		if c := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}}); c != nil {
			drainAllChatWaves(t, m, c, 5)
		}
	}
	for range 2 {
		if c := m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelUp}); c != nil {
			drainAllChatWaves(t, m, c, 5)
		}
	}
	if len(client.previewCalls) != callsBefore {
		t.Fatalf("scrolling inside same message re-fetched deferred peers: calls grew from %d to %d (%v)",
			callsBefore, len(client.previewCalls), client.previewCalls[callsBefore:])
	}

	// Jumping to top brings r-scroll-01 into the viewport -> must clear deferral and load r-scroll-01.
	homeCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	drainAllChatWaves(t, m, homeCmd, 30)
	if _, ok := m.chatBodies["r-scroll-01"]; !ok {
		t.Fatalf("scrolling onto deferred r-scroll-01 did not load it")
	}
}

func TestChatroomSnapshotUpdatePreservesManualAnchor(t *testing.T) {
	snap := discussionSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nSnapshot anchor test",
			"f-guide-2": "# Guidance\n\n## Guidance\nStay anchored on snapshot",
			"r-turn-1":  strings.Repeat("Turn 1 line.\n", 20),
			"r-turn-2":  strings.Repeat("Turn 2 line.\n", 20),
			"r-turn-3":  "SNAP_ANCHOR_TURN_3\n" + strings.Repeat("Turn 3 body line.\n", 25),
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 20
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainAllChatWaves(t, m, cmd, 10)

	lines := m.chatLines()
	turn3Line := -1
	for i, l := range lines {
		if strings.Contains(ansi.Strip(l.text), "SNAP_ANCHOR_TURN_3") {
			turn3Line = i
			break
		}
	}
	if turn3Line < 0 {
		t.Fatal("could not locate SNAP_ANCHOR_TURN_3")
	}
	m.chatFollow = false
	m.scroll = turn3Line

	// Deliver a new snapshot that adds >20 lines above turn 3 (blocked Reason + extra turns in Round 1).
	nextSnap := discussionSnapshot()
	nextSnap.Team.Version = snap.Team.Version + 1
	nextSnap.Discussions[0].State = "blocked"
	nextSnap.Discussions[0].Reason = "Blocked due to worker failure"
	for i := range 8 {
		nextSnap.Discussions[0].Rounds[0].Turns = append(nextSnap.Discussions[0].Rounds[0].Turns, board.DiscussionTurn{
			Participant: "reviewer", Task: fmt.Sprintf("t-extra-%d", i), State: "blocked",
			Reason: "Extra blocker line pushing subsequent rounds well below the old scroll offset.",
		})
	}
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: nextSnap})

	if m.chatFollow {
		t.Fatal("snapshotMsg should not re-enable chatFollow")
	}
	if !strings.Contains(ansi.Strip(m.View()), "SNAP_ANCHOR_TURN_3") {
		t.Fatalf("snapshotMsg shifted manual viewport away from turn 3:\n%s", ansi.Strip(m.View()))
	}
}

func TestChatroomCleansUnsafeRoleAndMetadata(t *testing.T) {
	snap := discussionSnapshot()
	snap.Discussions[0].Participants[0].Role = "evil\x1b]0;spoof\x07\n\r\u202eINJECTED"
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nClean role test",
			"f-guide-2": "# Guidance\n\n## Guidance\nStay safe",
			"r-turn-1":  "Clean body",
			"r-turn-2":  "Clean body 2",
			"r-turn-3":  "Clean body 3",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 30
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainAllChatWaves(t, m, cmd, 10)
	m.handleKey(tea.KeyMsg{Type: tea.KeyHome})

	view := m.View()
	if strings.ContainsAny(view, "\x07\u202e\r") {
		t.Fatalf("chatroom view leaked unsafe terminal/direction controls from role:\n%q", view)
	}
	for _, line := range m.chatLines() {
		if strings.ContainsAny(line.text, "\n\r\x07\u202e") {
			t.Fatalf("chatLines entry contains raw newline or control from role: %q", line.text)
		}
	}
}

func TestChatroomEightMiBReverseNavigationTailHomeRCompactTail(t *testing.T) {
	snap := discussionSnapshot()
	eightMiB := "EIGHT_MIB_NAV_HEAD_MARKER\n" + strings.Repeat("Z", maxChatCacheBytes-64)
	snap.Discussions[0].Guidance = nil
	snap.Discussions[0].Rounds = []board.DiscussionRound{
		{
			Round: 1,
			Turns: []board.DiscussionTurn{
				{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Huge turn summary", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
			},
		},
	}
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nTOPIC_BODY_MUST_RELOAD",
			"r-turn-1":  eightMiB,
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 30
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// 1. Live tail loads 8 MiB turn excerpt and topic cleanly without starvation.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	drainAllChatWaves(t, m, cmd, 10)
	if !strings.Contains(ansi.Strip(m.View()), "preview truncated in chatroom") {
		t.Fatalf("expected 8 MiB turn truncation indicator at tail:\n%s", ansi.Strip(m.View()))
	}

	// 2. Home shows topic alongside 8 MiB turn head cleanly.
	homeCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	drainAllChatWaves(t, m, homeCmd, 10)
	if !strings.Contains(ansi.Strip(m.View()), "TOPIC_BODY_MUST_RELOAD") {
		t.Fatalf("Home failed to display topic:\n%s", ansi.Strip(m.View()))
	}

	// 3. Pressing R at Home quiesces cleanly and keeps topic visible.
	retryCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	drainAllChatWaves(t, m, retryCmd, 10)
	if !strings.Contains(ansi.Strip(m.View()), "TOPIC_BODY_MUST_RELOAD") {
		t.Fatalf("R at Home lost topic:\n%s", ansi.Strip(m.View()))
	}

	// 4. Even if topic was evicted/deferred before entering Compact mode, pressing 'f' must reload topic!
	delete(m.chatBodies, "f-topic-1")
	m.deferChatRef("f-topic-1")
	compactCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	drainAllChatWaves(t, m, compactCmd, 10)
	if !strings.Contains(ansi.Strip(m.View()), "TOPIC_BODY_MUST_RELOAD") {
		t.Fatalf("entering Compact mode did not reload deferred topic:\n%s", ansi.Strip(m.View()))
	}

	// 5. Return to Full mode + live tail (G) -> 8 MiB turn renders cleanly.
	fullCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	drainAllChatWaves(t, m, fullCmd, 10)
	tailCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	drainAllChatWaves(t, m, tailCmd, 10)
	if !strings.Contains(ansi.Strip(m.View()), "preview truncated in chatroom") {
		t.Fatalf("returning to Full tail failed to render 8 MiB turn:\n%s", ansi.Strip(m.View()))
	}
}

func TestChatroomTallViewportEightMiBMiddleTurnAndNewlineBoundedLayout(t *testing.T) {
	t.Run("tall_viewport_middle_8MiB_renders_alongside_topic_and_peer_in_both_orders", func(t *testing.T) {
		for _, order := range [][]string{
			{"f-topic-1", "r-turn-2", "r-turn-1"},
			{"r-turn-1", "f-topic-1", "r-turn-2"},
		} {
			snap := discussionSnapshot()
			snap.Discussions[0].Guidance = nil
			snap.Discussions[0].Rounds = []board.DiscussionRound{
				{
					Round: 1,
					Turns: []board.DiscussionTurn{
						{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Short summary A", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
						{Participant: "backend", Task: "t2", State: "done", Stance: "agree", Summary: "Short summary B", ResultRef: "r-turn-2", CompletedAt: 1700000101, CompletedOrder: 2},
					},
				},
			}
			eightMiB := "MIDDLE_8MIB_HEAD_CONTENT\n" + strings.Repeat("A", maxChatCacheBytes-100)
			bodies := map[string]string{
				"f-topic-1": "# Debate\n\n## Topic\nTALL_VIEWPORT_TOPIC",
				"r-turn-1":  eightMiB,
				"r-turn-2":  "PEER_B_ONE_LINER",
			}
			client := &chatClient{snap: snap, bodies: bodies}
			m := newModel(t.Context(), client, "g1", false)
			t.Cleanup(m.cancel)
			m.width, m.height = 100, 60
			m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
			m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
			m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
			for _, ref := range order {
				m.send(chatDocMsg{team: "g1", ref: ref, body: bodies[ref]})
			}
			// All three (topic, middle 8 MiB turn A excerpt, and peer B) must be visible with explicit truncation indicator!
			m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
			viewTop := ansi.Strip(m.View())
			if !strings.Contains(viewTop, "TALL_VIEWPORT_TOPIC") || !strings.Contains(viewTop, "MIDDLE_8MIB_HEAD_CONTENT") {
				t.Fatalf("order=%v: expected topic and middle 8 MiB turn head visible:\n%s", order, viewTop)
			}
			if !strings.Contains(strings.Join(func() []string {
				ls := m.chatLines()
				out := make([]string, len(ls))
				for i, l := range ls {
					out[i] = ansi.Strip(l.text)
				}
				return out
			}(), "\n"), "preview truncated in chatroom") {
				t.Fatalf("order=%v: expected explicit truncation indicator for 8 MiB turn", order)
			}
			if _, ok := m.chatBodies["r-turn-2"]; !ok {
				t.Fatalf("order=%v: expected peer B cached alongside topic and 8 MiB turn A", order)
			}
		}
	})

	t.Run("adversarial_8MiB_newlines_bounded_layout_and_resize", func(t *testing.T) {
		snap := discussionSnapshot()
		snap.Discussions[0].Guidance = nil
		snap.Discussions[0].Rounds = []board.DiscussionRound{
			{
				Round: 1,
				Turns: []board.DiscussionTurn{
					{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "Newlines", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
				},
			},
		}
		newlineBomb := "BOMB_START\n" + strings.Repeat("\n", maxChatCacheBytes-20) + "BOMB_END"
		client := &chatClient{
			snap: snap,
			bodies: map[string]string{
				"f-topic-1": "# Debate\n\n## Topic\nBounded layout",
				"r-turn-1":  newlineBomb,
			},
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 30
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
		drainAllChatWaves(t, m, cmd, 10)

		lines := m.chatLines()
		if len(lines) > 300 {
			t.Fatalf("newline-heavy 8 MiB doc produced unbounded layout: %d rows (want <= 300)", len(lines))
		}
		// Repeated resizes must stay bounded and fast.
		for _, w := range []int{60, 120, 80, 40} {
			m.send(tea.WindowSizeMsg{Width: w, Height: 24})
			if n := len(m.chatLines()); n > 300 {
				t.Fatalf("resize width=%d produced unbounded layout: %d rows", w, n)
			}
		}
	})

	t.Run("over_capacity_9x6_real_waves_and_whitespace_truncation", func(t *testing.T) {
		snap := fixtureSnapshot()
		participants := make([]board.DiscussionParticipant, 6)
		for i := range participants {
			participants[i] = board.DiscussionParticipant{
				Key: fmt.Sprintf("p%d", i+1), Member: fmt.Sprintf("m%d", i+1), Provider: "codex", LatestStance: "agree",
			}
		}
		bodies := map[string]string{
			"f-topic-big": "# Big Debate\n\n## Topic\nBIG_TOPIC_TEXT",
		}
		snap.Documents = append(snap.Documents, board.Document{
			Ref: "f-topic-big", Name: "topic.md", Kind: "discussion_topic",
			Path: "/tmp/agenta/discussions/g1/dc-big/topic.md", Digest: "dig-topic",
			Title: "Big Debate", State: "converged", Discussion: "dc-big",
		})
		rounds := make([]board.DiscussionRound, 9)
		seq := 0
		for r := range rounds {
			turns := make([]board.DiscussionTurn, 6)
			for p := range turns {
				seq++
				ref := fmt.Sprintf("r-big-%02d", seq)
				taskID := fmt.Sprintf("tb-%02d", seq)
				turns[p] = board.DiscussionTurn{
					Participant:    participants[p].Key,
					Task:           taskID,
					State:          "done",
					Stance:         "agree",
					Summary:        fmt.Sprintf("SUMMARY_%02d", seq),
					ResultRef:      ref,
					CompletedAt:    int64(1700000000 + seq),
					CompletedOrder: p + 1,
				}
				snap.Documents = append(snap.Documents, board.Document{
					Ref: ref, Name: "result.md", Kind: "result",
					Path: fmt.Sprintf("/tmp/agenta/results/g1/%s/x1/result.md", taskID), Digest: "dig-" + ref,
					Title: taskID, Task: taskID,
				})
				if seq == 54 {
					// Valid result starting with >64 KiB of whitespace followed by real text.
					bodies[ref] = strings.Repeat(" \n", maxChatBodyBytes/2+8) + "AFTER_64K_WHITESPACE"
				} else {
					bodies[ref] = fmt.Sprintf("FULL_BODY_%02d", seq)
				}
			}
			rounds[r] = board.DiscussionRound{Round: r + 1, Turns: turns}
		}
		snap.Discussions = []board.Discussion{{
			ID: "dc-big", Title: "Big Debate", State: "converged", Mode: "parallel",
			Round: 9, MaxRounds: 9, TopicRef: "f-topic-big",
			Participants: participants, Rounds: rounds,
		}}

		client := &chatClient{snap: snap, bodies: bodies}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 300
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
		// Drain real load waves (48 docs / 4 in-flight = 12 waves, plus headroom).
		drainAllChatWaves(t, m, cmd, 30)

		allLines := m.chatLines()
		stripped := make([]string, len(allLines))
		for i, l := range allLines {
			stripped[i] = ansi.Strip(l.text)
		}
		full := strings.Join(stripped, "\n")

		// Excluded topic must NOT sit in "Loading topic…" forever; it must show deferred notice.
		if strings.Contains(full, "Loading topic") {
			t.Fatalf("excluded topic stayed in Loading state after draining all load waves:\n%s", full)
		}
		if !strings.Contains(full, "Topic deferred by cache budget") {
			t.Fatalf("excluded topic missing deferred indicator:\n%s", full)
		}
		// Turns 1..6 (outside the 48-doc working set) must explicitly show deferred indicator alongside summary.
		if count := strings.Count(full, "Full body deferred by cache budget"); count < 6 {
			t.Fatalf("expected at least 6 excluded turns to show deferred notice, got %d", count)
		}
		// Turn 54 (64 KiB whitespace prefix + text) must preserve truncation indicator.
		if !strings.Contains(full, "preview truncated in chatroom") {
			t.Fatalf("whitespace-prefixed >64 KiB turn lost truncation indicator")
		}
	})
}

func TestClipChatBodyIndependentStorageAndUTF8Offsets(t *testing.T) {
	runes := []string{"a", "\u00e9", "\u2603", "\U0001f680"} // 1, 2, 3, 4-byte UTF-8 runes
	for _, r := range runes {
		rLen := len(r)
		for offset := 0; offset < rLen; offset++ {
			prefixLen := maxChatBodyBytes - offset
			raw := strings.Repeat("x", prefixLen) + r + strings.Repeat("y", 4096)
			clipped, truncated := clipChatBody(raw)
			if !truncated {
				t.Fatalf("rLen=%d offset=%d: expected truncated=true", rLen, offset)
			}
			if !utf8.ValidString(clipped) {
				t.Fatalf("rLen=%d offset=%d: clipped string is invalid UTF-8", rLen, offset)
			}
			if len(clipped) > maxChatBodyBytes {
				t.Fatalf("rLen=%d offset=%d: len=%d exceeds %d", rLen, offset, len(clipped), maxChatBodyBytes)
			}
			if unsafe.StringData(clipped) == unsafe.StringData(raw) {
				t.Fatalf("rLen=%d offset=%d: clipped string shares backing storage with full document", rLen, offset)
			}
			if offset == 0 {
				if len(clipped) != maxChatBodyBytes {
					t.Fatalf("rLen=%d offset=0: expected exact cut %d, got %d", rLen, maxChatBodyBytes, len(clipped))
				}
			} else if len(clipped) != prefixLen {
				t.Fatalf("rLen=%d offset=%d: expected rune-aligned cut %d, got %d", rLen, offset, prefixLen, len(clipped))
			}
		}
	}
}

func TestChatroomRealNavigationEditorAndResultsHints(t *testing.T) {
	openPath := func(t *testing.T, m *model, client *chatClient) string {
		t.Helper()
		before := len(client.openedPaths)
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
		drainCmd(m, cmd)
		m.openingPlan = false
		if len(client.openedPaths) != before+1 {
			t.Fatalf("expected OpenPlan call, got paths=%v notice=%q", client.openedPaths, m.notice)
		}
		return client.openedPaths[len(client.openedPaths)-1]
	}

	// Case 1: During Round 1 (turn 1 completed and truncated, no compiled round/summary yet).
	snapR1 := discussionSnapshot()
	snapR1.Discussions[0].State = "running"
	snapR1.Discussions[0].Round = 1
	snapR1.Discussions[0].SummaryRef = ""
	snapR1.Discussions[0].Guidance = nil
	snapR1.Discussions[0].Rounds = []board.DiscussionRound{
		{
			Round: 1,
			Turns: []board.DiscussionTurn{
				{Participant: "arch", Task: "t1", State: "done", Stance: "propose", Summary: "R1 proposal", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
				{Participant: "backend", Task: "t2", State: "running"},
			},
		},
	}
	clientR1 := &chatClient{
		snap: snapR1,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nRound one topic",
			"r-turn-1":  strings.Repeat("R1 line\n", 260),
		},
	}
	mR1 := newModel(t.Context(), clientR1, "g1", false)
	t.Cleanup(mR1.cancel)
	mR1.width, mR1.height = 100, 30
	mR1.send(snapshotMsg{team: "g1", generation: mR1.generation, snapshot: snapR1})
	mR1.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, mR1, mR1.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)

	viewR1 := ansi.Strip(mR1.View())
	if !strings.Contains(viewR1, "r Results") || !strings.Contains(viewR1, "preview truncated in chatroom") || strings.Contains(viewR1, "press p here") {
		t.Fatalf("Round 1 truncated turn hint must direct to r Results, not unreachable p:\n%s", viewR1)
	}
	if got := openPath(t, mR1, clientR1); got != "/tmp/agenta/discussions/g1/dc1/topic.md" {
		t.Fatalf("Round 1 p opened %q, want latest discussion doc topic.md", got)
	}
	// Real r key switches to Results panel where turn 1's full result.md is selectable.
	mR1.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if mR1.panel != resultsPanel {
		t.Fatalf("pressing r in chatroom did not switch to resultsPanel: %v", mR1.panel)
	}

	// Case 2: Converged single-page discussion with SummaryRef and >64 KiB whitespace-prefixed final turn.
	snapDone := discussionSnapshot()
	snapDone.Discussions[0].State = "converged"
	snapDone.Discussions[0].Rounds = []board.DiscussionRound{
		{
			Round: 1, DocRef: "f-r1",
			Turns: []board.DiscussionTurn{
				{Participant: "arch", Task: "t1", State: "done", Stance: "agree", Summary: "Final short summary", ResultRef: "r-turn-1", CompletedAt: 1700000100, CompletedOrder: 1},
			},
		},
	}
	clientDone := &chatClient{
		snap: snapDone,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\n" + strings.Repeat("Topic line\n", 260),
			"f-guide-2": "# Guidance\n\n## Guidance\nFocus on latency",
			"r-turn-1":  strings.Repeat(" \n", maxChatBodyBytes/2+8) + "REAL_FINAL_CONTENT",
		},
	}
	mDone := newModel(t.Context(), clientDone, "g1", false)
	t.Cleanup(mDone.cancel)
	mDone.width, mDone.height = 100, 30
	mDone.send(snapshotMsg{team: "g1", generation: mDone.generation, snapshot: snapDone})
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, mDone, mDone.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)

	// Real navigation (G to tail, j down) + p opens SummaryRef consistently.
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	viewTail := ansi.Strip(mDone.View())
	if !strings.Contains(viewTail, "r Results") || !strings.Contains(viewTail, "preview truncated in chatroom") || strings.Contains(viewTail, "press p here") {
		t.Fatalf("converged truncated final turn hint must direct to r Results:\n%s", viewTail)
	}
	if got := openPath(t, mDone, clientDone); got != "/tmp/agenta/discussions/g1/dc1/summary-r2.md" {
		t.Fatalf("converged tail p opened %q, want summary-r2.md", got)
	}

	// Narrow 48-column terminal must preserve r Results in both the truncated turn hint and footer,
	// and preserve q then p Docs in the wrapped truncated topic hint.
	mDone.send(tea.WindowSizeMsg{Width: 48, Height: 30})
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	narrowTail := ansi.Strip(mDone.View())
	if strings.Count(narrowTail, "r Results") < 2 {
		t.Fatalf("48-col tail View lost r Results in truncation hint or footer:\n%s", narrowTail)
	}
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	if got := openPath(t, mDone, clientDone); got != "/tmp/agenta/discussions/g1/dc1/summary-r2.md" {
		t.Fatalf("converged top p opened %q, want summary-r2.md", got)
	}
	// Check wrapped topic truncation hint at 48 columns stays within 48 cols and retains q then p Docs.
	narrowAll := strings.Join(func() []string {
		ls := mDone.chatLines()
		out := make([]string, len(ls))
		for i, l := range ls {
			out[i] = ansi.Truncate(ansi.Strip(l.text), 48, "…")
		}
		return out
	}(), "\n")
	if !strings.Contains(narrowAll, "q then p Docs") {
		t.Fatalf("48-col truncated topic hint lost q then p Docs:\n%s", narrowAll)
	}
	// Pressing q then p navigates cleanly to Documents panel.
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	mDone.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if mDone.panel != plansPanel {
		t.Fatalf("q then p from chatroom did not open plansPanel (Documents): %v", mDone.panel)
	}
}

func TestDetailsFromChatFocusesDisplayedTaskWorkerNotSelectedWorker(t *testing.T) {
	snap := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Mismatch Focus", Version: 1, Session: "session:1", Total: 3, Running: 2, Waiting: 1},
		Tasks: []board.Task{
			{ID: "t1", Key: "a", Title: "Task A", State: "running", Worker: "wA"},
			{ID: "t2", Key: "b", Title: "Task B", State: "running", Worker: "wB"},
			{ID: "t3", Key: "c", Title: "Unassigned Task", State: "waiting", Worker: ""},
		},
		Workers: []board.Worker{
			{ID: "wA", Provider: "codex", Role: "alpha", Block: "block:A", Active: "t1", Online: true},
			{ID: "wB", Provider: "claude", Role: "beta", Block: "block:B", Active: "t2", Online: true},
		},
		Chat: []board.ChatMessage{
			{ID: "m1", Seq: 1, Kind: "assign", Sender: "root", SenderName: "Main", TaskID: "t2", Title: "Task B", Summary: "Run B"},
		},
	}
	client := &chatClient{snap: snap}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 30
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Select Task B in Tasks, Worker A in Workers, then return to Chat.
	m.task = "t2"
	m.worker = "wA"
	m.panel, m.list = chatPanel, chatPanel

	// Press d from Chat -> opens Task B details; Enter must focus Worker B, NEVER Worker A!
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.panel != detailsPanel {
		t.Fatalf("expected detailsPanel, got %v", m.panel)
	}
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if client.focused != [2]string{"session:1", "block:B"} {
		t.Fatalf("details Enter from chat focused %v, want [session:1 block:B]", client.focused)
	}

	// Now select unassigned Task 3 in Tasks while Worker A is selected in Workers.
	client.focused = [2]string{}
	m.task = "t3"
	m.panel, m.list = chatPanel, chatPanel
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if client.focused != ([2]string{}) {
		t.Fatalf("unassigned task details Enter must not focus another worker, focused %v", client.focused)
	}
	if !strings.Contains(m.notice, "No worker") {
		t.Fatalf("expected unassigned notice, got %q", m.notice)
	}
}

func TestChatStreamPreservesIntraCardScrollOffsetAcrossTabAndDetails(t *testing.T) {
	var longLines []string
	for i := 1; i <= 30; i++ {
		longLines = append(longLines, fmt.Sprintf("Long card line %02d with detail text", i))
	}
	snap := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Scroll Offset", Version: 1, Total: 1, Done: 1},
		Chat: []board.ChatMessage{
			{ID: "m1", Seq: 1, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Intro message"},
			{ID: "m2", Seq: 2, Kind: "message", Sender: "w1", SenderName: "Worker", Summary: strings.Join(longLines, "\n")},
			{ID: "m3", Seq: 3, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Closing message"},
		},
	}
	client := &chatClient{snap: snap}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 80, 16
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Scroll to the middle of card m2 (intra-card offset > 0).
	lines := m.streamLines(m.streamViewportWidth())
	m2Start := -1
	for i, l := range lines {
		if l.anchor == "m2" {
			m2Start = i
			break
		}
	}
	if m2Start < 0 {
		t.Fatal("missing m2 lines")
	}
	targetScroll := m2Start + 7
	m.streamFollow = false
	m.scroll = targetScroll
	m.syncStreamSelectionToViewport()
	if got := m.currentStreamAnchor(); got.id != "m2" || got.offset != 7 {
		t.Fatalf("setup anchor = %+v, want {id:m2 offset:7}", got)
	}

	// Cycle Tab -> Tasks -> Workers -> Chat: exact mid-card offset must be preserved!
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.panel != chatPanel {
		t.Fatalf("expected chatPanel after 3 Tabs, got %v", m.panel)
	}
	if m.scroll != targetScroll {
		t.Fatalf("Tab cycle reset intra-card scroll from %d to %d", targetScroll, m.scroll)
	}

	// Open Details (d) then return (q): exact mid-card offset must also be preserved!
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if m.panel != chatPanel || m.scroll != targetScroll {
		t.Fatalf("d -> q reset intra-card scroll from %d to %d (panel=%v)", targetScroll, m.scroll, m.panel)
	}
}

func TestChatStreamSeparatesStatusCountAndLoadsOlderPagesWithoutDuplicates(t *testing.T) {
	chat := make([]board.ChatMessage, 0, 504)
	for i := 7; i <= 506; i++ {
		chat = append(chat, board.ChatMessage{
			ID:         fmt.Sprintf("h-%03d", i),
			Seq:        int64(i),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("history entry %03d", i),
		})
	}
	for i := 1; i <= 4; i++ {
		chat = append(chat, board.ChatMessage{
			ID:      fmt.Sprintf("status:t%d", i),
			Kind:    "status",
			State:   "running",
			Title:   fmt.Sprintf("Active %d", i),
			Summary: "Working",
		})
	}
	older := make([]board.ChatMessage, 0, 6)
	for i := 1; i <= 6; i++ {
		older = append(older, board.ChatMessage{
			ID:         fmt.Sprintf("h-%03d", i),
			Seq:        int64(i),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("history entry %03d", i),
		})
	}
	snap := board.Snapshot{
		Team:          board.Summary{ID: "g1", Title: "Paginated Chat", Version: 1, Total: 4, Running: 4},
		Chat:          chat,
		ChatTotal:     506,
		ChatTruncated: true,
		ChatCursor:    "cur-1",
	}
	client := &chatClient{
		snap: snap,
		pages: map[string]board.ChatPage{
			"cur-1": {Messages: older, Total: 506, HasMore: false, Cursor: ""},
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 30
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	heading := ansi.Strip(strings.Join(m.streamView(120, 20), "\n"))
	if strings.Contains(heading, "latest 504 of 506") {
		t.Fatalf("status bubbles must NOT inflate history count:\n%s", heading)
	}
	if !strings.Contains(heading, "latest 500 of 506") || !strings.Contains(heading, "+4 active") {
		t.Fatalf("expected separate history and active status counts, got:\n%s", heading)
	}

	// Jump to top (home) and load older history page.
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	drainCmd(m, cmd)
	if len(client.pageCalls) == 0 {
		// Also support explicit O key to load older history.
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
	}
	if len(client.pageCalls) != 1 || client.pageCalls[0] != "cur-1" {
		t.Fatalf("expected 1 ChatPage call for cur-1, got %v", client.pageCalls)
	}
	msgs := m.visibleStreamMessages()
	seen := make(map[string]bool)
	hasOldest := false
	for _, msg := range msgs {
		if seen[msg.ID] {
			t.Fatalf("duplicate message %q after loading older page", msg.ID)
		}
		seen[msg.ID] = true
		if msg.ID == "h-001" {
			hasOldest = true
		}
	}
	if !hasOldest {
		t.Fatal("oldest history entry h-001 missing after pagination")
	}
	// Search must reach the newly loaded older history entry.
	m.streamQuery = []rune("history entry 001")
	if got := m.visibleStreamMessages(); len(got) != 1 || got[0].ID != "h-001" {
		t.Fatalf("search did not reach older history page: %+v", got)
	}
}

func TestChatStreamTopPaginationPreservesViewportAndEnterTarget(t *testing.T) {
	chat := make([]board.ChatMessage, 0, 20)
	for i := 11; i <= 30; i++ {
		chat = append(chat, board.ChatMessage{
			ID:         fmt.Sprintf("h-%03d", i),
			Seq:        int64(i),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("body line for %03d", i),
		})
	}
	older := make([]board.ChatMessage, 0, 10)
	for i := 1; i <= 10; i++ {
		older = append(older, board.ChatMessage{
			ID:         fmt.Sprintf("h-%03d", i),
			Seq:        int64(i),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("body line for %03d", i),
		})
	}
	snap := board.Snapshot{
		Team:          board.Summary{ID: "g1", Title: "Viewport Anchor", Version: 1},
		Chat:          chat,
		ChatTotal:     30,
		ChatTruncated: true,
		ChatCursor:    "cur-1",
	}
	// Test both Home key and mouse WheelUp hitting top banner (scroll == 0) on a full page.
	for _, trigger := range []string{"home", "wheel_up"} {
		t.Run(trigger, func(t *testing.T) {
			client := &chatClient{
				snap: snap,
				pages: map[string]board.ChatPage{
					"cur-1": {Messages: older, Total: 30, HasMore: false, Cursor: ""},
				},
			}
			m := newModel(t.Context(), client, "g1", false)
			t.Cleanup(m.cancel)
			m.width, m.height = 100, 16
			m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

			if trigger == "home" {
				drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyHome}))
			} else {
				m.streamFollow = false
				m.scroll = 2
				m.syncStreamSelectionToViewport()
				drainCmd(m, m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelUp}))
			}
			if m.scroll == 0 {
				t.Fatalf("%s: prepending older page jumped viewport to scroll=0 instead of anchoring h-011", trigger)
			}
			view := ansi.Strip(strings.Join(m.streamView(100, 12), "\n"))
			if !strings.Contains(view, "body line for 011") {
				t.Fatalf("%s: expected h-011 to remain visible after top-triggered prepend:\n%s", trigger, view)
			}
			// Enter must open a message that is actually visible on screen (not off-screen).
			drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
			if m.panel != previewPanel || !strings.Contains(view, m.previewBody) {
				t.Fatalf("%s: Enter opened off-screen message %q while viewport showed:\n%s", trigger, m.previewBody, view)
			}
		})
	}
}

func TestChatStreamWalksPastBufferLimitAndBackWithoutDroppingOldestOrNewest(t *testing.T) {
	// Simulate 18 total messages with a tiny client buffer cap of 8 and page size of 4.
	all := make([]board.ChatMessage, 18)
	for i := 0; i < 18; i++ {
		all[i] = board.ChatMessage{
			ID:         fmt.Sprintf("m-%02d", i+1),
			Seq:        int64(i + 1),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("item %02d", i+1),
			Cursor:     fmt.Sprintf("c-%02d", i+1),
		}
	}
	indexByCursor := func(cur string) int {
		for i, msg := range all {
			if msg.Cursor == cur {
				return i
			}
		}
		return -1
	}
	snap := board.Snapshot{
		Team:          board.Summary{ID: "g1", Title: "Sliding Window", Version: 1},
		Chat:          append([]board.ChatMessage(nil), all[14:]...), // m-15..m-18
		ChatTotal:     18,
		ChatTruncated: true,
		ChatCursor:    all[14].Cursor,
	}
	client := &chatClient{snap: snap}
	client.pageFn = func(before, after string, limit int) board.ChatPage {
		if before != "" {
			end := indexByCursor(before)
			start := max(0, end-4)
			msgs := append([]board.ChatMessage(nil), all[start:end]...)
			p := board.ChatPage{Messages: msgs, Total: len(all), HasMore: start > 0, HasNewer: end < len(all)}
			if p.HasMore {
				p.Cursor = msgs[0].Cursor
			}
			if p.HasNewer && len(msgs) > 0 {
				p.NextCursor = msgs[len(msgs)-1].Cursor
			}
			return p
		}
		if after != "" {
			start := indexByCursor(after) + 1
			end := min(len(all), start+4)
			msgs := append([]board.ChatMessage(nil), all[start:end]...)
			p := board.ChatPage{Messages: msgs, Total: len(all), HasMore: start > 0, HasNewer: end < len(all)}
			if p.HasMore && len(msgs) > 0 {
				p.Cursor = msgs[0].Cursor
			}
			if p.HasNewer && len(msgs) > 0 {
				p.NextCursor = msgs[len(msgs)-1].Cursor
			}
			return p
		}
		return board.ChatPage{}
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.streamMaxBuffer = 8
	m.width, m.height = 100, 16
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Walk all the way back past the 8-message buffer cap to m-01!
	for step := 0; step < 6 && m.streamHasMore; step++ {
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
	}
	if m.streamHasMore {
		t.Fatal("expected to reach oldest message m-01")
	}
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 || msgs[0].ID != "m-01" {
		t.Fatalf("oldest message m-01 dropped past buffer cap; first=%+v len=%d", msgs[0], len(msgs))
	}
	if !m.streamHasNewer {
		t.Fatal("expected streamHasNewer=true after tail eviction")
	}

	// Now walk forward all the way back to newest m-18 and reattach to live tail!
	for step := 0; step < 6 && m.streamHasNewer; step++ {
		drainCmd(m, m.loadNewerChatPage())
	}
	if m.streamHasNewer || m.streamDetached {
		t.Fatalf("expected reattached live tail, got hasNewer=%v detached=%v", m.streamHasNewer, m.streamDetached)
	}
	msgs = m.visibleStreamMessages()
	if msgs[len(msgs)-1].ID != "m-18" {
		t.Fatalf("expected newest message m-18 after walking back, got %s", msgs[len(msgs)-1].ID)
	}
}

func TestChatStreamLiveRefreshDoesNotResurrectCancelledUnreadAssignment(t *testing.T) {
	older := []board.ChatMessage{
		{ID: "m1", Seq: 1, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Old 1"},
	}
	snap1 := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Cancel Sync", Version: 1},
		Chat: []board.ChatMessage{
			{ID: "m2", Seq: 2, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg 2"},
			{ID: "m3_cancelled", Seq: 3, Kind: "assign", Sender: "root", SenderName: "Main", Summary: "Unread cancelled assign"},
			{ID: "m4", Seq: 4, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg 4"},
		},
		ChatTotal:     4,
		ChatTruncated: true,
		ChatCursor:    "cur-1",
	}
	client := &chatClient{
		snap: snap1,
		pages: map[string]board.ChatPage{
			"cur-1": {Messages: older, Total: 4, HasMore: false},
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 20
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})
	// Load older history so streamOlder is active.
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))

	// Server cancels m3_cancelled and pushes version 2 (overlapping on m2 and m4).
	snap2 := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Cancel Sync", Version: 2},
		Chat: []board.ChatMessage{
			{ID: "m2", Seq: 2, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg 2"},
			{ID: "m4", Seq: 4, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg 4"},
		},
		ChatTotal:     3,
		ChatTruncated: true,
		ChatCursor:    "cur-1",
	}
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap2})

	var gotIDs []string
	for _, msg := range m.visibleStreamMessages() {
		gotIDs = append(gotIDs, msg.ID)
	}
	want := "m1,m2,m4"
	if strings.Join(gotIDs, ",") != want {
		t.Fatalf("cancelled unread assignment resurrected or misordered: got %v, want [%s]", gotIDs, want)
	}
}

func TestChatStreamFencesStalePageResponseAfterLiveTailReset(t *testing.T) {
	all := make([]board.ChatMessage, 18)
	for i := 0; i < 18; i++ {
		all[i] = board.ChatMessage{
			ID:         fmt.Sprintf("m-%02d", i+1),
			Seq:        int64(i + 1),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("item %02d", i+1),
			Cursor:     fmt.Sprintf("c-%02d", i+1),
		}
	}
	snap := board.Snapshot{
		Team:          board.Summary{ID: "g1", Title: "Fence Reset", Version: 1},
		Chat:          append([]board.ChatMessage(nil), all[14:]...), // m-15..m-18
		ChatTotal:     18,
		ChatTruncated: true,
		ChatCursor:    all[14].Cursor,
	}
	client := &chatClient{
		snap: snap,
		pages: map[string]board.ChatPage{
			all[14].Cursor: {Messages: all[10:14], Total: 18, HasMore: true, Cursor: all[10].Cursor},
			all[10].Cursor: {Messages: all[6:10], Total: 18, HasMore: true, Cursor: all[6].Cursor},
			all[6].Cursor:  {Messages: all[0:6], Total: 18, HasMore: false, Cursor: ""},
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.streamMaxBuffer = 8
	m.width, m.height = 100, 16
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Walk back until detached on m-07..m-14.
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
	if !m.streamDetached {
		t.Fatal("expected detached window before starting in-flight page request")
	}

	// Start an older page request (do NOT deliver its msg yet!).
	staleCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
	if staleCmd == nil {
		t.Fatal("expected older page tea.Cmd")
	}
	staleMsg := staleCmd()

	// Before staleMsg arrives, user presses G to jump back to live tail!
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if m.streamDetached || !m.streamFollow {
		t.Fatalf("expected live tail after G, got detached=%v follow=%v", m.streamDetached, m.streamFollow)
	}

	// Now deliver the stale in-flight page response: it MUST be ignored!
	m.send(staleMsg)
	if !m.streamHasMore || m.streamOlderCursor != all[14].Cursor {
		t.Fatalf("stale page response corrupted live window cursor/hasMore: hasMore=%v cursor=%q", m.streamHasMore, m.streamOlderCursor)
	}
	for _, msg := range m.visibleStreamMessages() {
		if msg.ID == "m-01" {
			t.Fatal("stale page response spliced m-01 onto live tail m-15..m-18, hiding m-07..m-14")
		}
	}
}

func TestChatStreamDoesNotResurrectCancelledFirstLiveAssignment(t *testing.T) {
	older := []board.ChatMessage{
		{ID: "m0", Seq: 1, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Old 0", Cursor: "c0"},
	}
	snap1 := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Boundary Cancel", Version: 1},
		Chat: []board.ChatMessage{
			{ID: "A_cancelled", Seq: 2, Kind: "assign", Sender: "root", SenderName: "Main", Summary: "First live assign", Cursor: "cA"},
			{ID: "B", Seq: 3, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg B", Cursor: "cB"},
			{ID: "C", Seq: 4, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg C", Cursor: "cC"},
		},
		ChatTotal:     4,
		ChatTruncated: true,
		ChatCursor:    "cA",
	}
	client := &chatClient{
		snap: snap1,
		pages: map[string]board.ChatPage{
			"cA": {Messages: older, Total: 4, HasMore: false},
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 20
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))

	// Server cancels FIRST live assignment A_cancelled and appends new tail row D.
	snap2 := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Boundary Cancel", Version: 2},
		Chat: []board.ChatMessage{
			{ID: "B", Seq: 3, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg B", Cursor: "cB"},
			{ID: "C", Seq: 4, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg C", Cursor: "cC"},
			{ID: "D", Seq: 5, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Msg D", Cursor: "cD"},
		},
		ChatTotal:     4,
		ChatTruncated: true,
		ChatCursor:    "cB",
	}
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap2})

	for _, msg := range m.visibleStreamMessages() {
		if msg.ID == "A_cancelled" {
			t.Fatalf("cancelled first live assignment A_cancelled was resurrected into streamOlder: %+v", m.visibleStreamMessages())
		}
	}
}

func TestChatStreamResyncsSelectionWhenMidwaySelectedMessageCancelled(t *testing.T) {
	chat1 := make([]board.ChatMessage, 0, 20)
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("m-%02d", i)
		if i == 10 {
			id = "m-10-cancel"
		}
		chat1 = append(chat1, board.ChatMessage{
			ID:         id,
			Seq:        int64(i),
			Kind:       "assign",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("midway body %02d", i),
		})
	}
	snap1 := board.Snapshot{Team: board.Summary{ID: "g1", Title: "Midway Cancel", Version: 1}, Chat: chat1}
	client := &chatClient{snap: snap1}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 14
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

	// Scroll midway so m-10-cancel is visible and selected (m-01 is off-screen above).
	lines := m.streamLines(m.streamViewportWidth())
	for i, l := range lines {
		if l.anchor == "m-10-cancel" {
			m.streamFollow = false
			m.scroll = i
			m.streamSelected = "m-10-cancel"
			break
		}
	}
	// Cancel m-10-cancel in version 2 snapshot.
	chat2 := make([]board.ChatMessage, 0, 19)
	for _, msg := range chat1 {
		if msg.ID != "m-10-cancel" {
			chat2 = append(chat2, msg)
		}
	}
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Midway Cancel", Version: 2},
		Chat: chat2,
	}})

	if m.streamSelected == "m-01" {
		t.Fatalf("cancelling midway selected message fell back to off-screen first message m-01 (scroll=%d)", m.scroll)
	}
	view := ansi.Strip(strings.Join(m.streamView(100, 10), "\n"))
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != previewPanel || !strings.Contains(view, m.previewBody) {
		t.Fatalf("Enter after midway cancellation opened off-screen %q while viewport showed:\n%s", m.previewBody, view)
	}
}

func TestChatStreamPressingOAtLiveTailPausesFollowWhenDetaching(t *testing.T) {
	all := make([]board.ChatMessage, 14)
	for i := 0; i < 14; i++ {
		all[i] = board.ChatMessage{
			ID:         fmt.Sprintf("m-%02d", i+1),
			Seq:        int64(i + 1),
			Kind:       "message",
			Sender:     "root",
			SenderName: "Main",
			Summary:    fmt.Sprintf("row %02d", i+1),
			Cursor:     fmt.Sprintf("c-%02d", i+1),
		}
	}
	snap := board.Snapshot{
		Team:          board.Summary{ID: "g1", Title: "Tail Detach", Version: 1},
		Chat:          append([]board.ChatMessage(nil), all[6:]...), // 8 rows = buffer cap
		ChatTotal:     14,
		ChatTruncated: true,
		ChatCursor:    all[6].Cursor,
	}
	client := &chatClient{
		snap: snap,
		pages: map[string]board.ChatPage{
			all[6].Cursor: {Messages: all[0:6], Total: 14, HasMore: false},
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.streamMaxBuffer = 8
	m.width, m.height = 100, 16
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	if !m.streamFollow {
		t.Fatal("expected streamFollow=true at initial live tail")
	}

	// Press O while at live tail with buffer full -> detaches live tail and MUST pause streamFollow!
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
	if !m.streamDetached {
		t.Fatal("expected streamDetached=true after exceeding buffer cap")
	}
	if m.streamFollow {
		t.Fatal("streamFollow must be false once live tail is detached")
	}
	view := ansi.Strip(strings.Join(m.streamView(100, 12), "\n"))
	if strings.Contains(view, "Live tail") {
		t.Fatalf("detached older window must NOT display Live tail:\n%s", view)
	}
}

func TestChatStreamRound5PaginationInvariants(t *testing.T) {
	makeMsgs := func(n int) []board.ChatMessage {
		out := make([]board.ChatMessage, n)
		for i := 0; i < n; i++ {
			out[i] = board.ChatMessage{
				ID:         fmt.Sprintf("m-%02d", i+1),
				Seq:        int64(i + 1),
				Kind:       "message",
				Sender:     "root",
				SenderName: "Main",
				Summary:    fmt.Sprintf("row %02d", i+1),
				Cursor:     fmt.Sprintf("c-%02d", i+1),
			}
		}
		return out
	}

	t.Run("single_flight_prevents_wedged_direction_in_detached_window", func(t *testing.T) {
		all := makeMsgs(20)
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Single Flight", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[16:]...), // m-17..m-20
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[16].Cursor,
		}
		client := &chatClient{snap: snap}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[16].Cursor {
				return board.ChatPage{Messages: all[12:16], Total: 20, HasMore: true, Cursor: all[12].Cursor}
			}
			if before == all[12].Cursor {
				return board.ChatPage{Messages: all[8:12], Total: 20, HasMore: true, Cursor: all[8].Cursor}
			}
			if before == all[8].Cursor {
				return board.ChatPage{Messages: all[4:8], Total: 20, HasMore: true, Cursor: all[4].Cursor}
			}
			if after == all[15].Cursor {
				return board.ChatPage{Messages: all[16:20], Total: 20, HasMore: true, Cursor: all[16].Cursor, HasNewer: false}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 8
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// Walk back into detached middle window m-09..m-16 (HasMore=true AND HasNewer=true).
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached || !m.streamHasMore || !m.streamHasNewer {
			t.Fatalf("expected detached middle window, got detached=%v hasMore=%v hasNewer=%v", m.streamDetached, m.streamHasMore, m.streamHasNewer)
		}

		// Start newer request, then press O before newer returns.
		newerCmd := m.loadNewerChatPage()
		if newerCmd == nil {
			t.Fatal("expected newer page command")
		}
		olderCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
		// Deliver newer first, then older if any was issued.
		m.send(newerCmd())
		if olderCmd != nil {
			m.send(olderCmd())
		}

		// Neither direction may remain wedged!
		if m.streamHasMore {
			nextOlder := m.loadOlderChatPage()
			if nextOlder == nil {
				t.Fatal("older direction remained permanently wedged after opposite-direction race")
			}
			m.send(nextOlder())
		}
	})

	t.Run("pressing_O_then_G_while_attached_fences_in_flight_older_response", func(t *testing.T) {
		all := makeMsgs(14)
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "O then G", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[6:]...), // 8 rows = buffer cap
			ChatTotal:     14,
			ChatTruncated: true,
			ChatCursor:    all[6].Cursor,
		}
		client := &chatClient{
			snap: snap,
			pages: map[string]board.ChatPage{
				all[6].Cursor: {Messages: all[0:6], Total: 14, HasMore: false},
			},
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 8
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// While attached at full buffer, press O (in-flight), then press G before O completes.
		staleO := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
		if staleO == nil {
			t.Fatal("expected in-flight O command")
		}
		staleMsg := staleO()
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
		m.send(staleMsg)

		if m.streamDetached || !m.streamFollow {
			t.Fatalf("stale O response after G must NOT detach live tail: detached=%v follow=%v", m.streamDetached, m.streamFollow)
		}
		msgs := m.visibleStreamMessages()
		if msgs[len(msgs)-1].ID != "m-14" {
			t.Fatalf("expected live tail m-14 after G, got %s", msgs[len(msgs)-1].ID)
		}
	})

	t.Run("final_newer_reply_does_not_resurrect_cancelled_assignment", func(t *testing.T) {
		all := makeMsgs(12)
		all[7].Kind = "assign"
		all[7].ID = "m-08-cancelled"
		snap1 := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Reattach Cancel", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[6:]...), // m-07..m-12
			ChatTotal:     12,
			ChatTruncated: true,
			ChatCursor:    all[6].Cursor,
		}
		client := &chatClient{snap: snap1}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[6].Cursor {
				return board.ChatPage{Messages: all[0:6], Total: 12, HasMore: false}
			}
			if after == all[5].Cursor {
				// Stale server page computed before m-08-cancelled was cancelled!
				return board.ChatPage{Messages: all[6:12], Total: 12, HasMore: true, Cursor: all[6].Cursor, HasNewer: false}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 6
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

		// Detach to m-01..m-06.
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached {
			t.Fatal("expected detached window m-01..m-06")
		}

		// Start final newer fetch (which still contains m-08-cancelled).
		newerCmd := m.loadNewerChatPage()
		if newerCmd == nil {
			t.Fatal("expected newer page cmd")
		}
		newerMsg := newerCmd()

		// Before newerMsg arrives, version 2 snapshot cancels both boundary row m-07 and interior m-08-cancelled, and adds m-13!
		var snap2Chat []board.ChatMessage
		for _, msg := range all[6:] {
			if msg.ID != "m-07" && msg.ID != "m-08-cancelled" {
				snap2Chat = append(snap2Chat, msg)
			}
		}
		snap2Chat = append(snap2Chat, board.ChatMessage{
			ID: "m-13", Seq: 13, Kind: "message", Sender: "root", SenderName: "Main", Summary: "row 13", Cursor: "c-13",
		})
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Reattach Cancel", Version: 2},
			Chat:          snap2Chat,
			ChatTotal:     11,
			ChatTruncated: true,
			ChatCursor:    snap2Chat[0].Cursor,
		}})

		// Deliver the final newer reply: neither m-07 nor m-08-cancelled may be resurrected!
		m.send(newerMsg)
		for _, msg := range m.visibleStreamMessages() {
			if msg.ID == "m-07" || msg.ID == "m-08-cancelled" {
				t.Fatalf("final newer reply resurrected cancelled assignment %s: %+v", msg.ID, m.visibleStreamMessages())
			}
		}
	})

	t.Run("previewing_older_card_preserves_streamOlder_across_boundary_shift", func(t *testing.T) {
		all := makeMsgs(10)
		snap1 := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Preview Older", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[4:9]...), // m-05..m-09
			ChatTotal:     9,
			ChatTruncated: true,
			ChatCursor:    all[4].Cursor,
		}
		client := &chatClient{
			snap: snap1,
			pages: map[string]board.ChatPage{
				all[4].Cursor: {Messages: all[0:4], Total: 9, HasMore: false},
			},
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))

		// Scroll up to older card m-02 and open its Preview (Enter).
		lines := m.streamLines(m.streamViewportWidth())
		for i, l := range lines {
			if l.anchor == "m-02" {
				m.streamFollow = false
				m.scroll = i
				m.streamSelected = "m-02"
				break
			}
		}
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if m.panel != previewPanel {
			t.Fatalf("expected previewPanel, got %v", m.panel)
		}

		// While previewing m-02, a new message m-10 shifts snapshot boundary from m-05 to m-06.
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Preview Older", Version: 2},
			Chat:          append([]board.ChatMessage(nil), all[5:10]...), // m-06..m-10
			ChatTotal:     10,
			ChatTruncated: true,
			ChatCursor:    all[5].Cursor,
		}})

		// Press q to return to Chat -> m-02 must STILL be loaded and selected!
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}}))
		if m.panel != chatPanel || m.streamSelected != "m-02" {
			t.Fatalf("returning from preview lost older card m-02: panel=%v selected=%q", m.panel, m.streamSelected)
		}
	})

	t.Run("jumping_with_J_to_last_card_in_detached_window_keeps_follow_false", func(t *testing.T) {
		all := makeMsgs(20)
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Detached J", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[14:]...), // m-15..m-20
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}
		client := &chatClient{snap: snap}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[14].Cursor {
				return board.ChatPage{Messages: all[8:14], Total: 20, HasMore: true, Cursor: all[8].Cursor}
			}
			if before == all[8].Cursor {
				return board.ChatPage{Messages: all[0:8], Total: 20, HasMore: false}
			}
			if after == all[7].Cursor {
				return board.ChatPage{Messages: all[8:12], Total: 20, HasMore: true, Cursor: all[8].Cursor, HasNewer: true, NextCursor: all[11].Cursor}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 8
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// Walk back to detached m-01..m-08 (with multiple pages ahead: HasNewer=true).
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached || !m.streamHasNewer {
			t.Fatalf("expected detached window with HasNewer=true")
		}

		// Jump with J to the last card m-08 in the detached window.
		cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'9'}})
		_ = cmd
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}}))
		if m.streamFollow {
			t.Fatal("J to last card of detached window must NOT set streamFollow=true")
		}
		if m.scroll == 0 {
			t.Fatal("loading newer page after J at detached bottom must NOT jump viewport to scroll=0")
		}
	})

	t.Run("two_page_stale_nonfinal_reply_does_not_resurrect_cancelled_assignment", func(t *testing.T) {
		all := makeMsgs(15)
		all[8].Kind = "assign"
		all[8].ID = "m-09-cancelled"
		// Initial live snapshot V1: m-09-cancelled..m-14 (6 rows, ChatTotal=14).
		snap1 := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Two Page Cancel", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[8:14]...),
			ChatTotal:     14,
			ChatTruncated: true,
			ChatCursor:    all[8].Cursor,
		}
		client := &chatClient{snap: snap1}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[8].Cursor {
				// Detached window m-01..m-08 (8 rows = cap) at V1.
				return board.ChatPage{Messages: all[0:8], Total: 14, HasMore: false, Version: 1}
			}
			if after == all[7].Cursor {
				// Stale nonfinal page computed at V1: m-09-cancelled..m-12 (HasNewer=true).
				return board.ChatPage{Messages: all[8:12], Total: 14, HasMore: true, Cursor: all[8].Cursor, HasNewer: true, NextCursor: all[11].Cursor, Version: 1}
			}
			if after == all[11].Cursor {
				// Final page computed at V2: m-13..m-15 (HasNewer=false).
				return board.ChatPage{Messages: all[12:15], Total: 14, HasMore: true, Cursor: all[12].Cursor, HasNewer: false, Version: 2}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 8
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

		// 1. Detach to m-01..m-08 at V1.
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached {
			t.Fatal("expected detached m-01..m-08")
		}

		// 2. Start nonfinal newer fetch (m-09-cancelled..m-12 at V1), do not deliver yet.
		nonFinalCmd := m.loadNewerChatPage()
		if nonFinalCmd == nil {
			t.Fatal("expected nonfinal newer cmd")
		}
		nonFinalMsg := nonFinalCmd()

		// 3. Before nonfinal arrives, V2 snapshot cancels m-09-cancelled and appends m-15 (live: m-10..m-15).
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Two Page Cancel", Version: 2},
			Chat:          append([]board.ChatMessage(nil), all[9:15]...),
			ChatTotal:     14,
			ChatTruncated: true,
			ChatCursor:    all[9].Cursor,
		}})

		// 4. Deliver stale nonfinal reply (V1 -> keeps m-05..m-12 including m-09-cancelled & m-10),
		//    then fetch and deliver final reply (V2 -> m-13..m-15; combined retains m-08, m-09-cancelled, m-10..m-15).
		m.send(nonFinalMsg)
		finalCmd := m.loadNewerChatPage()
		if finalCmd == nil {
			t.Fatal("expected final newer cmd")
		}
		m.send(finalCmd())

		// 5. Must reattach cleanly to live m-10..m-15 with exact IDs (zero m-09-cancelled).
		if m.streamDetached || m.streamHasNewer {
			t.Fatalf("expected clean reattachment, got detached=%v hasNewer=%v", m.streamDetached, m.streamHasNewer)
		}
		var gotIDs []string
		for _, msg := range m.visibleStreamMessages() {
			gotIDs = append(gotIDs, msg.ID)
		}
		want := "m-10,m-11,m-12,m-13,m-14,m-15"
		if strings.Join(gotIDs, ",") != want {
			t.Fatalf("after two-page reattach got IDs %v, want [%s]", gotIDs, want)
		}
	})

	t.Run("cancelling_older_prefix_assignment_invalidates_cached_prefix_and_fences_in_flight_O", func(t *testing.T) {
		for _, arrivalOrder := range []string{"v1_before_v2", "v1_after_v2"} {
			t.Run(arrivalOrder, func(t *testing.T) {
				all := makeMsgs(6)
				all[0].Kind = "assign"
				all[0].ID = "m-01-withdrawn"
				// V1: 6 total rows; live window shows #2..#6 (5 rows), #1 sits in older prefix.
				snap1 := board.Snapshot{
					Team:          board.Summary{ID: "g1", Title: "Prefix Cancel", Version: 1},
					Chat:          append([]board.ChatMessage(nil), all[1:6]...),
					ChatTotal:     6,
					ChatTruncated: true,
					ChatCursor:    all[1].Cursor,
				}
				client := &chatClient{
					snap: snap1,
					pages: map[string]board.ChatPage{
						all[1].Cursor: {Messages: all[0:1], Total: 6, HasMore: false, Version: 1},
					},
				}
				m := newModel(t.Context(), client, "g1", false)
				t.Cleanup(m.cancel)
				m.width, m.height = 100, 14
				m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

				// V2 cancels unread assignment #1 in the prefix: first live ID is STILL m-02,
				// but ChatTotal drops from 6 to 5 and ChatTruncated flips to false!
				snap2 := board.Snapshot{
					Team:          board.Summary{ID: "g1", Title: "Prefix Cancel", Version: 2},
					Chat:          append([]board.ChatMessage(nil), all[1:6]...),
					ChatTotal:     5,
					ChatTruncated: false,
					ChatCursor:    "",
				}

				oCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
				if oCmd == nil {
					t.Fatal("expected O command at V1")
				}
				oMsg := oCmd()

				if arrivalOrder == "v1_before_v2" {
					m.send(oMsg)
					m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap2})
				} else {
					m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap2})
					m.send(oMsg)
				}

				if m.snapshot.ChatTotal != 5 {
					t.Fatalf("%s: ChatTotal = %d, want 5", arrivalOrder, m.snapshot.ChatTotal)
				}
				if m.streamHasMore {
					t.Fatalf("%s: expected streamHasMore=false after prefix emptied", arrivalOrder)
				}
				var gotIDs []string
				for _, msg := range m.visibleStreamMessages() {
					gotIDs = append(gotIDs, msg.ID)
				}
				want := "m-02,m-03,m-04,m-05,m-06"
				if strings.Join(gotIDs, ",") != want {
					t.Fatalf("%s: withdrawn prefix assignment remained visible: got %v, want [%s]", arrivalOrder, gotIDs, want)
				}
			})
		}
	})

	t.Run("filtered_single_screen_detached_window_uses_motion_direction_for_paging", func(t *testing.T) {
		all := makeMsgs(20)
		all[10].Summary = "UNIQUE_MATCH_ROW"
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Filter Dir", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[14:]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}
		var calls []string
		client := &chatClient{snap: snap}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before != "" {
				calls = append(calls, "older:"+before)
				if before == all[14].Cursor {
					return board.ChatPage{Messages: all[8:14], Total: 20, HasMore: true, Cursor: all[8].Cursor}
				}
				return board.ChatPage{Messages: all[0:8], Total: 20, HasMore: false}
			}
			calls = append(calls, "newer:"+after)
			return board.ChatPage{Messages: all[14:20], Total: 20, HasMore: true, Cursor: all[14].Cursor, HasNewer: false}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 6
		m.width, m.height = 100, 16
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// Detach to middle window m-09..m-14 with BOTH HasMore=true AND HasNewer=true!
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached || !m.streamHasMore || !m.streamHasNewer {
			t.Fatalf("expected detached middle window, got detached=%v hasMore=%v hasNewer=%v", m.streamDetached, m.streamHasMore, m.streamHasNewer)
		}
		// Apply filter matching only 1 row so scroll == last == 0.
		m.streamQuery = []rune("UNIQUE_MATCH_ROW")
		m.scroll = 0
		calls = nil

		// Pressing Down (j) or WheelDown must request NEWER (not older!).
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyDown}))
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "newer:") {
			t.Fatalf("Down key at scroll==last==0 requested %v, want newer", calls)
		}
	})

	t.Run("blocking_chatpage_rpc_is_cancelled_and_serialized_across_O_G_O", func(t *testing.T) {
		all := makeMsgs(14)
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Blocking RPC", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[6:]...),
			ChatTotal:     14,
			ChatTruncated: true,
			ChatCursor:    all[6].Cursor,
		}
		var active, maxConcurrent, totalCalls int
		started := make(chan struct{}, 4)
		cancelled := make(chan struct{}, 4)
		release := make(chan struct{})
		client := &chatClient{snap: snap}
		client.pageCtxFn = func(ctx context.Context, before, _ string, _ int) (board.ChatPage, error) {
			totalCalls++
			active++
			if active > maxConcurrent {
				maxConcurrent = active
			}
			defer func() { active-- }()
			started <- struct{}{}
			if totalCalls == 1 {
				select {
				case <-ctx.Done():
					cancelled <- struct{}{}
					return board.ChatPage{}, ctx.Err()
				case <-release:
					return board.ChatPage{Messages: all[0:6], Total: 14, HasMore: false}, nil
				}
			}
			return board.ChatPage{Messages: all[0:6], Total: 14, HasMore: false}, nil
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// First O launches blocked RPC #1.
		cmd1 := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
		if cmd1 == nil {
			t.Fatal("expected cmd1 for first O")
		}
		ch1 := make(chan tea.Msg, 1)
		go func() { ch1 <- cmd1() }()
		<-started

		// Press G while RPC #1 is still blocked -> MUST cancel RPC #1's context!
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})

		// Press O again BEFORE RPC #1 delivers its cancellation msg -> must NOT run concurrently!
		cmd2 := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
		if cmd2 != nil {
			// If a second cmd ran immediately while #1 was still active, that would stack RPCs!
			t.Fatal("second O must wait for blocked first RPC to exit instead of stacking concurrent RPCs")
		}

		// Wait for RPC #1 to observe context cancellation and deliver its msg, which triggers queued O #2!
		<-cancelled
		msg1 := <-ch1
		_, followUp := m.Update(msg1)
		drainCmd(m, followUp)

		if maxConcurrent > 1 {
			t.Fatalf("expected serialized ChatPage RPCs (maxConcurrent=1), got %d", maxConcurrent)
		}
		if totalCalls != 2 {
			t.Fatalf("expected queued second O to run after first exited (totalCalls=2), got %d", totalCalls)
		}
		if m.visibleStreamMessages()[0].ID != "m-01" {
			t.Fatalf("expected queued second O to load m-01, got %s", m.visibleStreamMessages()[0].ID)
		}
	})

	t.Run("detached_middle_window_heading_does_not_say_latest", func(t *testing.T) {
		all := makeMsgs(20)
		snap := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Heading Label", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[14:]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}
		client := &chatClient{snap: snap}
		client.pageFn = func(before, _ string, _ int) board.ChatPage {
			if before == all[14].Cursor {
				return board.ChatPage{Messages: all[8:14], Total: 20, HasMore: true, Cursor: all[8].Cursor}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 6
		m.width, m.height = 120, 16
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached {
			t.Fatal("expected detached middle window")
		}
		view := ansi.Strip(strings.Join(m.streamView(120, 12), "\n"))
		if strings.Contains(view, "latest 6 of 20") {
			t.Fatalf("detached middle window must NOT say 'latest':\n%s", view)
		}
		if !strings.Contains(view, "showing 6 of 20") {
			t.Fatalf("expected 'showing 6 of 20' in detached heading:\n%s", view)
		}
	})

	t.Run("forward_reattach_with_missing_anchor_lands_on_first_surviving_forward_row", func(t *testing.T) {
		all := makeMsgs(20)
		// Initial V1 live snapshot: m-15..m-20 (6 rows), total 20.
		snap1 := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Forward Anchor", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[14:20]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}
		client := &chatClient{snap: snap1}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[14].Cursor {
				return board.ChatPage{Messages: all[0:14], Total: 20, HasMore: false, Version: 1}
			}
			if after == all[13].Cursor {
				return board.ChatPage{Messages: all[14:20], Total: 20, HasMore: true, Cursor: all[14].Cursor, HasNewer: false, Version: 2}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 14
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

		// 1. Detach back to #1..14 at V1.
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		if !m.streamDetached || !m.streamHasNewer {
			t.Fatalf("expected detached #1..14 with HasNewer=true, got detached=%v hasNewer=%v", m.streamDetached, m.streamHasNewer)
		}

		// 2. Status-only update advances Team.Version from 1 -> 2 while detached.
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Forward Anchor", Version: 2},
			Chat:          append([]board.ChatMessage(nil), all[14:20]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}})

		// 3. Scroll down to bottom of detached #1..14, then press Down to fetch #15..20.
		lines := m.streamLines(m.streamViewportWidth())
		m.streamFollow = false
		m.scroll = max(0, len(lines)-m.pageSize())
		m.syncStreamSelectionToViewport()
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyDown}))

		if m.streamDetached || m.streamHasNewer {
			t.Fatalf("expected reattached live window, got detached=%v hasNewer=%v", m.streamDetached, m.streamHasNewer)
		}
		view := ansi.Strip(strings.Join(m.streamView(100, 10), "\n"))
		if !strings.Contains(view, "row 15") {
			t.Fatalf("forward reattach with dropped anchor skipped first forward row 15:\n%s", view)
		}
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if m.panel != previewPanel || m.previewBody != "row 15" {
			t.Fatalf("Enter after forward reattach opened %q, want row 15", m.previewBody)
		}
	})

	t.Run("live_follow_selects_visible_tail_card_when_statuses_fill_short_viewport", func(t *testing.T) {
		chat := []board.ChatMessage{
			{ID: "res-1", Seq: 1, Kind: "result", Sender: "w1", SenderName: "Worker", Summary: "Offscreen historical result"},
		}
		for i := 1; i <= 6; i++ {
			chat = append(chat, board.ChatMessage{
				ID:      fmt.Sprintf("status:t%d", i),
				Kind:    "status",
				State:   "running",
				Title:   fmt.Sprintf("Active Task %d", i),
				Summary: fmt.Sprintf("Working status %d", i),
			})
		}
		snap := board.Snapshot{
			Team: board.Summary{ID: "g1", Title: "Status Tail", Version: 1, Total: 6, Running: 6},
			Chat: chat,
		}
		client := &chatClient{snap: snap}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 30
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// Shrink viewport so trailing status cards fill the entire screen and res-1 is off-screen.
		m.send(tea.WindowSizeMsg{Width: 100, Height: 12})
		viewResize := ansi.Strip(strings.Join(m.streamView(100, 8), "\n"))
		if strings.Contains(viewResize, "Offscreen historical result") {
			t.Fatalf("test setup expected res-1 to be off-screen on short viewport:\n%s", viewResize)
		}
		if m.streamSelected == "res-1" {
			t.Fatalf("resize in live follow kept off-screen res-1 selected while only statuses are visible")
		}
		// Press G explicitly and verify Enter opens a visible status card, NOT off-screen res-1.
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
		if m.streamSelected == "res-1" {
			t.Fatalf("G in live follow selected off-screen res-1 while only statuses are visible")
		}
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if m.panel != previewPanel || !strings.Contains(m.previewBody, "Working status") {
			t.Fatalf("Enter on short live-tail viewport opened off-screen %q instead of visible status", m.previewBody)
		}
	})

	t.Run("off_panel_forward_reattach_updates_saved_viewport_to_first_surviving_row", func(t *testing.T) {
		all := makeMsgs(20)
		snap1 := board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Off Panel Forward", Version: 1},
			Chat:          append([]board.ChatMessage(nil), all[14:20]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}
		client := &chatClient{snap: snap1}
		client.pageFn = func(before, after string, _ int) board.ChatPage {
			if before == all[14].Cursor {
				return board.ChatPage{Messages: all[0:14], Total: 20, HasMore: false, Version: 1}
			}
			if after == all[13].Cursor {
				return board.ChatPage{Messages: all[14:20], Total: 20, HasMore: true, Cursor: all[14].Cursor, HasNewer: false, Version: 2}
			}
			return board.ChatPage{}
		}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.streamMaxBuffer = 14
		m.width, m.height = 100, 14
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap1})

		// 1. Detach back to #1..14 at V1, bump Team.Version -> 2 while detached.
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}}))
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: board.Snapshot{
			Team:          board.Summary{ID: "g1", Title: "Off Panel Forward", Version: 2},
			Chat:          append([]board.ChatMessage(nil), all[14:20]...),
			ChatTotal:     20,
			ChatTruncated: true,
			ChatCursor:    all[14].Cursor,
		}})

		// 2. Scroll to bottom of detached #1..14, press Down (defer reply!), then Tab away!
		lines := m.streamLines(m.streamViewportWidth())
		m.streamFollow = false
		m.scroll = max(0, len(lines)-m.pageSize())
		m.syncStreamSelectionToViewport()
		downCmd := m.handleKey(tea.KeyMsg{Type: tea.KeyDown})
		if downCmd == nil {
			t.Fatal("expected Down to start newer page cmd")
		}
		m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
		if m.panel != tasksPanel {
			t.Fatalf("expected tasksPanel after Tab, got %v", m.panel)
		}

		// 3. Deliver the deferred newer page reply while OFF-panel, then Shift+Tab back to Chat.
		drainCmd(m, downCmd)
		m.handleKey(tea.KeyMsg{Type: tea.KeyShiftTab})
		if m.panel != chatPanel {
			t.Fatalf("expected chatPanel after Shift+Tab, got %v", m.panel)
		}
		view := ansi.Strip(strings.Join(m.streamView(100, 10), "\n"))
		if !strings.Contains(view, "row 15") {
			t.Fatalf("returning via Shift+Tab after off-panel forward reattach skipped row 15:\n%s", view)
		}
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if m.panel != previewPanel || m.previewBody != "row 15" {
			t.Fatalf("Enter after off-panel forward reattach opened %q, want row 15", m.previewBody)
		}
	})

	t.Run("non_follow_resize_reconciles_offscreen_selection_before_enter", func(t *testing.T) {
		chat := []board.ChatMessage{
			{ID: "res-1", Seq: 1, Kind: "result", Sender: "w1", SenderName: "Worker", Summary: "Top historical result"},
		}
		for i := 1; i <= 6; i++ {
			chat = append(chat, board.ChatMessage{
				ID:      fmt.Sprintf("status:t%d", i),
				Kind:    "status",
				State:   "running",
				Title:   fmt.Sprintf("Active Task %d", i),
				Summary: fmt.Sprintf("Working status %d", i),
			})
		}
		snap := board.Snapshot{
			Team: board.Summary{ID: "g1", Title: "NonFollow Resize", Version: 1, Total: 6, Running: 6},
			Chat: chat,
		}
		client := &chatClient{snap: snap}
		m := newModel(t.Context(), client, "g1", false)
		t.Cleanup(m.cancel)
		m.width, m.height = 100, 30
		m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

		// At 100x30 all cards fit: press 5J to select status:t5 (scroll stays at top, follow=false).
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'5'}})
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
		if m.streamFollow || m.streamSelected != "status:t5" {
			t.Fatalf("setup expected follow=false selected=status:t5, got follow=%v selected=%q", m.streamFollow, m.streamSelected)
		}

		// Shrink viewport to 100x12 -> top anchor stays on res-1, pushing status:t5 off-screen!
		m.send(tea.WindowSizeMsg{Width: 100, Height: 12})
		view := ansi.Strip(strings.Join(m.streamView(100, 8), "\n"))
		if strings.Contains(view, "Working status 5") {
			t.Fatalf("test setup expected status:t5 to be off-screen after shrink:\n%s", view)
		}
		drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if m.panel != previewPanel || !strings.Contains(view, m.previewBody) {
			t.Fatalf("Enter after non-follow shrink opened off-screen %q while viewport showed:\n%s", m.previewBody, view)
		}
	})
}

func TestChatroomRendersArchivedSynthesisHistoryAcrossContinue(t *testing.T) {
	snap := discussionSnapshot()
	snap.Documents = append(snap.Documents,
		board.Document{Ref: "r-syn-1", Name: "result.md", Kind: "result", Path: "/tmp/syn1.md"},
		board.Document{Ref: "r-syn-2", Name: "result.md", Kind: "result", Path: "/tmp/syn2.md"},
	)
	snap.Discussions[0].State = "synthesized"
	snap.Discussions[0].Synthesizer = &board.DiscussionParticipant{Key: "arbiter", Provider: "codex"}
	snap.Discussions[0].SynthesisHistory = []board.DiscussionTurn{
		{
			Participant: "arbiter", Task: "t-syn-1", State: "done", Round: 1,
			Summary: "Round 1 arbiter verdict", ResultRef: "r-syn-1", CompletedAt: 1700000150,
		},
	}
	snap.Discussions[0].Synthesis = &board.DiscussionTurn{
		Participant: "arbiter", Task: "t-syn-2", State: "done", Round: 2,
		Summary: "Round 2 arbiter verdict", ResultRef: "r-syn-2", CompletedAt: 1700000250,
	}

	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "## Topic\nDebate topic",
			"f-guide-2": "## Guidance\nCheck synthesis",
			"r-turn-1":  "Arch R1 body",
			"r-turn-2":  "Backend R1 body",
			"r-turn-3":  "Arch R2 body",
			"r-syn-1":   "ARCHIVED_R1_SYNTHESIS_BODY",
			"r-syn-2":   "CURRENT_R2_SYNTHESIS_BODY",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 60
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 15)

	allText := func() string {
		lines := m.chatLines()
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = ansi.Strip(l.text)
		}
		return strings.Join(out, "\n")
	}()
	idxR1 := strings.Index(allText, "── Round 1")
	idxSyn1 := strings.Index(allText, "ARCHIVED_R1_SYNTHESIS_BODY")
	idxR2 := strings.Index(allText, "── Round 2")
	idxSyn2 := strings.Index(allText, "CURRENT_R2_SYNTHESIS_BODY")
	if idxR1 < 0 || idxSyn1 < 0 || idxR2 < 0 || idxSyn2 < 0 {
		t.Fatalf("missing expected round/synthesis blocks:\n%s", allText)
	}
	if !(idxR1 < idxSyn1 && idxSyn1 < idxR2 && idxR2 < idxSyn2) {
		t.Fatalf("expected chronological order R1 (%d) < Syn1 (%d) < R2 (%d) < Syn2 (%d)", idxR1, idxSyn1, idxR2, idxSyn2)
	}
}

func TestFoldTargetingNeverHitsOffscreenOrClobbersLiveTailClick(t *testing.T) {
	// 1. discussionChatPanel: selecting topic then jumping to tail with G must fold a visible tail card, NOT off-screen topic!
	snap := discussionSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "## Topic\n" + strings.Repeat("Topic line\n", 15),
			"f-guide-2": "## Guidance\n" + strings.Repeat("Guide line\n", 10),
			"r-turn-1":  strings.Repeat("Arch R1 line\n", 15),
			"r-turn-2":  strings.Repeat("Backend R1 line\n", 15),
			"r-turn-3":  "VISIBLE_TAIL_TURN_3\n" + strings.Repeat("Arch R2 line\n", 10),
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 18
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)

	// Jump to top, select topic explicitly.
	m.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
	if m.chatSelected != "topic" {
		t.Fatalf("expected topic selected at top, got %q", m.chatSelected)
	}
	// Jump to bottom with G (topic is now off-screen!).
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if m.chatSelected == "topic" {
		t.Fatalf("jumping to tail with G left off-screen topic selected")
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if m.chatCollapsed["topic"] {
		t.Fatalf("Space at live tail folded off-screen topic!")
	}
	visible, _, _ := m.chatVisibleAnchors()
	foldedVisible := false
	for anchor, collapsed := range m.chatCollapsed {
		if collapsed && visible[anchor] {
			foldedVisible = true
		}
	}
	if !foldedVisible {
		t.Fatalf("Space at live tail should fold a visible tail card, collapsed=%v visible=%v", m.chatCollapsed, visible)
	}

	// Opening a long discussion chatroom at live tail leaves chatSelected empty:
	// first J must select a visible tail card (NOT off-screen topic), and K/counts
	// from unselected live-tail or mid-scroll positions must start from visible cards.
	openAtTail := func() *model {
		mt := newModel(t.Context(), &chatClient{snap: snap, bodies: client.bodies}, "g1", false)
		t.Cleanup(mt.cancel)
		mt.width, mt.height = 100, 18
		mt.send(snapshotMsg{team: "g1", generation: mt.generation, snapshot: snap})
		mt.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		drainAllChatWaves(t, mt, mt.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)
		return mt
	}

	mTailJ := openAtTail()
	tailVis, _, _ := mTailJ.chatVisibleAnchors()
	mTailJ.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
	if mTailJ.chatSelected == "topic" || !tailVis[mTailJ.chatSelected] {
		t.Fatalf("first J at live tail jumped off-screen: selected=%q scroll=%d visible=%v", mTailJ.chatSelected, mTailJ.scroll, tailVis)
	}

	// Counted 2K from unselected live tail must step backward from the visible tail card.
	mTail2K := openAtTail()
	anchors := mTail2K.chatCollapsibleAnchors()
	mTail2K.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	mTail2K.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'K'}})
	wantTail2K := anchors[max(0, len(anchors)-2)]
	if mTail2K.chatSelected != wantTail2K {
		t.Fatalf("2K at unselected live tail: got %q, want %q (anchors=%v)", mTail2K.chatSelected, wantTail2K, anchors)
	}

	// Manual scroll to middle while unselected: J/2J start from first visible card,
	// K/2K start from last visible card, never jumping to global ends.
	mMid := openAtTail()
	midLines := mMid.chatLines()
	midIdx := -1
	for i, line := range midLines {
		if line.anchor == anchors[2] {
			midIdx = i
			break
		}
	}
	if midIdx < 0 {
		t.Fatalf("could not find anchor %q in chat lines", anchors[2])
	}
	mMid.chatFollow = false
	mMid.chatSelected = ""
	mMid.clampChatScroll(midIdx)
	mMid.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
	if mMid.chatSelected != anchors[2] {
		t.Fatalf("first J at mid-scroll unselected: got %q, want %q", mMid.chatSelected, anchors[2])
	}
	mMid.chatSelected = ""
	mMid.clampChatScroll(midIdx)
	mMid.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	mMid.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
	if mMid.chatSelected != anchors[3] {
		t.Fatalf("2J at mid-scroll unselected: got %q, want %q", mMid.chatSelected, anchors[3])
	}
	mMid.chatSelected = ""
	mMid.clampChatScroll(midIdx)
	midVis, _, _ := mMid.chatVisibleAnchors()
	lastMidIdx := -1
	for i := len(anchors) - 1; i >= 0; i-- {
		if midVis[anchors[i]] {
			lastMidIdx = i
			break
		}
	}
	mMid.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	mMid.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'K'}})
	wantMid2K := anchors[max(0, lastMidIdx-1)]
	if mMid.chatSelected != wantMid2K {
		t.Fatalf("2K at mid-scroll unselected: got %q, want %q (lastMidIdx=%d anchors=%v)", mMid.chatSelected, wantMid2K, lastMidIdx, anchors)
	}

	// M10: In a tiny 1-2 row viewport showing ONLY the concluded footer (or ONLY header metadata at Home),
	// Space/z must leave fold state completely unchanged instead of folding an invisible card!
	snapTiny := discussionSnapshot()
	snapTiny.Discussions[0].State = "concluded"
	mTiny := newModel(t.Context(), &chatClient{snap: snapTiny, bodies: client.bodies}, "g1", false)
	t.Cleanup(mTiny.cancel)
	mTiny.width, mTiny.height = 100, 7
	mTiny.send(snapshotMsg{team: "g1", generation: mTiny.generation, snapshot: snapTiny})
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, mTiny, mTiny.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)
	// At tail of concluded discussion with 1-2 body rows, only footer is visible -> Space/z must be a no-op!
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if len(mTiny.chatCollapsed) != 0 || mTiny.chatCollapseVer != 0 {
		t.Fatalf("Space folded an invisible card when only footer was visible: collapsed=%v ver=%d", mTiny.chatCollapsed, mTiny.chatCollapseVer)
	}
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	if len(mTiny.chatCollapsed) != 0 || mTiny.chatCollapseVer != 0 {
		t.Fatalf("z folded an invisible card when only footer was visible: collapsed=%v ver=%d", mTiny.chatCollapsed, mTiny.chatCollapseVer)
	}
	// At Home with 1-2 body rows showing only header metadata -> Space/z must also be a no-op!
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeyHome})
	mTiny.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if len(mTiny.chatCollapsed) != 0 || mTiny.chatCollapseVer != 0 {
		t.Fatalf("Space folded an invisible card when only header metadata was visible: collapsed=%v ver=%d", mTiny.chatCollapsed, mTiny.chatCollapseVer)
	}

	// M10: At 100x5 on a running discussion (0 actual body rows fit — only frame,
	// heading, and controls), Space and z must NOT fold any hidden card!
	snapZero := discussionSnapshot()
	mZero := newModel(t.Context(), &chatClient{snap: snapZero, bodies: client.bodies}, "g1", false)
	t.Cleanup(mZero.cancel)
	mZero.width, mZero.height = 100, 5
	mZero.send(snapshotMsg{team: "g1", generation: mZero.generation, snapshot: snapZero})
	mZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, mZero, mZero.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)
	if mZero.chatBodyRoom() != 0 {
		t.Fatalf("expected 0 body rows at 100x5, got %d", mZero.chatBodyRoom())
	}
	mZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	mZero.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if len(mZero.chatCollapsed) != 0 || mZero.chatCollapseVer != 0 {
		t.Fatalf("Space folded a hidden card with 0 body rows at 100x5: collapsed=%v ver=%d", mZero.chatCollapsed, mZero.chatCollapseVer)
	}
	mZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	if len(mZero.chatCollapsed) != 0 || mZero.chatCollapseVer != 0 {
		t.Fatalf("z folded a hidden card with 0 body rows at 100x5: collapsed=%v ver=%d", mZero.chatCollapsed, mZero.chatCollapseVer)
	}

	// 2. chatPanel: clicking an earlier visible card in live-tail mode must keep it selected for Space/Enter!
	snap2 := board.Snapshot{
		Team: board.Summary{ID: "g1", Title: "Click Live Tail", Version: 1, Total: 2, Done: 2},
		Chat: []board.ChatMessage{
			{ID: "m1", Seq: 1, Kind: "message", Sender: "w1", SenderName: "arch", Summary: "FIRST_CLICK_TARGET_BODY"},
			{ID: "m2", Seq: 2, Kind: "message", Sender: "w2", SenderName: "backend", Summary: "SECOND_TAIL_BODY"},
		},
	}
	client2 := &chatClient{snap: snap2}
	m2 := newModel(t.Context(), client2, "g1", false)
	t.Cleanup(m2.cancel)
	m2.width, m2.height = 120, 28
	m2.send(snapshotMsg{team: "g1", generation: m2.generation, snapshot: snap2})
	if !m2.streamFollow || m2.streamSelected != "m2" {
		t.Fatalf("expected initial live-tail on m2, got follow=%v selected=%q", m2.streamFollow, m2.streamSelected)
	}

	rendered := strings.Split(ansi.Strip(m2.View()), "\n")
	m1Y := -1
	for y, row := range rendered {
		if strings.Contains(row, "FIRST_CLICK_TARGET_BODY") {
			m1Y = y
			break
		}
	}
	if m1Y < 0 {
		t.Fatalf("could not locate m1 body in live-tail view:\n%s", strings.Join(rendered, "\n"))
	}
	// Click m1 while live-tail is active: must select & collapse m1 without snapping selection back to m2!
	m2.send(tea.MouseMsg{X: 40, Y: m1Y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m2.streamSelected != "m1" {
		t.Fatalf("clicking m1 in live-tail clobbered selection to %q", m2.streamSelected)
	}
	if !m2.streamCollapsed["m1"] {
		t.Fatalf("clicking m1 must collapse m1")
	}
	// Pressing Enter immediately opens m1, not m2!
	drainCmd(m2, m2.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if m2.panel != previewPanel || m2.previewBody != "FIRST_CLICK_TARGET_BODY" {
		t.Fatalf("Enter after clicking m1 opened %q, want FIRST_CLICK_TARGET_BODY", m2.previewBody)
	}

	// 3. Unified Chat (chatPanel) must NEVER fold off-screen messages on zero-row (100x5)
	// or divider-only (1-row viewport on inter-card divider) viewports!
	mStreamZero := newModel(t.Context(), client2, "g1", false)
	t.Cleanup(mStreamZero.cancel)
	mStreamZero.width, mStreamZero.height = 100, 5
	mStreamZero.send(snapshotMsg{team: "g1", generation: mStreamZero.generation, snapshot: snap2})
	if mStreamZero.chatBodyRoom() != 0 {
		t.Fatalf("expected 0 body rows in chatPanel at 100x5, got %d", mStreamZero.chatBodyRoom())
	}
	mStreamZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	mStreamZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	mStreamZero.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if len(mStreamZero.streamCollapsed) != 0 || mStreamZero.streamCollapseVer != 0 {
		t.Fatalf("Space folded hidden message in chatPanel at 100x5: collapsed=%v ver=%d", mStreamZero.streamCollapsed, mStreamZero.streamCollapseVer)
	}
	mStreamZero.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	if len(mStreamZero.streamCollapsed) != 0 || mStreamZero.streamCollapseVer != 0 {
		t.Fatalf("z folded hidden message in chatPanel at 100x5: collapsed=%v ver=%d", mStreamZero.streamCollapsed, mStreamZero.streamCollapseVer)
	}

	// Divider-only 1-row viewport in chatPanel (height=6 -> chatBodyRoom()==1 positioned on divider row).
	mStreamDiv := newModel(t.Context(), client2, "g1", false)
	t.Cleanup(mStreamDiv.cancel)
	mStreamDiv.width, mStreamDiv.height = 100, 6
	mStreamDiv.send(snapshotMsg{team: "g1", generation: mStreamDiv.generation, snapshot: snap2})
	if mStreamDiv.chatBodyRoom() != 1 {
		t.Fatalf("expected 1 body row in chatPanel at 100x6, got %d", mStreamDiv.chatBodyRoom())
	}
	sLines := mStreamDiv.streamLines(mStreamDiv.streamViewportWidth())
	divRow := -1
	for i, l := range sLines {
		if l.anchor == "" {
			divRow = i
			break
		}
	}
	if divRow < 0 {
		t.Fatalf("expected an inter-card divider row in chatPanel")
	}
	mStreamDiv.streamFollow = false
	mStreamDiv.scroll = divRow
	mStreamDiv.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if len(mStreamDiv.streamCollapsed) != 0 || mStreamDiv.streamCollapseVer != 0 {
		t.Fatalf("Space folded off-screen message on divider-only viewport: collapsed=%v ver=%d", mStreamDiv.streamCollapsed, mStreamDiv.streamCollapseVer)
	}
	mStreamDiv.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	if len(mStreamDiv.streamCollapsed) != 0 || mStreamDiv.streamCollapseVer != 0 {
		t.Fatalf("z folded off-screen message on divider-only viewport: collapsed=%v ver=%d", mStreamDiv.streamCollapsed, mStreamDiv.streamCollapseVer)
	}

	// 4. Notice banner occupying the last body row at 100x6 (chatBodyRoom()==0):
	// Space and z must dismiss the notice WITHOUT folding a previously invisible card!
	for _, key := range []tea.KeyMsg{
		{Type: tea.KeySpace},
		{Type: tea.KeyRunes, Runes: []rune{'z'}},
	} {
		// 4a. Unified Chat (chatPanel)
		mNoticeChat := newModel(t.Context(), client2, "g1", false)
		t.Cleanup(mNoticeChat.cancel)
		mNoticeChat.width, mNoticeChat.height = 100, 6
		mNoticeChat.send(snapshotMsg{team: "g1", generation: mNoticeChat.generation, snapshot: snap2})
		mNoticeChat.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
		if mNoticeChat.notice == "" || mNoticeChat.chatBodyRoom() != 0 {
			t.Fatalf("expected active notice reducing chatPanel bodyRoom to 0, got notice=%q room=%d", mNoticeChat.notice, mNoticeChat.chatBodyRoom())
		}
		mNoticeChat.handleKey(key)
		if len(mNoticeChat.streamCollapsed) != 0 || mNoticeChat.streamCollapseVer != 0 {
			t.Fatalf("key %q folded hidden message after dismissing notice in chatPanel: collapsed=%v ver=%d", key.String(), mNoticeChat.streamCollapsed, mNoticeChat.streamCollapseVer)
		}

		// 4b. Discussion Chatroom (discussionChatPanel)
		mNoticeRoom := newModel(t.Context(), &chatClient{snap: snapZero, bodies: client.bodies}, "g1", false)
		t.Cleanup(mNoticeRoom.cancel)
		mNoticeRoom.width, mNoticeRoom.height = 100, 6
		mNoticeRoom.send(snapshotMsg{team: "g1", generation: mNoticeRoom.generation, snapshot: snapZero})
		mNoticeRoom.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		drainAllChatWaves(t, mNoticeRoom, mNoticeRoom.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)
		mNoticeRoom.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
		if mNoticeRoom.notice == "" || mNoticeRoom.chatBodyRoom() != 0 {
			t.Fatalf("expected active notice reducing discussionChatPanel bodyRoom to 0, got notice=%q room=%d", mNoticeRoom.notice, mNoticeRoom.chatBodyRoom())
		}
		mNoticeRoom.handleKey(key)
		if len(mNoticeRoom.chatCollapsed) != 0 || mNoticeRoom.chatCollapseVer != 0 {
			t.Fatalf("key %q folded hidden card after dismissing notice in discussionChatPanel: collapsed=%v ver=%d", key.String(), mNoticeRoom.chatCollapsed, mNoticeRoom.chatCollapseVer)
		}

		// 4c. Discussion Chatroom at 100x10 with R notice: resnaps live tail cleanly so
		// rendered View() matches chatTargetAnchor(); and when parked on a 1-row divider-only
		// slice, Space and z must NEVER fold an off-screen turn!
		mRoomNoticeTail := newModel(t.Context(), &chatClient{snap: snapZero, bodies: client.bodies}, "g1", false)
		t.Cleanup(mRoomNoticeTail.cancel)
		mRoomNoticeTail.width, mRoomNoticeTail.height = 100, 10
		mRoomNoticeTail.send(snapshotMsg{team: "g1", generation: mRoomNoticeTail.generation, snapshot: snapZero})
		mRoomNoticeTail.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		drainAllChatWaves(t, mRoomNoticeTail, mRoomNoticeTail.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 10)
		mRoomNoticeTail.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
		if mRoomNoticeTail.notice == "" {
			t.Fatalf("expected notice from R with nothing to retry")
		}
		// Live tail resnapped: turn:t4 is visibly rendered in View().
		if !strings.Contains(ansi.Strip(mRoomNoticeTail.View()), "backend") {
			t.Fatalf("R notice in live tail discussionChatPanel left turn:t4 scrolled off-screen:\n%s", ansi.Strip(mRoomNoticeTail.View()))
		}
		// Now park scroll on the 1-row divider right above turn:t4 (bodyRoom == 1).
		rLines := mRoomNoticeTail.chatLines()
		rDivRow := -1
		for i := len(rLines) - 1; i >= 0; i-- {
			if rLines[i].anchor == "" && strings.Contains(ansi.Strip(rLines[i].text), "────") {
				rDivRow = i
				break
			}
		}
		if rDivRow < 0 {
			t.Fatalf("expected divider row before tail turn in discussionChatPanel")
		}
		mRoomNoticeTail.scroll = rDivRow
		if mRoomNoticeTail.chatBodyRoom() != 1 {
			t.Fatalf("expected 1 body row at 100x10 with active notice, got %d", mRoomNoticeTail.chatBodyRoom())
		}
		mRoomNoticeTail.handleKey(key)
		if len(mRoomNoticeTail.chatCollapsed) != 0 || mRoomNoticeTail.chatCollapseVer != 0 {
			t.Fatalf("key %q folded off-screen turn on 1-row divider-only discussionChatPanel viewport: collapsed=%v ver=%d", key.String(), mRoomNoticeTail.chatCollapsed, mRoomNoticeTail.chatCollapseVer)
		}
	}
}

func TestCollapsingTallCardSchedulesNewlyRevealedDeferredDocs(t *testing.T) {
	// 1. discussionChatPanel: collapsing a tall card must schedule newly revealed deferred card below it.
	snap := discussionSnapshot()
	snap.Discussions[0].Guidance = nil
	snap.Discussions[0].Rounds = nil
	bodies := map[string]string{"f-topic-1": "## Topic\nCollapse reload test"}
	for i := 1; i <= 52; i++ {
		ref := fmt.Sprintf("r-col-%02d", i)
		snap.Documents = append(snap.Documents, board.Document{
			Ref: ref, Name: "result.md", Kind: "result", Path: "/tmp/" + ref + ".md",
		})
		if i == 1 {
			bodies[ref] = "TALL_CARD_1\n" + strings.Repeat("Tall line\n", 40)
		} else {
			bodies[ref] = fmt.Sprintf("REVEALED_BODY_%02d", i)
		}
		snap.Discussions[0].Rounds = append(snap.Discussions[0].Rounds, board.DiscussionRound{
			Round: i,
			Turns: []board.DiscussionTurn{{
				Participant: "arch", Task: fmt.Sprintf("tc-%02d", i), State: "done",
				Stance: "propose", Summary: fmt.Sprintf("Sum %02d", i),
				ResultRef: ref, CompletedAt: int64(1700000000 + i), CompletedOrder: 1,
			}},
		})
	}
	client := &chatClient{snap: snap, bodies: bodies}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 100, 22
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainAllChatWaves(t, m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}), 30)

	// Scroll to top (tall card 1 fills the viewport), then mark card 2 deferred & evicted.
	drainAllChatWaves(t, m, m.handleKey(tea.KeyMsg{Type: tea.KeyHome}), 30)
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}}) // topic
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}}) // turn:tc-01
	delete(m.chatBodies, "r-col-02")
	m.deferChatRef("r-col-02")

	// Collapse tall card 1 -> must immediately return a cmd and load r-col-02!
	cmd := m.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if cmd == nil {
		t.Fatalf("collapsing tall card in discussionChatPanel returned nil cmd instead of loading newly revealed deferred doc")
	}
	drainAllChatWaves(t, m, cmd, 15)
	if _, ok := m.chatBodies["r-col-02"]; !ok {
		t.Fatalf("newly revealed deferred card r-col-02 did not load after collapsing tall card above it")
	}

	// 2. chatPanel: collapsing a tall message must also schedule newly revealed deferred message!
	var chat []board.ChatMessage
	var docs []board.Document
	sBodies := map[string]string{}
	for i := 1; i <= 52; i++ {
		ref := fmt.Sprintf("r-scol-%02d", i)
		docs = append(docs, board.Document{Ref: ref, Name: "result.md", Kind: "result", Path: "/tmp/" + ref + ".md"})
		if i == 1 {
			sBodies[ref] = "STREAM_TALL_1\n" + strings.Repeat("Stream tall line\n", 40)
		} else {
			sBodies[ref] = fmt.Sprintf("STREAM_REVEALED_%02d", i)
		}
		chat = append(chat, board.ChatMessage{
			ID: fmt.Sprintf("ms-%02d", i), Seq: int64(i), Kind: "result",
			Sender: "w1", SenderName: "arch", Summary: fmt.Sprintf("Sum %02d", i), DocRef: ref,
		})
	}
	snapS := board.Snapshot{
		Team:      board.Summary{ID: "g1", Title: "Stream Collapse Reload", Version: 1, Total: 52, Done: 52},
		Documents: docs,
		Chat:      chat,
		ChatTotal: 52,
	}
	clientS := &chatClient{snap: snapS, bodies: sBodies}
	mS := newModel(t.Context(), clientS, "g1", false)
	t.Cleanup(mS.cancel)
	mS.width, mS.height = 120, 22
	drainAllChatWaves(t, mS, mS.send(snapshotMsg{team: "g1", generation: mS.generation, snapshot: snapS}), 30)
	drainAllChatWaves(t, mS, mS.handleKey(tea.KeyMsg{Type: tea.KeyHome}), 30)
	delete(mS.chatBodies, "r-scol-02")
	mS.deferChatRef("r-scol-02")

	cmdS := mS.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	if cmdS == nil {
		t.Fatalf("collapsing tall card in chatPanel returned nil cmd instead of loading newly revealed deferred doc")
	}
	drainAllChatWaves(t, mS, cmdS, 15)
	if _, ok := mS.chatBodies["r-scol-02"]; !ok {
		t.Fatalf("newly revealed deferred stream doc r-scol-02 did not load after collapsing tall card above it")
	}
}
