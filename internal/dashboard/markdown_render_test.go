package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func stripLines(lines []string) string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = ansi.Strip(line)
	}
	return strings.Join(out, "\n")
}

func assertWidthAndSafety(t *testing.T, label string, lines []string, width int) {
	t.Helper()
	for i, line := range lines {
		if w := ansi.StringWidth(line); w > width {
			t.Errorf("%s line %d exceeds width %d (got %d): %q", label, i, width, w, ansi.Strip(line))
		}
		stripped := ansi.Strip(line)
		for _, r := range stripped {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
				t.Errorf("%s line %d leaked unsafe rune %U in %q", label, i, r, stripped)
			}
		}
	}
}

func TestRenderMarkdownBlocksAndInline(t *testing.T) {
	src := strings.Join([]string{
		"# Architecture Proposal",
		"",
		"## Decision",
		"Use **SQLite WAL** with *snapshot reads*, `busy_timeout`, ~~legacy locks~~, and [design doc](https://example.com/spec).",
		"Keep snake_case identifiers like `max_retry_count` and raw_token_id intact.",
		"",
		"- [x] WAL journal mode",
		"- [ ] Vacuum scheduler",
		"  - nested child item",
		"1. First ordered step",
		"2. Second ordered step",
		"",
		"> Important note about durability",
		"> > Nested quote detail",
		"",
		"---",
		"",
		"```go",
		"func main() { fmt.Println(\"hello\") }",
		"```",
	}, "\n")

	lines, truncated := renderMarkdownLines(src, 80, 0)
	if truncated {
		t.Fatalf("expected truncated=false when maxLines=0")
	}
	assertWidthAndSafety(t, "markdown blocks", lines, 80)

	plain := stripLines(lines)
	for _, want := range []string{
		"# Architecture Proposal",
		"## Decision",
		"SQLite WAL",
		"snapshot reads",
		"busy_timeout",
		"legacy locks",
		"design doc",
		"https://example.com/spec",
		"max_retry_count",
		"raw_token_id",
		"☑ WAL journal mode",
		"☐ Vacuum scheduler",
		"nested child item",
		"1. First ordered step",
		"2. Second ordered step",
		"Important note about durability",
		"Nested quote detail",
		"go",
		`func main() { fmt.Println("hello") }`,
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered markdown missing %q:\n%s", want, plain)
		}
	}
	// Raw markdown emphasis/strike markers should be stripped when rendered.
	for _, unwanted := range []string{"**SQLite WAL**", "~~legacy locks~~", "[design doc]("} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("rendered markdown still contains raw syntax %q:\n%s", unwanted, plain)
		}
	}
}

func TestRenderMarkdownTableAlignmentAndNarrowWrap(t *testing.T) {
	src := strings.Join([]string{
		"| Engine | Latency | Durable |",
		"| :--- | :---: | ---: |",
		"| SQLite WAL | 2.4ms | Yes |",
		"| In-Memory Store | 0.1ms | No |",
	}, "\n")

	for _, width := range []int{80, 38, 24} {
		lines, truncated := renderMarkdownLines(src, width, 0)
		if truncated {
			t.Fatalf("width=%d: unexpected truncation", width)
		}
		assertWidthAndSafety(t, fmt.Sprintf("table-w%d", width), lines, width)
		plain := stripLines(lines)
		wants := []string{"┌", "┐", "└", "┘", "2.4ms", "Yes"}
		if width >= 38 {
			wants = append(wants, "Engine", "SQLite")
		}
		for _, want := range wants {
			if !strings.Contains(plain, want) {
				t.Errorf("width=%d: table output missing %q:\n%s", width, want, plain)
			}
		}
	}
}

func TestRenderMermaidFlowchartTDAndLRAndCycleAndSubgraph(t *testing.T) {
	td := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		"  subgraph Pipeline [Ingest Pipeline]",
		"    A[Client Request] -->|validate| B{Auth OK?}",
		"    B -->|yes| C[(Primary DB)]",
		"    B -.->|no| D((Reject 401))",
		"  end",
		"  C ==> E([Done])",
		"  C --> A",
		"```",
	}, "\n")

	lines, _ := renderMarkdownLines(td, 80, 0)
	assertWidthAndSafety(t, "flowchart-td", lines, 80)
	plain := stripLines(lines)
	for _, want := range []string{
		"mermaid",
		"Ingest Pipeline",
		"Client Request",
		"Auth OK?",
		"Primary DB",
		"Reject 401",
		"Done",
		"validate",
		"yes",
		"no",
		"┌",
		"▼",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("flowchart TD missing %q:\n%s", want, plain)
		}
	}

	lr := strings.Join([]string{
		"```mermaid",
		"flowchart LR",
		"  A[API] --> B[Queue] --> C[Worker]",
		"```",
	}, "\n")
	wideLines, _ := renderMarkdownLines(lr, 80, 0)
	assertWidthAndSafety(t, "flowchart-lr-wide", wideLines, 80)
	widePlain := stripLines(wideLines)
	if !strings.Contains(widePlain, "API") || !strings.Contains(widePlain, "Queue") || !strings.Contains(widePlain, "Worker") {
		t.Fatalf("flowchart LR missing nodes:\n%s", widePlain)
	}
	if !strings.Contains(widePlain, "▶") {
		t.Fatalf("wide flowchart LR should draw horizontal arrow:\n%s", widePlain)
	}
	// Narrow width automatically adapts LR diagram so it never overflows.
	narrowLines, _ := renderMarkdownLines(lr, 24, 0)
	assertWidthAndSafety(t, "flowchart-lr-narrow", narrowLines, 24)
	narrowPlain := stripLines(narrowLines)
	for _, want := range []string{"API", "Queue", "Worker"} {
		if !strings.Contains(narrowPlain, want) {
			t.Errorf("narrow flowchart LR lost node %q:\n%s", want, narrowPlain)
		}
	}
}

func TestRenderMermaidSequenceDiagramWideAndNarrow(t *testing.T) {
	src := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  participant C as Client",
		"  participant S as Server",
		"  participant DB as Database",
		"  C->>S: POST /discuss",
		"  S->>S: Validate schema",
		"  alt Valid",
		"    S->>DB: INSERT turn",
		"    DB-->>S: OK",
		"    S-->>C: 201 Created",
		"  else Invalid",
		"    S-->>C: 400 Bad Request",
		"  end",
		"  Note over C,S: Session stays open",
		"```",
	}, "\n")

	for _, width := range []int{96, 36} {
		lines, _ := renderMarkdownLines(src, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("sequence-w%d", width), lines, width)
		plain := stripLines(lines)
		wants := []string{
			"Client",
			"Server",
			"Database",
			"POST /discuss",
			"Validate",
			"schema",
			"INSERT",
			"turn",
			"201 Created",
			"400 Bad",
			"Request",
			"Session",
			"stays open",
			"alt",
			"else",
		}
		if width >= 80 {
			wants = append(wants, "Validate schema", "INSERT turn", "400 Bad Request", "Session stays open", "▶", "◀", "│")
		}
		for _, want := range wants {
			if !strings.Contains(plain, want) {
				t.Errorf("width=%d: sequence diagram missing %q:\n%s", width, want, plain)
			}
		}
	}
}

func TestRenderMermaidStateClassERAndFallback(t *testing.T) {
	stateSrc := "```mermaid\nstateDiagram-v2\n  [*] --> Running\n  Running --> Concluded : consensus\n  Concluded --> [*]\n```"
	stateLines, _ := renderMarkdownLines(stateSrc, 72, 0)
	assertWidthAndSafety(t, "stateDiagram", stateLines, 72)
	statePlain := stripLines(stateLines)
	for _, want := range []string{"Running", "Concluded", "consensus"} {
		if !strings.Contains(statePlain, want) {
			t.Errorf("stateDiagram missing %q:\n%s", want, statePlain)
		}
	}

	classSrc := strings.Join([]string{
		"```mermaid",
		"classDiagram",
		"  class Team {",
		"    +string ID",
		"    +StartDiscussion()",
		"  }",
		"  class Worker {",
		"    +string Role",
		"  }",
		"  Team *-- Worker : owns",
		"```",
	}, "\n")
	classLines, _ := renderMarkdownLines(classSrc, 72, 0)
	assertWidthAndSafety(t, "classDiagram", classLines, 72)
	classPlain := stripLines(classLines)
	for _, want := range []string{"Team", "Worker", "+string ID", "owns"} {
		if !strings.Contains(classPlain, want) {
			t.Errorf("classDiagram missing %q:\n%s", want, classPlain)
		}
	}

	erSrc := strings.Join([]string{
		"```mermaid",
		"erDiagram",
		"  TEAM ||--o{ WORKER : spawns",
		"  TEAM {",
		"    string id PK",
		"  }",
		"```",
	}, "\n")
	erLines, _ := renderMarkdownLines(erSrc, 72, 0)
	assertWidthAndSafety(t, "erDiagram", erLines, 72)
	erPlain := stripLines(erLines)
	for _, want := range []string{"TEAM", "WORKER", "spawns"} {
		if !strings.Contains(erPlain, want) {
			t.Errorf("erDiagram missing %q:\n%s", want, erPlain)
		}
	}

	// Unsupported diagram type falls back gracefully without losing text.
	pieSrc := "```mermaid\npie title Share\n  \"Go\" : 70\n  \"JS\" : 30\n```"
	pieLines, _ := renderMarkdownLines(pieSrc, 72, 0)
	assertWidthAndSafety(t, "mermaid-fallback", pieLines, 72)
	piePlain := stripLines(pieLines)
	if !strings.Contains(piePlain, "mermaid") || !strings.Contains(piePlain, "Go") {
		t.Errorf("unsupported mermaid fallback dropped content:\n%s", piePlain)
	}
}

func TestRenderWideUnicodeInTablesFlowchartAndSequence(t *testing.T) {
	// Use Unicode escapes so source files remain ASCII-clean while testing real
	// double-width glyphs across tables, flowchart boxes, and sequence arrows.
	cjkA := "\u67b6\u6784\u5e08"
	cjkB := "\u540e\u7aef"
	cjkMsg := "\u63d0\u4ea4\u65b9\u6848"
	src := strings.Join([]string{
		"| " + cjkA + " | " + cjkB + " |",
		"| --- | --- |",
		"| " + cjkMsg + " | OK |",
		"",
		"```mermaid",
		"sequenceDiagram",
		"  participant A as " + cjkA,
		"  participant B as " + cjkB,
		"  A->>B: " + cjkMsg,
		"```",
		"",
		"```mermaid",
		"flowchart LR",
		"  A[" + cjkA + "] -->|" + cjkMsg + "| B[" + cjkB + "]",
		"```",
	}, "\n")

	for _, width := range []int{80, 48, 28} {
		lines, _ := renderMarkdownLines(src, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("wide-unicode-w%d", width), lines, width)
		plain := stripLines(lines)
		for _, want := range []string{cjkA, cjkB, cjkMsg} {
			if !strings.Contains(plain, want) {
				t.Errorf("width=%d: wide-char rendering dropped %q:\n%s", width, want, plain)
			}
		}
	}
}

func TestRenderMarkdownInvariantsWidthSafetyAndLineCap(t *testing.T) {
	hostile := strings.Join([]string{
		"# Title \x1b[31mRED\x1b[0m \u202eevil\u2066",
		"",
		"Paragraph with \x1b]8;;https://evil.test\x07click\x1b]8;;\x07 and \x00\x07\x08 control bytes.",
		"",
		"| Col\x1b[2JA | Col\u202eB |",
		"| --- | --- |",
		"| val1\x1b[31m | val2\x07 |",
		"",
		"```mermaid",
		"flowchart TD",
		"  A[Node\x1b[31mOne\u202e] -->|edge\x07label| B[NodeTwo]",
		"```",
		"",
		"```mermaid",
		"sequenceDiagram",
		"  participant A as Alice\x1b[31m",
		"  participant B as Bob\u202e",
		"  A->>B: Hello\x1b[2JWorld",
		"```",
	}, "\n")

	for _, width := range []int{12, 20, 24, 36, 48, 64, 80, 120} {
		lines, _ := renderMarkdownLines(hostile, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("hostile-w%d", width), lines, width)
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, "\x1b]8;") || strings.Contains(joined, "\x1b[2J") {
			t.Fatalf("width=%d: untrusted ANSI sequence leaked into output", width)
		}
	}

	// Bounded line cap and performance on huge input.
	var huge strings.Builder
	for i := 0; i < 20000; i++ {
		huge.WriteString("- item line ")
		huge.WriteString(fmt.Sprintf("%d", i))
		huge.WriteByte('\n')
	}
	start := time.Now()
	capped, truncated := renderMarkdownLines(huge.String(), 80, 200)
	elapsed := time.Since(start)
	if !truncated {
		t.Fatal("expected huge input to set truncated=true")
	}
	if len(capped) > 200 {
		t.Fatalf("expected at most 200 lines, got %d", len(capped))
	}
	if elapsed > 2*time.Second {
		t.Fatalf("rendering huge capped markdown took too long: %v", elapsed)
	}
}

func TestDashboardChatChatroomAndPreviewRenderMarkdownAndMermaid(t *testing.T) {
	mdBody := strings.Join([]string{
		"# Storage Proposal",
		"",
		"Use **WAL mode** with `synchronous=NORMAL`.",
		"",
		"- [x] Crash safe",
		"- [ ] Auto checkpoint",
		"",
		"| Metric | Value |",
		"| --- | ---: |",
		"| Read p99 | 1.2ms |",
		"",
		"```mermaid",
		"flowchart LR",
		"  Client[Client] --> Bus[Bus] --> Store[(SQLite)]",
		"```",
	}, "\n")

	snap := discussionSnapshot()
	snap.Documents = append(snap.Documents, board.Document{
		Ref: "r-md-1", Name: "proposal.md", Kind: "result", Path: "/tmp/proposal.md",
	})
	snap.Discussions[0].Rounds[0].Turns[0].ResultRef = "r-md-1"
	snap.Chat = []board.ChatMessage{
		{
			ID: "m-md-1", Kind: "turn", Time: 1700000100,
			Sender: "w1", SenderName: "arch", SenderProvider: "codex", SenderRole: "architect",
			Recipient: "main", RecipientName: "Main",
			Round: 1, Stance: "propose", Title: "Proposal",
			Summary: "Short summary", DocRef: "r-md-1",
		},
	}
	snap.ChatTotal = 1

	client := &chatClient{
		snap: snap,
		bodies: map[string]string{
			"f-topic-1": "# Debate\n\n## Topic\nCompare storage options.",
			"f-guide-2": "# Guidance\n\n## Guidance\nCheck latency.",
			"r-md-1":    mdBody,
		},
	}
	m := newModel(t.Context(), client, "g1", false)
	t.Cleanup(m.cancel)
	m.width, m.height = 120, 44
	drainCmd(m, m.send(snapshotMsg{team: "g1", generation: m.generation, snapshot: snap}))

	// 1. Default IM chatPanel renders Markdown & Mermaid.
	if got := ansi.Strip(stanceBadge("revise")); got != "[REVISE]" {
		t.Fatalf("expected [REVISE] stance badge, got %q", got)
	}
	if got := ansi.Strip(stanceBadge("synthesis")); got != "[SYNTHESIS]" {
		t.Fatalf("expected [SYNTHESIS] stance badge, got %q", got)
	}
	chatView := ansi.Strip(m.View())
	for _, want := range []string{"Storage Proposal", "WAL mode", "☑ Crash safe", "Read p99", "Client", "Bus", "SQLite"} {
		if !strings.Contains(chatView, want) {
			t.Fatalf("chatPanel missing rendered markdown/mermaid %q:\n%s", want, chatView)
		}
	}
	if strings.Contains(chatView, "**WAL mode**") || strings.Contains(chatView, "```mermaid") {
		t.Fatalf("chatPanel leaked raw markdown/mermaid fences:\n%s", chatView)
	}

	// Folding a message with embedded Mermaid hides the diagram cleanly.
	m.handleKey(tea.KeyMsg{Type: tea.KeySpace})
	foldedView := ansi.Strip(m.View())
	if !strings.Contains(foldedView, "(collapsed)") || strings.Contains(foldedView, "Read p99") {
		t.Fatalf("folding mermaid card should hide body:\n%s", foldedView)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeySpace})

	// 2. Pressing Enter opens previewPanel which also renders Markdown & Mermaid.
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != previewPanel {
		t.Fatalf("expected previewPanel, got %d", m.panel)
	}
	previewView := ansi.Strip(m.View())
	for _, want := range []string{"Storage Proposal", "WAL mode", "☑ Crash safe", "SQLite"} {
		if !strings.Contains(previewView, want) {
			t.Fatalf("previewPanel missing rendered markdown/mermaid %q:\n%s", want, previewView)
		}
	}
	if strings.Contains(previewView, "```mermaid") {
		t.Fatalf("previewPanel leaked raw mermaid fence:\n%s", previewView)
	}

	// 3. Return to chat, open discussionChatPanel -> also renders Markdown & Mermaid.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	drainCmd(m, m.handleKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if m.panel != discussionChatPanel {
		t.Fatalf("expected discussionChatPanel, got %d", m.panel)
	}
	roomView := ansi.Strip(m.View())
	for _, want := range []string{"Storage Proposal", "WAL mode", "☑ Crash safe", "SQLite"} {
		if !strings.Contains(roomView, want) {
			t.Fatalf("discussionChatPanel missing rendered markdown/mermaid %q:\n%s", want, roomView)
		}
	}
	if strings.Contains(roomView, "```mermaid") {
		t.Fatalf("discussionChatPanel leaked raw mermaid fence:\n%s", roomView)
	}
}
