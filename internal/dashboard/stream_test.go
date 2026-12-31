package dashboard

import (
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
