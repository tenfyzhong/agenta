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

func TestMermaidUnicodeCaseExpansionAndContractionSafe(t *testing.T) {
	// U+023A (2 bytes) lowercases to U+2C65 (3 bytes); U+0130 (2 bytes) expands
	// to 3 bytes; U+212A (3 bytes) contracts to 'k' (1 byte). None may panic or
	// corrupt UTF-8 when parsing "as" aliases in sequence or state diagrams.
	seqSrc := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  participant \u023a\u023a as ExpandAlias",
		"  participant \u0130\u212a as ContractAlias",
		"  \u023a\u023a->>\u0130\u212a: ping",
		"```",
		"",
		"```mermaid",
		"stateDiagram-v2",
		"  state \"\u023a\u023a\" as sExpand",
		"  state \"\u0130\u212a\" as sContract",
		"  sExpand --> sContract : go",
		"```",
	}, "\n")

	lines, _ := renderMarkdownLines(seqSrc, 80, 0)
	assertWidthAndSafety(t, "unicode-case-fold", lines, 80)
	plain := stripLines(lines)
	for _, want := range []string{"ExpandAlias", "ContractAlias", "\u023a\u023a", "\u0130\u212a"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q preserved after case-folding safe parse:\n%s", want, plain)
		}
	}
}

func TestMermaidOversizedCartesianDiagramBoundedInAllModes(t *testing.T) {
	// 200 & 200 nodes = 40,000 Cartesian edges if uncapped.
	var lhs, rhs []string
	for i := 0; i < 200; i++ {
		lhs = append(lhs, fmt.Sprintf("L%d", i))
		rhs = append(rhs, fmt.Sprintf("R%d", i))
	}
	hugeFlow := "```mermaid\nflowchart TD\n  " + strings.Join(lhs, " & ") + " --> " + strings.Join(rhs, " & ") + "\n```"

	for _, maxLines := range []int{200, 12, 0} {
		start := time.Now()
		lines, _ := renderMarkdownLines(hugeFlow, 80, maxLines)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("maxLines=%d: oversized Cartesian flowchart took %v", maxLines, elapsed)
		}
		if maxLines > 0 && len(lines) > maxLines {
			t.Fatalf("maxLines=%d: exceeded cap with %d lines", maxLines, len(lines))
		}
		assertWidthAndSafety(t, fmt.Sprintf("cartesian-cap-%d", maxLines), lines, 80)
	}

	// H6: 60,000-byte single node label with 256 self-edges (at edge cap, <64 KiB)
	// must NOT expand 30M+ chars in capped OR unlimited preview mode!
	var selfB strings.Builder
	selfB.WriteString("```mermaid\nflowchart TD\n  A[")
	selfB.WriteString(strings.Repeat("X", 60000))
	selfB.WriteString("]\n")
	for i := 0; i < 256; i++ {
		selfB.WriteString("  A --> A\n")
	}
	selfB.WriteString("```")
	for _, maxLines := range []int{200, 12, 0} {
		start := time.Now()
		lines, _ := renderMarkdownLines(selfB.String(), 80, maxLines)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("maxLines=%d: 60KB label x 256 self-edges took %v", maxLines, elapsed)
		}
		if maxLines > 0 && len(lines) > maxLines {
			t.Fatalf("maxLines=%d: exceeded cap with %d lines", maxLines, len(lines))
		}
		if maxLines == 0 {
			if len(lines) > maxMermaidRenderedLines+4 {
				t.Fatalf("unlimited preview produced unbounded %d lines", len(lines))
			}
			if !strings.Contains(stripLines(lines), "truncated") {
				t.Fatalf("unlimited preview wrapped layout overflow omitted explicit truncation marker")
			}
		}
		assertWidthAndSafety(t, fmt.Sprintf("long-label-self-edges-%d", maxLines), lines, 80)
	}

	// H6: Layout overflow (within parser caps: 2 nodes, 255 edges) that fills
	// exactly at a 512-line fallback boundary must STILL emit explicit truncation notice!
	exactBoundary := "```mermaid\nflowchart TD\nA[abcdefghijklmno]\n" + strings.Repeat("A-->A\n%%\n", 255) + "Z[ENDMARK]\n```"
	ebLines, _ := renderMarkdownLines(exactBoundary, 24, 0)
	if len(ebLines) > maxMermaidRenderedLines+2 {
		t.Fatalf("exact-boundary layout overflow exceeded budget: %d lines", len(ebLines))
	}
	if !strings.Contains(stripLines(ebLines), "truncated") {
		t.Fatalf("exact-boundary layout overflow silently dropped Z[ENDMARK] without truncation notice")
	}
	assertWidthAndSafety(t, "exact-boundary-layout-overflow", ebLines, 24)

	// Compact sequence diagram with 30KB participant alias and 256 messages must stay fast & bounded.
	// Use width=30 (inner=26, colW=13 < 14) so renderSequenceCompact is strictly exercised!
	var seqLong strings.Builder
	seqLong.WriteString("```mermaid\nsequenceDiagram\n  participant A as ")
	seqLong.WriteString(strings.Repeat("A", 30000))
	seqLong.WriteString("\n  participant B as Bob\n")
	for i := 0; i < 256; i++ {
		seqLong.WriteString("  A->>B: ping\n")
	}
	seqLong.WriteString("```")
	for _, maxLines := range []int{50, 0} {
		start := time.Now()
		lines, _ := renderMarkdownLines(seqLong.String(), 30, maxLines)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("maxLines=%d: compact sequence with 30KB alias took %v", maxLines, elapsed)
		}
		if maxLines > 0 && len(lines) > maxLines {
			t.Fatalf("maxLines=%d: exceeded cap with %d lines", maxLines, len(lines))
		}
		if maxLines > 0 && !strings.Contains(stripLines(lines), "Participants:") {
			t.Fatalf("width=30 capped compact sequence did not exercise compact layout:\n%s", stripLines(lines))
		}
		assertWidthAndSafety(t, fmt.Sprintf("compact-seq-long-alias-%d", maxLines), lines, 30)
	}

	// H6: Malformed flowchart line with repeated "-- x " (no closing arrow) must parse in O(N).
	malformed := "```mermaid\nflowchart LR\n  A " + strings.Repeat("-- x ", 20000) + "\n```"
	startMal := time.Now()
	malLines, _ := renderMarkdownLines(malformed, 80, 0)
	if elapsed := time.Since(startMal); elapsed > 500*time.Millisecond {
		t.Fatalf("malformed repeated '-- x ' flowchart took %v (quadratic rescan)", elapsed)
	}
	assertWidthAndSafety(t, "malformed-edge-prefix", malLines, 80)

	// H6: Unlimited fallback (>512 source lines) must emit an explicit truncation marker instead of silently dropping rows.
	var manyNodes strings.Builder
	manyNodes.WriteString("```mermaid\nflowchart TD\n")
	for i := 0; i < 520; i++ {
		manyNodes.WriteString(fmt.Sprintf("  N%d[Node%d]\n", i, i))
	}
	manyNodes.WriteString("```")
	fbLines, _ := renderMarkdownLines(manyNodes.String(), 80, 0)
	if len(fbLines) > maxMermaidRenderedLines+2 {
		t.Fatalf("unlimited fallback exceeded budget: got %d lines", len(fbLines))
	}
	if !strings.Contains(stripLines(fbLines), "truncated") {
		t.Fatalf("unlimited fallback silently dropped rows without truncation marker")
	}

	// Oversized sequence diagram (>256 events) must also bound cleanly.
	var seqB strings.Builder
	seqB.WriteString("```mermaid\nsequenceDiagram\n")
	for i := 0; i < 600; i++ {
		seqB.WriteString(fmt.Sprintf("  A->>B: msg %d\n", i))
	}
	seqB.WriteString("```")
	start := time.Now()
	seqLines, truncated := renderMarkdownLines(seqB.String(), 80, 50)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("oversized sequence diagram took %v", elapsed)
	}
	if !truncated || len(seqLines) > 50 {
		t.Fatalf("expected truncated<=50 lines, got truncated=%v len=%d", truncated, len(seqLines))
	}
}

func TestMermaidFlowchartHeaderStatementsBidirAndMultiEdges(t *testing.T) {
	// 1. Header trailing statements: graph LR; A-->B;\nB-->C
	srcHeader := "```mermaid\ngraph LR; A[Alpha]-->B[Beta];\nB-->C[Gamma]\n```"
	hLines, _ := renderMarkdownLines(srcHeader, 80, 0)
	assertWidthAndSafety(t, "header-stmts", hLines, 80)
	hPlain := stripLines(hLines)
	for _, want := range []string{"Alpha", "Beta", "Gamma"} {
		if !strings.Contains(hPlain, want) {
			t.Fatalf("header trailing statement lost %q:\n%s", want, hPlain)
		}
	}

	// 2. Bidirectional arrows in both LR (horizontal) and TD (vertical).
	srcBidirLR := "```mermaid\nflowchart LR\n  A[Client] <-->|sync| B[Server]\n```"
	lrLines, _ := renderMarkdownLines(srcBidirLR, 80, 0)
	lrPlain := stripLines(lrLines)
	if !strings.Contains(lrPlain, "◀") || !strings.Contains(lrPlain, "▶") || !strings.Contains(lrPlain, "sync") {
		t.Fatalf("horizontal bidirectional edge missing ◀/▶/label:\n%s", lrPlain)
	}

	srcBidirTD := "```mermaid\nflowchart TD\n  A[Client] <-->|sync| B[Server]\n```"
	tdLines, _ := renderMarkdownLines(srcBidirTD, 60, 0)
	tdPlain := stripLines(tdLines)
	if !strings.Contains(tdPlain, "▲") || !strings.Contains(tdPlain, "▼") || !strings.Contains(tdPlain, "sync") {
		t.Fatalf("vertical bidirectional edge missing ▲/▼/label:\n%s", tdPlain)
	}

	// 3. Multiple distinct edges between the same adjacent singleton layers must NOT overwrite labels.
	srcMulti := "```mermaid\nflowchart LR\n  A[Producer] -->|fast| B[Consumer]\n  A -->|slow| B\n```"
	mLines, _ := renderMarkdownLines(srcMulti, 80, 0)
	mPlain := stripLines(mLines)
	if !strings.Contains(mPlain, "fast") || !strings.Contains(mPlain, "slow") {
		t.Fatalf("multi-edge between singleton layers lost a label:\n%s", mPlain)
	}

	// 4. Parallel independent edges in LR (A-->B and C-->D) must NOT invent a phantom midpoint arrow.
	srcParallel := "```mermaid\nflowchart LR\n  A[Alpha] --> B[Beta]\n  C[Gamma] --> D[Delta]\n```"
	pLines, _ := renderMarkdownLines(srcParallel, 80, 0)
	pPlain := stripLines(pLines)
	if got := strings.Count(pPlain, "▶"); got != 2 {
		t.Fatalf("parallel LR graph should have exactly 2 arrowheads (for the 2 summaries), got %d:\n%s", got, pPlain)
	}
	if !strings.Contains(pPlain, "Alpha ──▶ Beta") || !strings.Contains(pPlain, "Gamma ──▶ Delta") {
		t.Fatalf("parallel LR graph missing edge summaries:\n%s", pPlain)
	}

	// 5. Reversed RL undirected edge (A --- B) must draw an undirected connector, NOT a directed arrow!
	srcRLUndir := "```mermaid\nflowchart RL\n  A[LeftNode] --- B[RightNode]\n```"
	rlLines, _ := renderMarkdownLines(srcRLUndir, 80, 0)
	rlPlain := stripLines(rlLines)
	if strings.Contains(rlPlain, "◀") || strings.Contains(rlPlain, "▶") {
		t.Fatalf("RL undirected edge invented directed arrowhead:\n%s", rlPlain)
	}
	if !strings.Contains(rlPlain, "───") {
		t.Fatalf("RL undirected edge missing inline connector:\n%s", rlPlain)
	}

	// 6. Reversed RL directed edge (A --> B) must draw an inline ◀ arrow pointing right-to-left!
	srcRLDir := "```mermaid\nflowchart RL\n  A[Origin] --> B[Target]\n```"
	rlDirLines, _ := renderMarkdownLines(srcRLDir, 80, 0)
	rlDirPlain := stripLines(rlDirLines)
	if !strings.Contains(rlDirPlain, "◀") {
		t.Fatalf("RL directed edge missing inline ◀ arrow:\n%s", rlDirPlain)
	}

	// 7. Vertical undirected multi-branch (A --- B and C --- D) must NOT emit a standalone ▼!
	srcTDUndir := "```mermaid\nflowchart TD\n  A --- B\n  C --- D\n```"
	tdUndirLines, _ := renderMarkdownLines(srcTDUndir, 24, 0)
	tdUndirPlain := stripLines(tdUndirLines)
	for _, badArrow := range []string{"▼", "▲", "▶", "◀"} {
		if strings.Contains(tdUndirPlain, badArrow) {
			t.Fatalf("undirected TD multi-branch invented direction %q:\n%s", badArrow, tdUndirPlain)
		}
	}

	// 8. Exact-fit labeled LR and RL connectors must never clip nodes due to off-by-one width measurement!
	for _, dir := range []string{"LR", "RL"} {
		srcExact := fmt.Sprintf("```mermaid\nflowchart %s\n  A -->|x| B\n```", dir)
		for _, w := range []int{20, 21, 22, 23, 24} {
			lines, _ := renderMarkdownLines(srcExact, w, 0)
			assertWidthAndSafety(t, fmt.Sprintf("exact-%s-w%d", dir, w), lines, w)
			plain := stripLines(lines)
			if strings.Contains(plain, "…") {
				t.Fatalf("dir=%s width=%d clipped node/label due to connector width mismatch:\n%s", dir, w, plain)
			}
		}
	}

	// 9. Undirected dashed (-.-) and thick (===) operators must NEVER render arrowheads
	// in horizontal, vertical, or multi-edge summary paths!
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{"lr-dashed-undir", "```mermaid\nflowchart LR\n  A -.- B\n```", "┄"},
		{"td-dashed-undir", "```mermaid\nflowchart TD\n  A -.- B\n```", "┆"},
		{"lr-thick-undir", "```mermaid\nflowchart LR\n  A === B\n```", "═"},
		{"td-thick-undir", "```mermaid\nflowchart TD\n  A === B\n```", "║"},
		{"summary-dashed-thick-undir", "```mermaid\nflowchart TD\n  A -.- B\n  A === C\n```", "┄┄┄"},
	} {
		lines, _ := renderMarkdownLines(tc.src, 60, 0)
		assertWidthAndSafety(t, tc.name, lines, 60)
		plain := stripLines(lines)
		for _, badArrow := range []string{"▶", "◀", "▼", "▲"} {
			if strings.Contains(plain, badArrow) {
				t.Fatalf("%s: undirected link rendered arrowhead %q:\n%s", tc.name, badArrow, plain)
			}
		}
		if !strings.Contains(plain, tc.want) {
			t.Fatalf("%s: missing expected stroke %q:\n%s", tc.name, tc.want, plain)
		}
	}

	// 10. Variable-length Mermaid link operators (lengths 1..3 with and without heads)
	// must parse as complete operators without inventing a stray ">" node!
	for _, op := range []string{
		"-->", "--->", "---->",
		"---", "----", "-----",
		"<-->", "<--->", "<---->",
		"-.->", "-..->", "-...->",
		"-.-", "-..-", "-...-",
		"<-.->", "<-..->", "<-...->",
		"==>", "===>", "====>",
		"===", "====", "=====",
		"<==>", "<===>", "<====>",
	} {
		src := fmt.Sprintf("```mermaid\nflowchart LR\n  A %s B\n  B --> C\n```", op)
		lines, _ := renderMarkdownLines(src, 80, 0)
		assertWidthAndSafety(t, "varlen-"+op, lines, 80)
		plain := stripLines(lines)
		if strings.Contains(plain, "│ > │") {
			t.Fatalf("operator %q leaked stray '>' node:\n%s", op, plain)
		}
		for _, node := range []string{"│ A │", "│ B │", "│ C │"} {
			if !strings.Contains(plain, node) {
				t.Fatalf("operator %q lost node %q:\n%s", op, node, plain)
			}
		}
	}

	// 11. Unified inline-labeled links: earliest terminator, variable-length strokes,
	// and bidirectional left-head inline links must parse exact endpoints, counts,
	// labels, and directions without swallowing chained nodes.
	type wantEdge struct {
		from, to, label string
		style           edgeStyle
		arrow           edgeArrow
	}
	inlineCases := []struct {
		name  string
		line  string
		edges []wantEdge
	}{
		{
			name: "chained_long_solid_before_short",
			line: "A -- yes ----> B --> C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "yes", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "chained_undir_solid_before_short",
			line: "A -- yes --- B --> C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "yes", style: edgeSolid, arrow: arrowNone},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "chained_long_thick_before_short",
			line: "A == yes ===> B ==> C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "yes", style: edgeThick, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeThick, arrow: arrowForward},
			},
		},
		{
			name: "inline_varlen_dashed_arrow",
			line: "A -. busy ..-> B",
			edges: []wantEdge{
				{from: "A", to: "B", label: "busy", style: edgeDashed, arrow: arrowForward},
			},
		},
		{
			name: "inline_varlen_dashed_undir",
			line: "A -. idle ..- B",
			edges: []wantEdge{
				{from: "A", to: "B", label: "idle", style: edgeDashed, arrow: arrowNone},
			},
		},
		{
			name: "inline_bidir_solid",
			line: "A <-- yes --> B",
			edges: []wantEdge{
				{from: "A", to: "B", label: "yes", style: edgeSolid, arrow: arrowBidir},
			},
		},
		{
			name: "inline_bidir_dashed_varlen",
			line: "A <-. sync ..-> B",
			edges: []wantEdge{
				{from: "A", to: "B", label: "sync", style: edgeDashed, arrow: arrowBidir},
			},
		},
		{
			name: "inline_bidir_thick_varlen",
			line: "A <== fast ===> B",
			edges: []wantEdge{
				{from: "A", to: "B", label: "fast", style: edgeThick, arrow: arrowBidir},
			},
		},
		{
			name: "quoted_inline_label_with_stroke_inside",
			line: `A -- "cost --- tax" --> B --> C`,
			edges: []wantEdge{
				{from: "A", to: "B", label: "cost --- tax", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "inline_label_with_word_apostrophe",
			line: "A -- don't retry --> B --> C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "don't retry", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "pipe_label_with_quoted_pipe",
			line: `A -->|"read | write"| B --> C`,
			edges: []wantEdge{
				{from: "A", to: "B", label: "read | write", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "node_label_with_apostrophe",
			line: "A[don't stop] -->|can't fail| B[ok] --> C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "can't fail", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "chained_pipe_labels_with_year_apostrophes",
			line: "A -->|Q1 '24| B -->|Q2 '24| C",
			edges: []wantEdge{
				{from: "A", to: "B", label: "Q1 '24", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "Q2 '24", style: edgeSolid, arrow: arrowForward},
			},
		},
		{
			name: "quoted_node_label_with_triple_colon_and_class_suffix",
			line: `A["arn:aws:s3:::bucket"]:::storage --> B:::svc --> C`,
			edges: []wantEdge{
				{from: "A", to: "B", label: "", style: edgeSolid, arrow: arrowForward},
				{from: "B", to: "C", label: "", style: edgeSolid, arrow: arrowForward},
			},
		},
	}
	for _, tc := range inlineCases {
		g := parseFlowchart([]string{tc.line}, "LR")
		if len(g.edges) != len(tc.edges) {
			t.Fatalf("%s: got %d edges, want %d (%+v)", tc.name, len(g.edges), len(tc.edges), g.edges)
		}
		for i, want := range tc.edges {
			got := g.edges[i]
			if got.from != want.from || got.to != want.to || got.label != want.label || got.style != want.style || got.arrow != want.arrow {
				t.Fatalf("%s edge[%d] = %+v, want %+v", tc.name, i, *got, want)
			}
		}
		// Also verify rendered diagram preserves every endpoint & label safely.
		rendered, _ := renderMarkdownLines("```mermaid\nflowchart LR\n  "+tc.line+"\n```", 80, 0)
		assertWidthAndSafety(t, tc.name, rendered, 80)
		plain := stripLines(rendered)
		for _, n := range g.nodes {
			if !strings.Contains(plain, "│ "+n.label+" │") {
				t.Fatalf("%s: rendered output missing endpoint box %q:\n%s", tc.name, n.label, plain)
			}
		}
		for _, want := range tc.edges {
			if want.label != "" && !strings.Contains(plain, want.label) {
				t.Fatalf("%s: rendered output missing label %q:\n%s", tc.name, want.label, plain)
			}
			if want.arrow == arrowBidir && (!strings.Contains(plain, "◀") || !strings.Contains(plain, "▶")) {
				t.Fatalf("%s: rendered bidir inline edge missing ◀/▶:\n%s", tc.name, plain)
			}
		}
	}

	// Independently verify literal node labels for triple-colon ARN inside quotes
	// plus real :::class suffixes, without deriving expectations from g.nodes.
	arnSrc := "```mermaid\nflowchart LR\n  A[\"arn:aws:s3:::bucket\"]:::storage --> B:::svc --> C\n```"
	arnLines, _ := renderMarkdownLines(arnSrc, 80, 0)
	arnPlain := stripLines(arnLines)
	for _, want := range []string{"│ arn:aws:s3:::bucket │", "│ B │", "│ C │"} {
		if !strings.Contains(arnPlain, want) {
			t.Fatalf("triple-colon ARN / class suffix output missing %q:\n%s", want, arnPlain)
		}
	}
	if strings.Contains(arnPlain, "storage") || strings.Contains(arnPlain, "svc") {
		t.Fatalf("class suffix leaked into rendered node labels:\n%s", arnPlain)
	}
}

func TestMermaidSequenceStateClassERParserAccuracy(t *testing.T) {
	// 1. Sequence message with arrow token inside text.
	seqSrc := "```mermaid\nsequenceDiagram\n  A->>B: reply with -->> later\n```"
	seqLines, _ := renderMarkdownLines(seqSrc, 80, 0)
	seqPlain := stripLines(seqLines)
	if !strings.Contains(seqPlain, "reply with -->> later") || strings.Contains(seqPlain, "B: reply") {
		t.Fatalf("sequence message with -->> in text mis-parsed:\n%s", seqPlain)
	}

	// 2. State transition must NOT overwrite explicit `state "Label" as id`,
	// quoted descriptions containing " as " must match alias outside quotes,
	// and state descriptions containing "-->" after colon must stay descriptions!
	stateSrc := "```mermaid\nstateDiagram-v2\n  state \"Idle State\" as s1\n  s1 --> s2 : wake\n```"
	stLines, _ := renderMarkdownLines(stateSrc, 72, 0)
	stPlain := stripLines(stLines)
	if !strings.Contains(stPlain, "Idle State") {
		t.Fatalf("state transition overwrote explicit label 'Idle State':\n%s", stPlain)
	}

	for _, tc := range []struct {
		name      string
		lines     []string
		wantS1Lbl string
	}{
		{
			name:      "quoted_as_inside_state_label",
			lines:     []string{`state "Save as draft" as s1`, `s1 --> s2 : wake`},
			wantS1Lbl: "Save as draft",
		},
		{
			name:      "arrow_inside_state_description_after_colon",
			lines:     []string{`s1 : tap --> confirm`, `s1 --> s2 : wake`},
			wantS1Lbl: "s1: tap --> confirm",
		},
	} {
		g := parseStateDiagram(tc.lines)
		if len(g.nodes) != 2 || g.nodes[0].id != "s1" || g.nodes[1].id != "s2" {
			t.Fatalf("%s: expected exactly nodes [s1, s2], got %+v", tc.name, g.nodes)
		}
		if g.nodes[0].label != tc.wantS1Lbl || g.nodes[1].label != "s2" {
			t.Fatalf("%s: got labels (%q, %q), want (%q, %q)", tc.name, g.nodes[0].label, g.nodes[1].label, tc.wantS1Lbl, "s2")
		}
		if len(g.edges) != 1 || g.edges[0].from != "s1" || g.edges[0].to != "s2" || g.edges[0].label != "wake" {
			t.Fatalf("%s: expected sole edge s1->s2 (wake), got %+v", tc.name, g.edges)
		}
		md := "```mermaid\nstateDiagram-v2\n  " + strings.Join(tc.lines, "\n  ") + "\n```"
		rendered, _ := renderMarkdownLines(md, 72, 0)
		assertWidthAndSafety(t, tc.name, rendered, 72)
		plain := stripLines(rendered)
		if !strings.Contains(plain, "│ "+tc.wantS1Lbl+" │") || !strings.Contains(plain, "│ s2 │") || !strings.Contains(plain, "wake") {
			t.Fatalf("%s: rendered state diagram missing expected literal labels:\n%s", tc.name, plain)
		}
	}

	// Composite state alias referenced by a transition (both declaration orders):
	// must preserve "Save as draft" in BOTH the subgraph banner and the transition endpoint!
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{
			name: "composite_before_transition",
			lines: []string{
				`state "Save as draft" as s1 {`,
				`  edit --> saved`,
				`}`,
				`s1 --> done : wake`,
			},
		},
		{
			name: "transition_before_composite",
			lines: []string{
				`s1 --> done : wake`,
				`state "Save as draft" as s1 {`,
				`  edit --> saved`,
				`}`,
			},
		},
	} {
		g := parseStateDiagram(tc.lines)
		if n := g.nodeMap["s1"]; n == nil || n.label != "Save as draft" {
			t.Fatalf("%s: expected node s1 to resolve composite alias 'Save as draft', got %+v", tc.name, n)
		}
		if sg := g.subMap["s1"]; sg == nil || sg.title != "Save as draft" {
			t.Fatalf("%s: expected subgraph s1 with title 'Save as draft', got %+v", tc.name, sg)
		}
		md := "```mermaid\nstateDiagram-v2\n  " + strings.Join(tc.lines, "\n  ") + "\n```"
		rendered, _ := renderMarkdownLines(md, 72, 0)
		assertWidthAndSafety(t, tc.name, rendered, 72)
		plain := stripLines(rendered)
		for _, want := range []string{"╭─ Save as draft", "│ edit │", "│ saved │", "│ done │", "Save as draft ──▶ done (wake)"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("%s: rendered composite state missing %q:\n%s", tc.name, want, plain)
			}
		}
		if strings.Contains(plain, "│ s1 │") {
			t.Fatalf("%s: raw composite ID 's1' leaked instead of alias:\n%s", tc.name, plain)
		}
	}

	// Outer self-loop/side-edge must render OUTSIDE composite subgraph frames,
	// never inside "Idle State" between edit and saved!
	outerLoopSrc := strings.Join([]string{
		"```mermaid",
		"stateDiagram-v2",
		`  Outside --> Outside : retry`,
		`  state "Idle State" as s1 {`,
		`    edit --> saved`,
		`  }`,
		"```",
	}, "\n")
	outerLines, _ := renderMarkdownLines(outerLoopSrc, 72, 0)
	assertWidthAndSafety(t, "outer-self-loop-scope", outerLines, 72)
	outerPlain := stripLines(outerLines)
	idxFrameStart := strings.Index(outerPlain, "╭─ Idle State")
	idxFrameEnd := -1
	if idxFrameStart >= 0 {
		// Find the closing ╰───╯ of the Idle State subgraph frame (not the outer mermaid frame).
		for _, row := range strings.Split(outerPlain[idxFrameStart:], "\n") {
			if strings.Contains(row, "│ ╰") && strings.Contains(row, "╯ │") {
				idxFrameEnd = idxFrameStart + strings.Index(outerPlain[idxFrameStart:], row)
				break
			}
		}
	}
	idxRetry := strings.Index(outerPlain, "Outside ──▶ Outside (retry)")
	if idxFrameStart < 0 || idxFrameEnd < 0 || idxRetry < 0 {
		t.Fatalf("outer-self-loop-scope missing expected frame or retry edge:\n%s", outerPlain)
	}
	if idxRetry > idxFrameStart && idxRetry < idxFrameEnd {
		t.Fatalf("outer self-loop was rendered INSIDE Idle State subgraph frame:\n%s", outerPlain)
	}

	// Scoped [*] pseudostates: root [*], composite s1 [*], and sibling s2 [*] must
	// remain distinct in both declaration orders!
	for _, tc := range []struct {
		name      string
		lines     []string
		wantStart int
		wantEnd   int
	}{
		{
			name: "root_and_composite_pseudostates_root_first",
			lines: []string{
				`[*] --> s1`,
				`state "Idle State" as s1 {`,
				`  [*] --> edit`,
				`  edit --> [*]`,
				`}`,
				`s1 --> [*]`,
			},
			wantStart: 2,
			wantEnd:   2,
		},
		{
			name: "root_and_composite_pseudostates_composite_first",
			lines: []string{
				`state "Idle State" as s1 {`,
				`  [*] --> edit`,
				`  edit --> [*]`,
				`}`,
				`[*] --> s1`,
				`s1 --> [*]`,
			},
			wantStart: 2,
			wantEnd:   2,
		},
		{
			name: "sibling_composites_distinct_pseudostates",
			lines: []string{
				`state "First" as s1 {`,
				`  [*] --> a`,
				`  a --> [*]`,
				`}`,
				`state "Second" as s2 {`,
				`  [*] --> b`,
				`  b --> [*]`,
				`}`,
				`[*] --> s1`,
				`s1 --> s2`,
				`s2 --> [*]`,
			},
			wantStart: 3,
			wantEnd:   3,
		},
	} {
		g := parseStateDiagram(tc.lines)
		starts, ends := 0, 0
		for _, n := range g.nodes {
			if n.shape == shapeStart {
				starts++
			}
			if n.shape == shapeEnd {
				ends++
			}
		}
		if starts != tc.wantStart || ends != tc.wantEnd {
			t.Fatalf("%s: got (%d starts, %d ends), want (%d, %d)", tc.name, starts, ends, tc.wantStart, tc.wantEnd)
		}
		md := "```mermaid\nstateDiagram-v2\n  " + strings.Join(tc.lines, "\n  ") + "\n```"
		rendered, _ := renderMarkdownLines(md, 72, 0)
		assertWidthAndSafety(t, tc.name, rendered, 72)
		plain := stripLines(rendered)
		if gotStarts := strings.Count(plain, "● Start"); gotStarts != tc.wantStart {
			t.Fatalf("%s: expected %d rendered '● Start' markers, got %d:\n%s", tc.name, tc.wantStart, gotStarts, plain)
		}
		if gotEnds := strings.Count(plain, "◎ End"); gotEnds != tc.wantEnd {
			t.Fatalf("%s: expected %d rendered '◎ End' markers, got %d:\n%s", tc.name, tc.wantEnd, gotEnds, plain)
		}
	}

	// Bare standalone states inside composites and nested composite parent chains
	// must NEVER silently vanish!
	bareStateSrc := strings.Join([]string{
		"```mermaid",
		"stateDiagram-v2",
		`  [*] --> s1`,
		`  state "Idle State" as s1 {`,
		`    Standby`,
		`  }`,
		`  s1 --> [*]`,
		"```",
	}, "\n")
	bareLines, _ := renderMarkdownLines(bareStateSrc, 72, 0)
	assertWidthAndSafety(t, "bare-state-in-composite", bareLines, 72)
	barePlain := stripLines(bareLines)
	for _, want := range []string{"● Start", "╭─ Idle State", "│ Standby │", "│ Idle State │", "◎ End"} {
		if !strings.Contains(barePlain, want) {
			t.Fatalf("bare state in composite missing %q:\n%s", want, barePlain)
		}
	}

	nestedStateSrc := strings.Join([]string{
		"```mermaid",
		"stateDiagram-v2",
		`  state Outer {`,
		`    state Inner {`,
		`      [*] --> A`,
		`      A --> [*]`,
		`    }`,
		`  }`,
		"```",
	}, "\n")
	nestedLines, _ := renderMarkdownLines(nestedStateSrc, 72, 0)
	assertWidthAndSafety(t, "nested-composite-state", nestedLines, 72)
	nestedPlain := stripLines(nestedLines)
	for _, want := range []string{"Outer › Inner", "● Start", "│ A │", "◎ End"} {
		if !strings.Contains(nestedPlain, want) {
			t.Fatalf("nested composite state missing %q:\n%s", want, nestedPlain)
		}
	}

	// Nested subgraphs in flowcharts must also preserve ancestor titles!
	nestedFlowSrc := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		`  subgraph Outer`,
		`    subgraph Inner`,
		`      A[Step1] --> B[Step2]`,
		`    end`,
		`  end`,
		"```",
	}, "\n")
	nestedFlowLines, _ := renderMarkdownLines(nestedFlowSrc, 72, 0)
	assertWidthAndSafety(t, "nested-flowchart-subgraph", nestedFlowLines, 72)
	nestedFlowPlain := stripLines(nestedFlowLines)
	for _, want := range []string{"Outer › Inner", "Step1", "Step2"} {
		if !strings.Contains(nestedFlowPlain, want) {
			t.Fatalf("nested flowchart subgraph missing %q:\n%s", want, nestedFlowPlain)
		}
	}

	// Subgraph membership must be independent of edge vs nested-declaration order
	// (both flowchart and stateDiagram-v2, plus sibling edge-ref vs explicit decl).
	edgeBeforeInner := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		`  subgraph Outer`,
		`    A --> B`,
		`    subgraph Inner`,
		`      B[Worker]`,
		`    end`,
		`  end`,
		"```",
	}, "\n")
	edgeAfterInner := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		`  subgraph Outer`,
		`    subgraph Inner`,
		`      B[Worker]`,
		`    end`,
		`    A --> B`,
		`  end`,
		"```",
	}, "\n")
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"edge-before-inner", edgeBeforeInner},
		{"edge-after-inner", edgeAfterInner},
	} {
		lines, _ := renderMarkdownLines(tc.src, 72, 0)
		assertWidthAndSafety(t, tc.name, lines, 72)
		plain := stripLines(lines)
		for _, want := range []string{"╭─ Outer", "│ A │", "Outer › Inner", "│ Worker │"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("%s: missing %q:\n%s", tc.name, want, plain)
			}
		}
	}

	// Sibling subgraphs: explicit declaration claims node over earlier bare edge ref.
	siblingFlow := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		`  subgraph Left`,
		`    A --> B`,
		`  end`,
		`  subgraph Right`,
		`    B[Worker]`,
		`  end`,
		"```",
	}, "\n")
	sibLines, _ := renderMarkdownLines(siblingFlow, 72, 0)
	assertWidthAndSafety(t, "sibling-explicit-claim", sibLines, 72)
	sibPlain := stripLines(sibLines)
	for _, want := range []string{"╭─ Left", "│ A │", "╭─ Right", "│ Worker │"} {
		if !strings.Contains(sibPlain, want) {
			t.Fatalf("sibling-explicit-claim: missing %q:\n%s", want, sibPlain)
		}
	}

	// stateDiagram-v2: ::: class shorthand on source, target, descriptions, and
	// bare states must never collide with the ':' description/label delimiter.
	for _, tc := range []struct {
		name string
		src  string
		want []string
		bad  []string
	}{
		{
			name: "state-styled-source",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  classDef alert fill:#f00`,
				`  [*] --> Crash`,
				`  Crash:::alert --> [*]`,
				"```",
			}, "\n"),
			want: []string{"● Start", "│ Crash │", "◎ End"},
			bad:  []string{"::alert", ":::alert"},
		},
		{
			name: "state-styled-both-and-label",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  classDef alert fill:#f00`,
				`  [*] --> Crash:::alert`,
				`  Crash:::alert --> Recovery:::ok : recover`,
				`  Recovery:::ok --> [*]`,
				"```",
			}, "\n"),
			want: []string{"● Start", "│ Crash │", "recover", "│ Recovery │", "◎ End"},
			bad:  []string{"::alert", "::ok", ":::alert", ":::ok"},
		},
		{
			name: "state-styled-desc-and-bare",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  state Outer:::alert {`,
				`    Standby:::alert`,
				`    Crash:::alert : fatal error`,
				`  }`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "│ Standby │", "Crash: fatal error"},
			bad:  []string{"::alert", ":::alert"},
		},
	} {
		styledLines, _ := renderMarkdownLines(tc.src, 72, 0)
		assertWidthAndSafety(t, tc.name, styledLines, 72)
		styledPlain := stripLines(styledLines)
		for _, want := range tc.want {
			if !strings.Contains(styledPlain, want) {
				t.Fatalf("%s missing %q:\n%s", tc.name, want, styledPlain)
			}
		}
		for _, bad := range tc.bad {
			if strings.Contains(styledPlain, bad) {
				t.Fatalf("%s leaked style token %q:\n%s", tc.name, bad, styledPlain)
			}
		}
	}

	// Multiple state descriptions on separate lines must preserve every
	// description in order (and respect explicit aliases regardless of order).
	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "state-multi-description",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  state Outer {`,
				`    Idle : entry / open`,
				`    Idle : exit / close`,
				`  }`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "Idle", "entry / open", "exit / close"},
		},
		{
			name: "state-multi-description-with-late-alias",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  state Outer {`,
				`    Idle : entry / open`,
				`    Idle : exit / close`,
				`  }`,
				`  state "Idle State" as Idle`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "Idle State", "entry / open", "exit / close"},
		},
	} {
		multiDescLines, _ := renderMarkdownLines(tc.src, 72, 0)
		assertWidthAndSafety(t, tc.name, multiDescLines, 72)
		multiDescPlain := stripLines(multiDescLines)
		for _, want := range tc.want {
			if !strings.Contains(multiDescPlain, want) {
				t.Fatalf("%s missing %q:\n%s", tc.name, want, multiDescPlain)
			}
		}
		if strings.Index(multiDescPlain, "entry / open") > strings.Index(multiDescPlain, "exit / close") {
			t.Fatalf("%s out of order:\n%s", tc.name, multiDescPlain)
		}
	}

	// stateDiagram-v2 nested composite order independence: edge before nested composite,
	// AND empty nested composite referenced by external transition or descriptions in any order.
	stateEdgeBeforeInner := strings.Join([]string{
		"```mermaid",
		"stateDiagram-v2",
		`  state Outer {`,
		`    A --> B`,
		`    state Inner {`,
		`      B : worker`,
		`    }`,
		`  }`,
		"```",
	}, "\n")
	sebiLines, _ := renderMarkdownLines(stateEdgeBeforeInner, 72, 0)
	assertWidthAndSafety(t, "state-edge-before-inner", sebiLines, 72)
	sebiPlain := stripLines(sebiLines)
	for _, want := range []string{"╭─ Outer", "│ A │", "Outer › Inner", "B: worker"} {
		if !strings.Contains(sebiPlain, want) {
			t.Fatalf("state-edge-before-inner missing %q:\n%s", want, sebiPlain)
		}
	}

	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "empty-nested-composite-alone",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  state Outer {`,
				`    state Inner {`,
				`    }`,
				`  }`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "│ Inner │"},
		},
		{
			name: "empty-nested-composite-prepended-transition",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  [*] --> Inner`,
				`  state Outer {`,
				`    state Inner {`,
				`    }`,
				`  }`,
				"```",
			}, "\n"),
			want: []string{"● Start", "╭─ Outer", "│ Inner │"},
		},
		{
			name: "empty-nested-composite-appended-descs",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  state Outer {`,
				`    state Inner {`,
				`    }`,
				`  }`,
				`  Inner : entry / open`,
				`  Inner : exit / close`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "Inner", "entry / open", "exit / close"},
		},
		{
			name: "empty-nested-composite-prepended-descs",
			src: strings.Join([]string{
				"```mermaid",
				"stateDiagram-v2",
				`  Inner : entry / open`,
				`  Inner : exit / close`,
				`  state Outer {`,
				`    state Inner {`,
				`    }`,
				`  }`,
				"```",
			}, "\n"),
			want: []string{"╭─ Outer", "Inner", "entry / open", "exit / close"},
		},
	} {
		lines, _ := renderMarkdownLines(tc.src, 72, 0)
		assertWidthAndSafety(t, tc.name, lines, 72)
		plain := stripLines(lines)
		for _, want := range tc.want {
			if !strings.Contains(plain, want) {
				t.Fatalf("%s missing %q:\n%s", tc.name, want, plain)
			}
		}
		if strings.Contains(plain, "entry / open") && strings.Index(plain, "entry / open") > strings.Index(plain, "exit / close") {
			t.Fatalf("%s descriptions out of order:\n%s", tc.name, plain)
		}
	}

	// 3. Class diagram with quoted cardinality multiplicities, including "0..*" ranges on either side,
	// plus classDef styling directives, ::: class shorthand, compact relations with trailing/leading 'o',
	// and class body members starting with directive keywords like "Style" or "Direction".
	classSrc := strings.Join([]string{
		"```mermaid",
		"classDiagram",
		"  classDef highlight fill:#f9f",
		"  class Widget {",
		"    Style theme",
		"    Direction facing",
		"    int size",
		"  }",
		"  class Foo",
		"  Foo-->Bar : owns",
		"  Order:::hero-->LineItem : owns",
		"  Foo--order : links",
		"  Foo o-- Bar : aggregates",
		"  Foo --o Bar : reversed",
		"  Order \"0..*\" --> \"1\" Customer : belongs",
		"  Service \"1..*\" ..> \"0..*\" Repo : uses",
		"```",
	}, "\n")
	clLines, _ := renderMarkdownLines(classSrc, 72, 0)
	clPlain := stripLines(clLines)
	for _, want := range []string{
		"Widget", "Style theme", "Direction facing", "int size",
		"Foo --> Bar : owns",
		"Order --> LineItem : owns",
		"Foo -- order : links",
		"Foo o-- Bar : aggregates",
		"Foo --o Bar : reversed",
		"Order --> Customer : belongs",
		"Service ..> Repo : uses",
	} {
		if !strings.Contains(clPlain, want) {
			t.Fatalf("class diagram missing %q:\n%s", want, clPlain)
		}
	}
	for _, bad := range []string{`│ "*" │`, `│ "0 │`, "classDef", "::hero", "Fo o--", ">Bar", ">LineItem", "│ rder │", "--o rder"} {
		if strings.Contains(clPlain, bad) {
			t.Fatalf("class diagram leaked %q:\n%s", bad, clPlain)
		}
	}

	// Whitespace equivalence for classes/states/nodes named after styling directives
	// (e.g. Style, Direction, Click) must match compact syntax identically.
	styleSpacedClass := strings.Join([]string{
		"```mermaid",
		"classDiagram",
		"  direction LR",
		"  classDef accent fill:#f00",
		"  style Widget fill:#0f0",
		`  cssClass "Widget" accent`,
		"  class Style",
		"  class Widget",
		"  Style --> Widget : spaced",
		"  Style : +theme",
		"```",
	}, "\n")
	styleCompactClass := strings.Join([]string{
		"```mermaid",
		"classDiagram",
		"  direction LR",
		"  classDef accent fill:#f00",
		"  style Widget fill:#0f0",
		`  cssClass "Widget" accent`,
		"  class Style",
		"  class Widget",
		"  Style-->Widget : spaced",
		"  Style: +theme",
		"```",
	}, "\n")
	spLines, _ := renderMarkdownLines(styleSpacedClass, 72, 0)
	cpLines, _ := renderMarkdownLines(styleCompactClass, 72, 0)
	spPlain, cpPlain := stripLines(spLines), stripLines(cpLines)
	if spPlain != cpPlain {
		t.Fatalf("classDiagram spaced vs compact Style diverged:\n--- spaced ---\n%s\n--- compact ---\n%s", spPlain, cpPlain)
	}
	for _, want := range []string{"Style", "Widget", "+theme", "Style --> Widget : spaced"} {
		if !strings.Contains(spPlain, want) {
			t.Fatalf("classDiagram Style missing %q:\n%s", want, spPlain)
		}
	}
	for _, bad := range []string{"classDef", "cssClass", "fill:#0f0", "direction"} {
		if strings.Contains(spPlain, bad) {
			t.Fatalf("classDiagram Style leaked directive %q:\n%s", bad, spPlain)
		}
	}

	// Sibling check: stateDiagram-v2 and flowchart TD with nodes named Style/Click/Direction.
	styleStateSrc := strings.Join([]string{
		"```mermaid",
		"stateDiagram-v2",
		"  direction LR",
		"  classDef hot fill:#f00",
		"  style Next fill:#0f0",
		"  Style --> Next : apply",
		"  Style : active",
		"```",
	}, "\n")
	ssLines, _ := renderMarkdownLines(styleStateSrc, 72, 0)
	ssPlain := stripLines(ssLines)
	for _, want := range []string{"Style: active", "Next", "apply"} {
		if !strings.Contains(ssPlain, want) {
			t.Fatalf("stateDiagram Style missing %q:\n%s", want, ssPlain)
		}
	}
	styleFlowSrc := strings.Join([]string{
		"```mermaid",
		"flowchart TD",
		"  direction LR",
		"  style Style fill:#f00",
		`  click Click "https://example.com"`,
		"  Style --> Click",
		"```",
	}, "\n")
	sfLines, _ := renderMarkdownLines(styleFlowSrc, 72, 0)
	sfPlain := stripLines(sfLines)
	for _, want := range []string{"│ Style │", "│ Click │"} {
		if !strings.Contains(sfPlain, want) {
			t.Fatalf("flowchart Style/Click missing %q:\n%s", want, sfPlain)
		}
	}

	// Unequal stack heights in flowchart LR and RL: spacer between stacked nodes
	// must be padded to colWidths[li] so box borders and label rows stay aligned.
	for _, dir := range []string{"LR", "RL"} {
		lrSrc := strings.Join([]string{
			"```mermaid",
			"flowchart " + dir,
			"  A --> C",
			"  B --> C",
			"  C --> D",
			"```",
		}, "\n")
		lrLines, _ := renderMarkdownLines(lrSrc, 80, 0)
		assertWidthAndSafety(t, "unequal-stack-"+dir, lrLines, 80)
		var rows []string
		for _, l := range lrLines {
			rows = append(rows, ansi.Strip(l))
		}
		for _, node := range []string{"C", "D"} {
			needle := "│ " + node + " │"
			found := -1
			for i, r := range rows {
				if col := strings.Index(r, needle); col >= 0 {
					found = i
					// Box top and bottom borders immediately above and below must start at the exact same visual column!
					midVisCol := ansi.StringWidth(r[:col])
					if i == 0 || i+1 >= len(rows) {
						t.Fatalf("unequal-stack-%s: %q at boundary row %d:\n%s", dir, needle, i, strings.Join(rows, "\n"))
					}
					topByte := strings.Index(rows[i-1], "┌───┐")
					botByte := strings.Index(rows[i+1], "└───┘")
					// Find the border box matching midVisCol on rows[i-1] and rows[i+1].
					hasBorderAt := func(row, border string, wantVisCol int) bool {
						for off := 0; off < len(row); {
							idx := strings.Index(row[off:], border)
							if idx < 0 {
								return false
							}
							pos := off + idx
							if ansi.StringWidth(row[:pos]) == wantVisCol {
								return true
							}
							off = pos + len(border)
						}
						return false
					}
					if topByte < 0 || botByte < 0 || !hasBorderAt(rows[i-1], "┌───┐", midVisCol) || !hasBorderAt(rows[i+1], "└───┘", midVisCol) {
						t.Fatalf("unequal-stack-%s: box %q misaligned at visual col %d:\n%s",
							dir, node, midVisCol, strings.Join(rows, "\n"))
					}
					break
				}
			}
			if found < 0 {
				t.Fatalf("unequal-stack-%s: missing box %q:\n%s", dir, needle, strings.Join(rows, "\n"))
			}
		}
	}

	// Wide and compact sequenceDiagram must both preserve combining marks
	// (e.g. Cafe + U+0301) and ZWJ emoji grapheme clusters without stripping
	// across compact/wide thresholds, self-calls, and normal arrows!
	cafe := "Cafe\u0301"
	fam := "\U0001f468\u200d\U0001f469\u200d\U0001f467\u200d\U0001f466"
	family := fam + " ok"
	seqGraphemeSrc := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  A->>B: " + cafe,
		"  B-->>A: " + family,
		"```",
	}, "\n")
	for _, width := range []int{80, 30} {
		gLines, _ := renderMarkdownLines(seqGraphemeSrc, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("seq-grapheme-w%d", width), gLines, width)
		gPlain := stripLines(gLines)
		for _, want := range []string{cafe, family} {
			if !strings.Contains(gPlain, want) {
				t.Fatalf("seq-grapheme width=%d missing %q:\n%s", width, want, gPlain)
			}
		}
	}

	// Self-call and double-ZWJ normal arrow across compact/wide thresholds (30, 32, 40, 44).
	seqSelfZWJ := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  A->>B: ping",
		"  B->>B: " + fam + " OK",
		"```",
	}, "\n")
	for _, width := range []int{30, 40, 44} {
		lines, _ := renderMarkdownLines(seqSelfZWJ, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("seq-self-zwj-w%d", width), lines, width)
		plain := stripLines(lines)
		if !strings.Contains(plain, fam+" OK") {
			t.Fatalf("seq-self-zwj width=%d lost grapheme label %q:\n%s", width, fam+" OK", plain)
		}
	}
	seqDoubleZWJ := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  A->>B: " + fam + fam + " OK",
		"```",
	}, "\n")
	for _, width := range []int{30, 32, 40, 44} {
		lines, _ := renderMarkdownLines(seqDoubleZWJ, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("seq-double-zwj-w%d", width), lines, width)
		plain := stripLines(lines)
		if !strings.Contains(plain, fam+fam+" OK") {
			t.Fatalf("seq-double-zwj width=%d lost grapheme label %q:\n%s", width, fam+fam+" OK", plain)
		}
	}
	// Genuine column overflow on multi-ZWJ text must truncate at a whole grapheme boundary with "…".
	clipped := clipMermaidText(strings.Repeat(fam, 6), 5)
	if !strings.HasSuffix(clipped, "…") || strings.Contains(strings.TrimSuffix(clipped, "…"), "\u200d…") || ansi.StringWidth(clipped) > 5 {
		t.Fatalf("clipMermaidText split ZWJ cluster or exceeded 5 cols: %q (width=%d)", clipped, ansi.StringWidth(clipped))
	}
	if strings.TrimSuffix(clipped, "…") != fam+fam {
		t.Fatalf("clipMermaidText(6*fam, 5) = %q, want 2 intact clusters + ellipsis", clipped)
	}

	// sequenceDiagram participants whose names start with directive keywords
	// (e.g. AutoNumberService, Activate) must keep all outgoing messages intact.
	autoNumSeq := strings.Join([]string{
		"```mermaid",
		"sequenceDiagram",
		"  autonumber",
		"  Client->>AutoNumberService: create",
		"  activate AutoNumberService",
		"  AutoNumberService->>DB: insert",
		"  DB-->>AutoNumberService: id",
		"  AutoNumberService-->>Client: reply",
		"  deactivate AutoNumberService",
		"```",
	}, "\n")
	for _, width := range []int{44, 88} {
		lines, _ := renderMarkdownLines(autoNumSeq, width, 0)
		assertWidthAndSafety(t, fmt.Sprintf("seq-autonumber-id-w%d", width), lines, width)
		plain := stripLines(lines)
		for _, want := range []string{"create", "insert", "id", "reply"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("seq-autonumber-id width=%d missing %q:\n%s", width, want, plain)
			}
		}
	}

	// Trailing %% comment on a standalone directive must never create a fictional
	// message or participant, while %% inside a real message body stays intact.
	sdComment := parseSequenceDiagram([]string{
		"autonumber %% A->>B: example",
		"activate A %% A->>C: ignored",
		"A->>B: hello 100%% ok",
	})
	if len(sdComment.participants) != 2 || sdComment.participants[0].id != "A" || sdComment.participants[1].id != "B" {
		t.Fatalf("sequence comment directive created unexpected participants: %+v", sdComment.participants)
	}
	if len(sdComment.events) != 1 || sdComment.events[0].kind != seqMsg ||
		sdComment.events[0].from != "A" || sdComment.events[0].to != "B" || sdComment.events[0].text != "hello 100%% ok" {
		t.Fatalf("sequence comment directive created unexpected events: %+v", sdComment.events)
	}

	// 4. ER diagram with colon directly attached to entity name (`ORDER: places`)
	// AND quoted entity names containing spaces/colons on either side!
	erSrc := "```mermaid\nerDiagram\n  CUSTOMER ||--o{ ORDER: places\n```"
	erLines, _ := renderMarkdownLines(erSrc, 72, 0)
	erPlain := stripLines(erLines)
	if !strings.Contains(erPlain, "│ ORDER │") || !strings.Contains(erPlain, "places") || strings.Contains(erPlain, "ORDER:") {
		t.Fatalf("ER diagram entity with adjacent colon mis-parsed:\n%s", erPlain)
	}

	erQuotedLines := []string{
		`CUSTOMER ||--o{ "Order: Items" : places`,
		`"Primary Customer" ||--o{ "Billing: Address" : uses`,
	}
	erParsed := parseERDiagram(erQuotedLines)
	if len(erParsed.relations) != 2 {
		t.Fatalf("expected 2 ER relations for quoted entities, got %+v", erParsed.relations)
	}
	if r0 := erParsed.relations[0]; r0.left != "CUSTOMER" || r0.right != "Order: Items" || r0.label != "places" {
		t.Fatalf("ER relation[0] = %+v, want CUSTOMER -> Order: Items (places)", r0)
	}
	if r1 := erParsed.relations[1]; r1.left != "Primary Customer" || r1.right != "Billing: Address" || r1.label != "uses" {
		t.Fatalf("ER relation[1] = %+v, want Primary Customer -> Billing: Address (uses)", r1)
	}
	erQMD := "```mermaid\nerDiagram\n  " + strings.Join(erQuotedLines, "\n  ") + "\n```"
	erQRendered, _ := renderMarkdownLines(erQMD, 72, 0)
	assertWidthAndSafety(t, "er-quoted-entities", erQRendered, 72)
	erQPlain := stripLines(erQRendered)
	for _, want := range []string{
		"│ CUSTOMER │",
		"│ Order: Items │",
		"│ Primary Customer │",
		"│ Billing: Address │",
		"CUSTOMER ||--o{ Order: Items : places",
		"Primary Customer ||--o{ Billing: Address : uses",
	} {
		if !strings.Contains(erQPlain, want) {
			t.Fatalf("ER quoted entities output missing %q:\n%s", want, erQPlain)
		}
	}
}

func TestMarkdownNarrowTablePreservesWideCJK(t *testing.T) {
	c1, c2, c3 := "\u67b6\u6784", "\u540e\u7aef", "\u6d4b\u8bd5"
	src := strings.Join([]string{
		"| " + c1 + " | " + c2 + " | " + c3 + " |",
		"| --- | --- | --- |",
		"| " + c1 + " | " + c2 + " | " + c3 + " |",
	}, "\n")
	for _, w := range []int{13, 14, 16, 24} {
		lines, _ := renderMarkdownLines(src, w, 0)
		assertWidthAndSafety(t, fmt.Sprintf("narrow-cjk-table-w%d", w), lines, w)
		plain := stripLines(lines)
		for _, want := range []string{c1, c2, c3} {
			for _, r := range want {
				if !strings.ContainsRune(plain, r) {
					t.Fatalf("width=%d: narrow table erased CJK rune %q from %q:\n%s", w, r, want, plain)
				}
			}
		}
	}
}

func TestMarkdownInlineAdversarialPerformanceAndNestingBound(t *testing.T) {
	// Build descending unmatched backtick runs: k, k-1, ..., 1 separated by letters (~125 KiB).
	var descTicks strings.Builder
	descTicks.WriteString("prefix text ")
	for k := 500; k >= 1; k-- {
		descTicks.WriteString(strings.Repeat("`", k))
		descTicks.WriteByte('x')
	}

	cases := []struct {
		name string
		src  string
	}{
		{"unmatched_brackets", strings.Repeat("[", 256*1024)},
		{"unmatched_brackets_tail_link", strings.Repeat("[", 128*1024) + "ok](https://example.com)"},
		{"unmatched_backticks", strings.Repeat("`a ", 64*1024)},
		{"descending_backtick_runs", descTicks.String()},
		{"unmatched_stars", strings.Repeat("*a ", 64*1024)},
		{"unmatched_underscores", strings.Repeat("_a ", 64*1024)},
		{"unmatched_strike", strings.Repeat("~~a ", 64*1024)},
		{"unmatched_angles", strings.Repeat("<https://x ", 32*1024)},
		{"deeply_nested_links", strings.Repeat("[a ", 2000) + "leaf" + strings.Repeat("](u)", 2000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			out := renderInlineMarkdown(tc.src)
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("%s took %v (possible O(N^2)/O(k^3) regression)", tc.name, elapsed)
			}
			if out == "" {
				t.Fatalf("%s returned empty output", tc.name)
			}
		})
	}
	// Verify double-backtick span wrapping an inner single backtick still renders cleanly.
	if got := ansi.Strip(renderInlineMarkdown("use ``a`b`` now")); got != "use a`b now" {
		t.Fatalf("double-backtick span mismatch: got %q", got)
	}
}

func TestMarkdownTableEscapedPipesAndBackslashes(t *testing.T) {
	if got := splitTableRow(`a | b\|`); len(got) != 2 || got[0] != "a" || got[1] != "b|" {
		t.Fatalf("splitTableRow(a | b\\|) = %q, want [a b|]", got)
	}
	if got := splitTableRow(`a\\|b`); len(got) != 2 || got[0] != `a\\` || got[1] != "b" {
		t.Fatalf("splitTableRow(a\\\\|b) = %q, want [a\\\\ b]", got)
	}
	if got := splitTableRow(`| a\\\|b | c |`); len(got) != 2 || got[0] != `a\\|b` || got[1] != "c" {
		t.Fatalf("splitTableRow(| a\\\\\\|b | c |) = %q, want [a\\\\|b c]", got)
	}

	tbl := "| Left | Right |\n| --- | --- |\n| a | b\\| |\n| a\\\\|b |"
	lines, _ := renderMarkdownLines(tbl, 48, 0)
	plain := stripLines(lines)
	if !strings.Contains(plain, "b|") || !strings.Contains(plain, `a\`) {
		t.Fatalf("rendered table mishandled escaped pipes/backslashes:\n%s", plain)
	}
}
