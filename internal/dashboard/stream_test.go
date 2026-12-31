package dashboard

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func streamFixtureSnapshot() board.Snapshot {
	return board.Snapshot{
		Team: board.Summary{
			ID: "g1", TeamTitle: "Storage Design", MainAgent: "Codex", Version: 5,
			Total: 3, Done: 2, Running: 1,
		},
		Tasks: []board.Task{
			{ID: "t1", Key: "compare", Title: "Compare Storage", State: "done", Worker: "w1"},
			{ID: "t2", Key: "bench", Title: "Benchmark WAL", State: "done", Worker: "w1"},
			{ID: "t3", Key: "verify", Title: "Verify Eviction", State: "running", Worker: "w1"},
		},
		Workers: []board.Worker{
			{ID: "w1", Provider: "agy", Role: "arch", Online: true, Busy: true, Active: "t3"},
		},
		Documents: []board.Document{
			{Ref: "f-assign-1", Name: "task.md", Kind: "assignment", Title: "Compare Storage", Task: "t1", Path: "/tmp/t1-assign.md"},
			{Ref: "r-res-1", Name: "result.md", Kind: "result", Title: "Compare Storage", Task: "t1", Path: "/tmp/t1-result.md"},
			{Ref: "r-res-2", Name: "result.md", Kind: "result", Title: "Benchmark WAL", Task: "t2", Path: "/tmp/t2-result.md"},
		},
		Chat: []board.ChatMessage{
			{
				ID: "m1", Seq: 1, Time: 1700000001, Kind: "assign",
				Sender: "root", SenderName: "Codex", SenderRole: "Main",
				Recipient: "w1", RecipientName: "arch",
				TaskID: "t1", Title: "Compare Storage",
				Summary: "Compare SQLite WAL vs BoltDB for queue storage.",
				DocRef:  "f-assign-1",
			},
			{
				ID: "m2", Seq: 2, Time: 1700000010, Kind: "result",
				Sender: "w1", SenderName: "arch", SenderProvider: "agy", SenderRole: "arch",
				Recipient: "root", RecipientName: "Codex",
				TaskID: "t1", Stance: "propose", State: "done",
				Title:   "Compare Storage",
				Summary: "SQLite WAL wins on concurrent read snapshots.",
				DocRef:  "r-res-1",
			},
			{
				ID: "m3", Seq: 3, Time: 1700000020, Kind: "message",
				Sender: "root", SenderName: "Codex", SenderRole: "Main",
				Recipient: "w1", RecipientName: "arch",
				TaskID:  "t1",
				Summary: "What about fsync durability on crash?",
			},
			{
				ID: "m4", Seq: 4, Time: 1700000025, Kind: "reply",
				Sender: "w1", SenderName: "arch", SenderProvider: "agy",
				Recipient: "root", RecipientName: "Codex",
				TaskID:  "t1",
				Summary: "NORMAL sync with WAL checkpoints safely on macOS.",
			},
			{
				ID: "m5", Seq: 5, Time: 1700000040, Kind: "result",
				Sender: "w1", SenderName: "arch", SenderProvider: "agy",
				Recipient: "root", RecipientName: "Codex",
				TaskID: "t2", State: "done", Commit: "abc1234",
				Title:   "Benchmark WAL",
				Summary: "10k rows scan in 2.4ms.",
				DocRef:  "r-res-2",
			},
			{
				ID: "status:t3", Time: 1700000050, Kind: "status",
				Sender: "w1", SenderName: "arch", SenderProvider: "agy",
				TaskID: "t3", State: "running", Title: "Verify Eviction",
			},
		},
	}
}

func TestTeamOpensDirectlyIntoUnifiedIMStreamAndCyclesWithTab(t *testing.T) {
	snap := streamFixtureSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-assign-1": "Full assignment: Compare SQLite WAL vs BoltDB with latency numbers.",
			"r-res-1":    "# Storage Verdict\n\nSQLite WAL wins on concurrent read snapshots and crash recovery.",
			"r-res-2":    "# WAL Benchmark\n\n10k rows scanned in 2.4ms using 4 MiB RAM.",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 120, Height: 34})
	cmd := m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	if m.panel != chatPanel {
		t.Fatalf("opening a team must default to chatPanel, got %d", m.panel)
	}
	drainCmd(m, cmd)

	// Wide layout must show both the compact sidebar (Workers/Tasks) and the IM stream.
	wideView := ansi.Strip(m.View())
	for _, want := range []string{"WORKERS", "Codex", "arch", "SQLite WAL wins", "fsync durability", "Working"} {
		if !strings.Contains(wideView, want) {
			t.Fatalf("wide IM view missing %q:\n%s", want, wideView)
		}
	}

	// Narrow layout (48 cols) must render cleanly without sidebar overflow.
	m.send(tea.WindowSizeMsg{Width: 48, Height: 24})
	narrowView := ansi.Strip(m.View())
	if strings.Contains(narrowView, "WORKERS") {
		t.Fatalf("narrow IM view should omit wide sidebar:\n%s", narrowView)
	}
	if !strings.Contains(narrowView, "SQLite WAL") && !strings.Contains(narrowView, "Working") {
		t.Fatalf("narrow IM view missing conversation content:\n%s", narrowView)
	}

	// Tab cycles chatPanel -> tasksPanel -> workersPanel -> chatPanel.
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	if m.panel != tasksPanel {
		t.Fatalf("first Tab should open tasksPanel, got %d", m.panel)
	}
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	if m.panel != workersPanel {
		t.Fatalf("second Tab should open workersPanel, got %d", m.panel)
	}
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	if m.panel != chatPanel {
		t.Fatalf("third Tab should return to chatPanel, got %d", m.panel)
	}
}

func TestStreamMessageCursorEnterPreviewAndHistoryScroll(t *testing.T) {
	docs := map[string]string{}
	var chat []board.ChatMessage
	var docList []board.Document
	for i := 1; i <= 12; i++ {
		ref := fmt.Sprintf("r-%02d", i)
		docs[ref] = fmt.Sprintf("# Turn %02d Full Report\n\nDetailed reasoning for turn %02d.\nLine 2.\nLine 3.", i, i)
		docList = append(docList, board.Document{Ref: ref, Name: ref + ".md", Kind: "result", Title: fmt.Sprintf("Turn %02d", i), Path: "/tmp/" + ref + ".md"})
		chat = append(chat, board.ChatMessage{
			ID: fmt.Sprintf("m%02d", i), Seq: int64(i), Time: int64(1700000000 + i*10),
			Kind: "result", Sender: "w1", SenderName: "arch", SenderProvider: "agy",
			Recipient: "root", RecipientName: "Codex",
			Title:   fmt.Sprintf("Turn %02d", i),
			Summary: fmt.Sprintf("Summary for turn %02d", i),
			DocRef:  ref,
		})
	}
	snap := board.Snapshot{
		Team:      board.Summary{ID: "g1", TeamTitle: "Long Chat", Version: 1, Total: 12, Done: 12},
		Documents: docList,
		Chat:      chat,
	}
	client := &chatClient{snap: snap, bodies: docs}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 22})
	cmd := m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	drainCmd(m, cmd)

	// Starts following live tail at bottom.
	if !m.streamFollow {
		t.Fatal("chatPanel must start in live-tail follow mode")
	}

	// Scroll to top with gg -> auto-tail pauses, Turn 01 becomes visible & selectable.
	m.key('g')
	drainCmd(m, m.key('g'))
	if m.streamFollow {
		t.Fatal("scrolling to top must pause auto-tail")
	}
	if m.streamSelected != "m01" {
		t.Fatalf("expected top message m01 selected after gg, got %q", m.streamSelected)
	}

	// Jump to next message with J -> selects m02.
	drainCmd(m, m.key('J'))
	if m.streamSelected != "m02" {
		t.Fatalf("expected J to advance selection to m02, got %q", m.streamSelected)
	}
	savedScroll := m.scroll

	// Press Enter on m02 -> opens its exact full Markdown document in previewPanel.
	previewCmd := m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewDoc.Ref != "r-02" {
		t.Fatalf("Enter on selected stream message should preview r-02, got panel=%d doc=%+v", m.panel, m.previewDoc)
	}
	if previewCmd != nil {
		m.send(previewCmd())
	}
	if !strings.Contains(ansi.Strip(m.View()), "Turn 02 Full Report") {
		t.Fatalf("preview missing full document body:\n%s", ansi.Strip(m.View()))
	}

	// Press q -> returns to chatPanel at exact saved scroll & selection.
	m.key('q')
	if m.panel != chatPanel || m.streamSelected != "m02" || m.streamFollow || m.scroll != savedScroll {
		t.Fatalf("q from preview did not restore chatPanel state: panel=%d selected=%q follow=%v scroll=%d want=%d",
			m.panel, m.streamSelected, m.streamFollow, m.scroll, savedScroll)
	}

	// Search in stream with / -> filters matching historical messages.
	m.key('/')
	for _, r := range "turn 07" {
		m.key(r)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	filtered := ansi.Strip(m.View())
	if !strings.Contains(filtered, "Turn 07") || strings.Contains(filtered, "Turn 01") {
		t.Fatalf("in-stream search did not filter to Turn 07:\n%s", filtered)
	}

	// Toggle Compact mode with f.
	m.key('f')
	if !m.streamCompact {
		t.Fatal("f should toggle streamCompact on")
	}

	// Jump back to live tail with G.
	m.key('G')
	if !m.streamFollow {
		t.Fatal("G must re-enable live-tail follow mode")
	}
}

func TestStreamEnterOnInlineMessageWithoutDocRefOpensPreview(t *testing.T) {
	client := &chatClient{}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 90, Height: 24})
	snap := board.Snapshot{
		Team: board.Summary{ID: "g1", TeamTitle: "Inline Chat", Version: 1, Total: 1, Done: 1},
		Chat: []board.ChatMessage{
			{
				ID: "m-inline", Seq: 1, Time: 1700000001, Kind: "message",
				Sender: "root", SenderName: "Codex", Recipient: "w1", RecipientName: "agy",
				Summary: "Full inline question body without a backing file.",
			},
		},
	}
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel {
		t.Fatalf("Enter on inline message should open previewPanel, got %d", m.panel)
	}
	if !strings.Contains(ansi.Strip(m.View()), "Full inline question body without a backing file.") {
		t.Fatalf("inline preview missing body:\n%s", ansi.Strip(m.View()))
	}
	m.key('q')
	if m.panel != chatPanel {
		t.Fatalf("q should return to chatPanel, got %d", m.panel)
	}
}

func TestPickerEnterOpensUnifiedIMStream(t *testing.T) {
	client := &chatClient{}
	m := newModel(t.Context(), client, "", false)
	t.Cleanup(m.cancel)
	m.send(listMsg{generation: m.generation, version: 1, teams: []board.Summary{{ID: "g1", TeamTitle: "My Team", Running: 1}}})
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.team != "g1" || m.panel != chatPanel {
		t.Fatalf("Enter in team picker should open team g1 on chatPanel, got team=%q panel=%d", m.team, m.panel)
	}
}

func TestStreamSearchNextMatchReturnsLoadCmdAndPreservesSelection(t *testing.T) {
	docs := map[string]string{}
	var chat []board.ChatMessage
	var docList []board.Document
	for i := 1; i <= 55; i++ {
		ref := fmt.Sprintf("r-%02d", i)
		docs[ref] = fmt.Sprintf("# Turn %02d Full\n\nBody %02d", i, i)
		docList = append(docList, board.Document{Ref: ref, Name: ref + ".md", Kind: "result", Title: fmt.Sprintf("Turn %02d", i), Path: "/tmp/" + ref + ".md"})
		summary := fmt.Sprintf("Summary for turn %02d", i)
		if i == 3 || i == 54 {
			summary = fmt.Sprintf("needle match at turn %02d", i)
		}
		chat = append(chat, board.ChatMessage{
			ID: fmt.Sprintf("m%02d", i), Seq: int64(i), Time: int64(1700000000 + i*10),
			Kind: "result", Sender: "w1", SenderName: "arch", SenderProvider: "agy",
			Recipient: "root", RecipientName: "Codex",
			Title: fmt.Sprintf("Turn %02d", i), Summary: summary, DocRef: ref,
		})
	}
	snap := board.Snapshot{
		Team:      board.Summary{ID: "g1", TeamTitle: "Search Load", Version: 1, Total: 55, Done: 55},
		Documents: docList,
		Chat:      chat,
	}
	client := &chatClient{snap: snap, bodies: docs}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 22})
	drainCmd(m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}))

	// Search for "needle" -> selects first match m03 at top and returns load command.
	m.key('/')
	var searchCmd tea.Cmd
	for _, r := range "needle" {
		if c := m.key(r); c != nil {
			searchCmd = c
		}
	}
	drainCmd(m, searchCmd)
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.streamSelected != "m03" {
		t.Fatalf("search should select first matching message m03, got %q", m.streamSelected)
	}

	// Press N from first match m03 -> must wrap around to last match m54!
	drainCmd(m, m.key('N'))
	if m.streamSelected != "m54" {
		t.Fatalf("N from first match should wrap to m54, got %q", m.streamSelected)
	}
	// Press n from last match m54 -> must wrap around back to m03!
	drainCmd(m, m.key('n'))
	if m.streamSelected != "m03" {
		t.Fatalf("n from last match should wrap to m03, got %q", m.streamSelected)
	}
	// Press n -> jumps to m54 and returns load command so chatPending drains to 0!
	drainCmd(m, m.key('n'))
	if m.streamSelected != "m54" {
		t.Fatalf("n should select second match m54, got %q", m.streamSelected)
	}
	if len(m.chatPending) != 0 {
		t.Fatalf("chatPending leaked after n jump: %+v", m.chatPending)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewDoc.Ref != "r-54" {
		t.Fatalf("Enter after n should preview r-54, got panel=%d doc=%+v", m.panel, m.previewDoc)
	}
}

func TestStreamCountedKJumpAcross48DocCacheBoundaryPreservesAnchorAndSelection(t *testing.T) {
	chat := make([]board.ChatMessage, 0, 55)
	docs := make(map[string]string, 55)
	docList := make([]board.Document, 0, 55)
	for i := 1; i <= 55; i++ {
		ref := fmt.Sprintf("r-%02d", i)
		id := fmt.Sprintf("m%02d", i)
		docs[ref] = fmt.Sprintf("Full body for %02d\nSecond line %02d", i, i)
		docList = append(docList, board.Document{Ref: ref, Kind: "result", Path: "/tmp/" + ref + ".md", Title: "Res " + id})
		chat = append(chat, board.ChatMessage{
			ID: id, Seq: int64(i), Kind: "result", Sender: "w1", SenderName: "worker",
			Title: "Task " + id, Summary: "Summary " + id, DocRef: ref,
		})
	}
	snap := board.Snapshot{
		Team:      board.Summary{ID: "g1", TeamTitle: "Cache Boundary Jump", Version: 1, Total: 55, Done: 55},
		Documents: docList,
		Chat:      chat,
	}
	client := &chatClient{snap: snap, bodies: docs}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 22})
	drainCmd(m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}))
	if m.streamSelected != "m55" {
		t.Fatalf("expected initial selection m55, got %q", m.streamSelected)
	}

	// Press 48K to jump across the 48-doc cache boundary from m55 to m07.
	m.key('4')
	m.key('8')
	jumpCmd := m.key('K')

	// Even BEFORE async chatDocMsg replies arrive, m07 must be the visible top anchor!
	if got := m.currentStreamAnchor(); got.id != "m07" {
		t.Fatalf("before replies: currentStreamAnchor() = %+v, want m07 (scroll=%d)", got, m.scroll)
	}
	viewBefore := ansi.Strip(m.View())
	if !strings.Contains(viewBefore, "Summary m07") {
		t.Fatalf("before replies: m07 must be visible in viewport:\n%s", viewBefore)
	}

	// Drain all preview load waves: m07 must stay selected, render its full body, and Enter must open r-07!
	drainAllChatWaves(t, m, jumpCmd, 20)
	if m.streamSelected != "m07" {
		t.Fatalf("after draining loads: streamSelected = %q, want m07", m.streamSelected)
	}
	viewAfter := ansi.Strip(m.View())
	if !strings.Contains(viewAfter, "Full body for 07") {
		t.Fatalf("after draining loads: m07 full body must be visible in viewport:\n%s", viewAfter)
	}
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewDoc.Ref != "r-07" {
		t.Fatalf("Enter after 48K opened panel=%d doc=%+v, want preview r-07", m.panel, m.previewDoc)
	}
}

func TestStreamRetryNoticeAtSplitThresholdPreservesGeometryAnchorAndSelection(t *testing.T) {
	chat := make([]board.ChatMessage, 0, 15)
	docs := make(map[string]string, 15)
	docList := make([]board.Document, 0, 15)
	line90 := strings.Repeat("x", 90)
	for i := 1; i <= 15; i++ {
		ref := fmt.Sprintf("r-%02d", i)
		id := fmt.Sprintf("m%02d", i)
		docs[ref] = fmt.Sprintf("b%02d-%s", i, line90[4:])
		docList = append(docList, board.Document{Ref: ref, Kind: "result", Path: "/tmp/" + ref + ".md", Title: "Res " + id})
		chat = append(chat, board.ChatMessage{
			ID: id, Seq: int64(i), Kind: "result", Sender: "w1", SenderName: "worker",
			Title: "Task " + id, Summary: "Summary " + id, DocRef: ref,
		})
	}
	snap := board.Snapshot{
		Team:      board.Summary{ID: "g1", TeamTitle: "Split Threshold", Version: 1, Total: 15, Done: 15},
		Documents: docList,
		Chat:      chat,
	}
	client := &chatClient{
		snap:   snap,
		bodies: docs,
		errs:   map[string]error{"r-15": errors.New("temporary preview failure")},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 104, Height: 14})
	drainAllChatWaves(t, m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}), 20)
	if m.streamSelected != "m15" {
		t.Fatalf("expected initial selection m15, got %q", m.streamSelected)
	}

	// Jump 8K from m15 -> m07.
	m.key('8')
	drainAllChatWaves(t, m, m.key('K'), 20)
	if m.streamSelected != "m07" {
		t.Fatalf("after 8K expected m07 selected, got %q", m.streamSelected)
	}
	widthBefore := m.streamViewportWidth()

	// Clear transient preview error on server, then press R at exact 104x14 split threshold!
	delete(client.errs, "r-15")
	retryCmd := m.key('R')
	if m.streamViewportWidth() != widthBefore {
		t.Fatalf("pressing R notice changed streamViewportWidth from %d to %d", widthBefore, m.streamViewportWidth())
	}
	if m.streamSelected != "m07" || m.currentStreamAnchor().id != "m07" {
		t.Fatalf("before retry replies: selected=%q anchor=%+v, want m07", m.streamSelected, m.currentStreamAnchor())
	}

	drainAllChatWaves(t, m, retryCmd, 20)
	if m.streamSelected != "m07" || m.currentStreamAnchor().id != "m07" {
		t.Fatalf("after retry replies: selected=%q anchor=%+v, want m07", m.streamSelected, m.currentStreamAnchor())
	}

	// Pressing Enter clears m.notice and must open r-07 (NOT r-09!).
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewDoc.Ref != "r-07" {
		t.Fatalf("Enter after R at 104x14 opened panel=%d doc=%+v, want preview r-07", m.panel, m.previewDoc)
	}
}

func TestStreamEnterPreservesHighlightedStatusWhenClearingNoticeInLiveFollow(t *testing.T) {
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
		Team: board.Summary{ID: "g1", Title: "Notice Clear Enter", Version: 1, Total: 6, Running: 6},
		Chat: chat,
	}
	client := &chatClient{snap: snap}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 27})
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	// Press R with no failed previews -> shows 1-line notice reducing body to 18 lines,
	// so only the 6 trailing status cards fit and status:t6 is highlighted.
	m.key('R')
	if m.notice == "" {
		t.Fatal("expected notice from R with no failed previews")
	}
	if m.streamSelected != "status:t6" {
		t.Fatalf("expected status:t6 highlighted while notice reduces body, got %q", m.streamSelected)
	}

	// Press Enter -> clears notice AND must open highlighted status:t6 (NOT off-screen res-1!).
	m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewBody != "Working status 6" {
		t.Fatalf("Enter clearing notice opened %q, want Working status 6", m.previewBody)
	}
}

func TestStreamWrapSearchToTrailingStatusAcrossCacheBoundaryKeepsStatusSelected(t *testing.T) {
	for _, order := range []string{"stay_in_chat", "drain_while_in_preview", "drain_while_in_details"} {
		t.Run(order, func(t *testing.T) {
			chat := make([]board.ChatMessage, 0, 53)
			docs := make(map[string]string, 52)
			docList := make([]board.Document, 0, 52)
			for i := 3; i <= 54; i++ {
				ref := fmt.Sprintf("r-%02d", i)
				id := fmt.Sprintf("m%02d", i)
				docs[ref] = fmt.Sprintf("Expanded body for %02d\nLine 2 for %02d\nLine 3 for %02d", i, i, i)
				docList = append(docList, board.Document{Ref: ref, Kind: "result", Path: "/tmp/" + ref + ".md", Title: "Res " + id})
				chat = append(chat, board.ChatMessage{
					ID: id, Seq: int64(i), Kind: "result", Sender: "w1", SenderName: "arch",
					Title: "Task " + id, Summary: "Summary " + id, DocRef: ref,
				})
			}
			// Trailing running status card m55 with no DocRef, also from arch.
			chat = append(chat, board.ChatMessage{
				ID: "m55", Kind: "status", Sender: "w1", SenderName: "arch",
				State: "running", Title: "Active m55", Summary: "Working on m55",
			})
			snap := board.Snapshot{
				Team:      board.Summary{ID: "g1", TeamTitle: "Mixed Wrap", Version: 1, Total: 53, Done: 52, Running: 1},
				Documents: docList,
				Chat:      chat,
			}
			client := &chatClient{snap: snap, bodies: docs}
			m := newModel(t.Context(), client, "g1", false)
			t.Cleanup(m.cancel)
			m.send(tea.WindowSizeMsg{Width: 100, Height: 22})
			drainAllChatWaves(t, m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}), 20)

			// Search "a" (matches all 53 cards from arch), drain loads, confirm m03 is selected.
			m.key('/')
			drainAllChatWaves(t, m, m.key('a'), 20)
			m.send(tea.KeyMsg{Type: tea.KeyEnter})
			if m.streamSelected != "m03" {
				t.Fatalf("expected m03 selected after searching 'a', got %q", m.streamSelected)
			}

			// Press N to wrap across the 48-doc cache boundary to trailing status m55.
			nCmd := m.key('N')
			switch order {
			case "stay_in_chat":
				drainAllChatWaves(t, m, nCmd, 20)
			case "drain_while_in_preview":
				m.send(tea.KeyMsg{Type: tea.KeyEnter})
				if m.panel != previewPanel {
					t.Fatalf("expected previewPanel, got %v", m.panel)
				}
				drainAllChatWaves(t, m, nCmd, 20)
				drainAllChatWaves(t, m, m.key('q'), 20)
			case "drain_while_in_details":
				m.key('d')
				if m.panel != detailsPanel {
					t.Fatalf("expected detailsPanel, got %v", m.panel)
				}
				drainAllChatWaves(t, m, nCmd, 20)
				drainAllChatWaves(t, m, m.key('q'), 20)
			}

			if m.panel != chatPanel {
				t.Fatalf("%s: expected chatPanel, got %v", order, m.panel)
			}
			if len(m.chatPending) != 0 {
				t.Fatalf("%s: expected no pending loads, got %+v", order, m.chatPending)
			}
			if m.streamFollow {
				t.Fatalf("%s: explicit N wrap to trailing status must NOT re-enable streamFollow", order)
			}
			if m.streamSelected != "m55" {
				t.Fatalf("%s: after draining loads: streamSelected = %q, want m55", order, m.streamSelected)
			}
			view := ansi.Strip(m.View())
			if !strings.Contains(view, "Working on m55") {
				t.Fatalf("%s: m55 must remain visible after loading nearby results:\n%s", order, view)
			}
			m.send(tea.KeyMsg{Type: tea.KeyEnter})
			if m.panel != previewPanel || m.previewBody != "Working on m55" {
				t.Fatalf("%s: Enter opened panel=%d doc=%+v body=%q, want Working on m55", order, m.panel, m.previewDoc, m.previewBody)
			}
		})
	}
}

func TestStreamHeadingAndFooterExposeOmittedStatusOverflowCount(t *testing.T) {
	chat := []board.ChatMessage{
		{ID: "m1", Seq: 1, Kind: "message", Sender: "root", SenderName: "Main", Summary: "Hello"},
	}
	for i := 1; i <= 64; i++ {
		chat = append(chat, board.ChatMessage{
			ID:      fmt.Sprintf("status:t%02d", i),
			Kind:    "status",
			State:   "waiting",
			Title:   fmt.Sprintf("Queued %02d", i),
			Summary: "Queued",
		})
	}
	snap := board.Snapshot{
		Team:            board.Summary{ID: "g1", Title: "Status Overflow", Version: 1, Total: 128, Waiting: 128},
		Chat:            chat,
		ChatTotal:       1,
		ChatStatusTotal: 128,
	}
	client := &chatClient{snap: snap}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 120, Height: 22})
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})

	view := ansi.Strip(m.View())
	if !strings.Contains(view, "+64/128 active") {
		t.Fatalf("heading must expose omitted status count (+64/128 active):\n%s", view)
	}
	if !strings.Contains(view, "64 more active/queued") {
		t.Fatalf("tail must expose omitted status overflow hint:\n%s", view)
	}
}

func TestStreamTabRoundTripRestoresSelectedMessageAndTruncatedInlinePreview(t *testing.T) {
	snap := streamFixtureSnapshot()
	snap.Chat[2].Truncated = true
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-assign-1": "Assign 1",
			"r-res-1":    "Result 1",
			"r-res-2":    "Result 2",
			"m3":         "Full 64KiB untruncated inline message with END_SENTINEL",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 18})
	drainCmd(m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}))

	// Scroll to top and select m3.
	m.key('g')
	m.key('g')
	m.key('J')
	m.key('J')
	if m.streamSelected != "m3" {
		t.Fatalf("expected m3 selected, got %q", m.streamSelected)
	}

	// Tab -> Tasks -> Workers -> Chat must keep m3 selected and visible in viewport.
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	m.send(tea.KeyMsg{Type: tea.KeyTab})
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyTab}))
	if m.panel != chatPanel || m.streamSelected != "m3" {
		t.Fatalf("Tab round-trip lost selection: panel=%d selected=%q", m.panel, m.streamSelected)
	}

	// Enter on truncated inline message m3 fetches full untruncated body via chat_message Preview!
	previewCmd := m.send(tea.KeyMsg{Type: tea.KeyEnter})
	if m.panel != previewPanel || m.previewDoc.Kind != "chat_message" || m.previewDoc.Ref != "m3" {
		t.Fatalf("Enter on truncated inline message should request chat_message preview, got %+v", m.previewDoc)
	}
	if previewCmd != nil {
		m.send(previewCmd())
	}
	if !strings.Contains(ansi.Strip(m.View()), "END_SENTINEL") {
		t.Fatalf("truncated inline message preview missing full body:\n%s", ansi.Strip(m.View()))
	}
}

func TestStreamMessageDividersAndKeyboardMouseCollapse(t *testing.T) {
	snap := streamFixtureSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-assign-1": "Assign 1 detailed body\nSecond line of assign",
			"r-res-1":    "Result 1 detailed body\nSecond line of result 1",
			"r-res-2":    "Result 2 detailed body\nSecond line of result 2",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	// Wide split view (120x28) so sidebar + divider + chat stream are all rendered.
	m.send(tea.WindowSizeMsg{Width: 120, Height: 28})
	drainCmd(m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}))

	// 1. Consecutive messages must be separated by a horizontal divider line.
	lines := m.streamLines(m.streamViewportWidth())
	dividerCount := 0
	for _, line := range lines {
		plain := strings.TrimSpace(ansi.Strip(line.text))
		if line.anchor == "" && strings.HasPrefix(plain, "────────────") {
			dividerCount++
		}
	}
	if dividerCount < len(snap.Chat)-1 {
		t.Fatalf("expected at least %d horizontal dividers between %d messages, got %d",
			len(snap.Chat)-1, len(snap.Chat), dividerCount)
	}

	// 2. Select m1 and collapse with keyboard Space; body must hide and show (collapsed) + ▸ chevron.
	m.key('g')
	m.key('g')
	if m.streamSelected != "m1" {
		t.Fatalf("expected m1 selected at top, got %q", m.streamSelected)
	}
	m.send(tea.KeyMsg{Type: tea.KeySpace})
	viewAfterSpace := ansi.Strip(m.View())
	if strings.Contains(viewAfterSpace, "Assign 1 detailed body") {
		t.Fatalf("collapsing m1 with Space must hide its body:\n%s", viewAfterSpace)
	}
	if !strings.Contains(viewAfterSpace, "collapsed") || !strings.Contains(viewAfterSpace, "▸") {
		t.Fatalf("collapsed m1 must show collapsed hint and ▸ chevron:\n%s", viewAfterSpace)
	}

	// Expand m1 back with 'z' key.
	drainCmd(m, m.key('z'))
	viewAfterZ := ansi.Strip(m.View())
	if !strings.Contains(viewAfterZ, "Assign 1 detailed body") {
		t.Fatalf("pressing z must expand m1 body back:\n%s", viewAfterZ)
	}

	// 3. Mouse left-click on m2 header in the right-hand chat pane collapses m2,
	// while clicking the left sidebar or divider must NOT toggle any message.
	rendered := strings.Split(ansi.Strip(m.View()), "\n")
	m2Y := -1
	divY := -1
	for y, row := range rendered {
		if m2Y < 0 && strings.Contains(row, "Result 1 detailed body") {
			m2Y = y
		}
		if divY < 0 && strings.Contains(row, " │ ────────────") {
			divY = y
		}
	}
	if m2Y < 0 || divY < 0 {
		t.Fatalf("failed to locate m2 body (y=%d) or divider (y=%d) in split view:\n%s", m2Y, divY, strings.Join(rendered, "\n"))
	}
	// Clicking left sidebar at X=5 on m2Y must NOT collapse m2.
	m.send(tea.MouseMsg{X: 5, Y: m2Y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.streamSelected == "m2" || !strings.Contains(ansi.Strip(m.View()), "Result 1 detailed body") {
		t.Fatalf("clicking left sidebar must not toggle chat message m2")
	}
	// Clicking divider row in chat pane must NOT collapse anything.
	m.send(tea.MouseMsg{X: 40, Y: divY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(ansi.Strip(m.View()), "Result 1 detailed body") {
		t.Fatalf("clicking divider line must not collapse m2")
	}
	// Clicking m2 inside the right chat pane selects and collapses m2!
	m.send(tea.MouseMsg{X: 40, Y: m2Y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.streamSelected != "m2" {
		t.Fatalf("mouse click on m2 must select m2, got %q", m.streamSelected)
	}
	if strings.Contains(ansi.Strip(m.View()), "Result 1 detailed body") {
		t.Fatalf("mouse click on m2 must collapse m2 body:\n%s", ansi.Strip(m.View()))
	}
	// Clicking the collapsed m2 header row again expands m2 back!
	rendered2 := strings.Split(ansi.Strip(m.View()), "\n")
	m2HeaderY := -1
	for y, row := range rendered2 {
		if strings.Contains(row, "collapsed") && strings.Contains(row, "arch") {
			m2HeaderY = y
			break
		}
	}
	if m2HeaderY < 0 {
		t.Fatalf("failed to find collapsed m2 header:\n%s", strings.Join(rendered2, "\n"))
	}
	drainCmd(m, m.send(tea.MouseMsg{X: 40, Y: m2HeaderY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}))
	if !strings.Contains(ansi.Strip(m.View()), "Result 1 detailed body") {
		t.Fatalf("second mouse click on collapsed m2 must expand m2 back:\n%s", ansi.Strip(m.View()))
	}
}

func TestDiscussionChatroomDividersAndKeyboardMouseCollapse(t *testing.T) {
	snap := discussionSnapshot()
	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "## Topic\nShould we use SQLite WAL?",
			"f-guide-2": "## Guidance\nFocus on durability.",
			"r-turn-1":  "Arch Round 1 full argument\nExtra arch line",
			"r-turn-2":  "Backend Round 1 full argument\nExtra backend line",
			"r-turn-3":  "Arch Round 2 full argument\nExtra arch r2 line",
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.send(tea.WindowSizeMsg{Width: 100, Height: 28})
	m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap})
	m.key('c')
	drainCmd(m, m.send(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != discussionChatPanel {
		t.Fatalf("expected discussionChatPanel, got %d", m.panel)
	}

	// 1. Consecutive turns in Round 1 must be separated by a horizontal divider line.
	lines := m.chatLines()
	hasTurnDivider := false
	for _, line := range lines {
		plain := strings.TrimSpace(ansi.Strip(line.text))
		if line.anchor == "" && strings.HasPrefix(plain, "────────────") {
			hasTurnDivider = true
			break
		}
	}
	if !hasTurnDivider {
		t.Fatalf("expected horizontal divider between consecutive turns in discussion chatroom")
	}

	// 2. Jump to turn card with J and collapse with Space, then expand with z.
	m.key('g')
	m.key('g')
	m.key('J') // topic -> first turn (or first collapsible card)
	// Ensure we land on a turn card (jump until arch or backend body is targeted).
	for i := 0; i < 4 && !strings.HasPrefix(m.chatSelected, "turn:"); i++ {
		m.key('J')
	}
	if !strings.HasPrefix(m.chatSelected, "turn:") {
		t.Fatalf("expected J in discussionChatPanel to select a turn card, got %q", m.chatSelected)
	}
	m.send(tea.KeyMsg{Type: tea.KeySpace})
	viewCollapsed := ansi.Strip(m.View())
	if !strings.Contains(viewCollapsed, "collapsed") {
		t.Fatalf("Space in discussionChatPanel must collapse selected turn:\n%s", viewCollapsed)
	}
	drainCmd(m, m.key('z'))
	viewExpanded := ansi.Strip(m.View())
	if strings.Contains(viewExpanded, "collapsed") {
		t.Fatalf("z in discussionChatPanel must expand selected turn:\n%s", viewExpanded)
	}

	// 3. Mouse left-click on Backend turn collapses it; clicking again expands it.
	rendered := strings.Split(ansi.Strip(m.View()), "\n")
	backY := -1
	for y, row := range rendered {
		if strings.Contains(row, "Backend Round 1 full argument") {
			backY = y
			break
		}
	}
	if backY < 0 {
		t.Fatalf("failed to find Backend turn body in chatroom view:\n%s", strings.Join(rendered, "\n"))
	}
	m.send(tea.MouseMsg{X: 10, Y: backY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if strings.Contains(ansi.Strip(m.View()), "Backend Round 1 full argument") {
		t.Fatalf("mouse click on Backend turn must collapse its body:\n%s", ansi.Strip(m.View()))
	}
	rendered2 := strings.Split(ansi.Strip(m.View()), "\n")
	backCollapsedY := -1
	for y, row := range rendered2 {
		if strings.Contains(row, "collapsed") && strings.Contains(row, "backend") {
			backCollapsedY = y
			break
		}
	}
	if backCollapsedY < 0 {
		t.Fatalf("failed to find collapsed backend header:\n%s", strings.Join(rendered2, "\n"))
	}
	drainCmd(m, m.send(tea.MouseMsg{X: 10, Y: backCollapsedY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}))
	if !strings.Contains(ansi.Strip(m.View()), "Backend Round 1 full argument") {
		t.Fatalf("second mouse click on collapsed backend turn must expand it:\n%s", ansi.Strip(m.View()))
	}
}
