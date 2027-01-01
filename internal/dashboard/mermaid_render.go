package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

const (
	maxMermaidNodes         = 128
	maxMermaidEdges         = 256
	maxMermaidEvents        = 256
	maxMermaidBoxes         = 64
	maxMermaidMembers       = 256
	maxMermaidRenderedLines = 512
)

// clipMermaidBytes bounds s to at most maxBytes at a valid UTF-8 rune boundary.
func clipMermaidBytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// clipMermaidText truncates s to at most maxCols display columns along whole
// grapheme-cluster boundaries so combining marks and ZWJ emoji never split,
// while capping scanned bytes for adversarial inputs with explicit "…" truncation.
func clipMermaidText(s string, maxCols int) string {
	maxCols = max(1, maxCols)
	safetyBytes := max(maxCols*64, 4096)
	window, preCut := clipMermaidBytes(s, safetyBytes)
	totalW := 0
	fitEnd := 0
	state := -1
	for rest := window; len(rest) > 0; {
		_, nextRest, w, nextState := ansi.FirstGraphemeCluster(rest, state)
		nextEnd := len(window) - len(nextRest)
		// If preCut clipped the input and this is the final chunk, stop before
		// it so we never emit a split ZWJ/combining cluster.
		if preCut && len(nextRest) == 0 {
			return window[:fitEnd] + "…"
		}
		if totalW+w > maxCols {
			return window[:fitEnd] + "…"
		}
		totalW += w
		if totalW <= maxCols-1 {
			fitEnd = nextEnd
		}
		rest = nextRest
		state = nextState
	}
	if preCut {
		return window[:fitEnd] + "…"
	}
	return window
}

// wrapMermaidBounded wraps s to width (preferring word boundaries) while
// stopping strictly within maxLines lines and pre-clipping pathological
// multi-kilobyte labels before wrapping.
func wrapMermaidBounded(s string, width, maxLines int) ([]string, bool) {
	width = max(1, width)
	if maxLines <= 0 {
		maxLines = maxMermaidRenderedLines
	}
	preClipBytes := max(4096, maxLines*width*32)
	clipped, wasClipped := clipMermaidBytes(s, preClipBytes)
	if wasClipped {
		// Drop the final grapheme chunk so a byte cap never leaves a split ZWJ sequence.
		lastEnd := 0
		state := -1
		for rest := clipped; len(rest) > 0; {
			_, nextRest, _, nextState := ansi.FirstGraphemeCluster(rest, state)
			if len(nextRest) == 0 {
				break
			}
			lastEnd = len(clipped) - len(nextRest)
			rest = nextRest
			state = nextState
		}
		clipped = clipped[:lastEnd]
	}
	wordWrapped := ansi.Wordwrap(clipped, width, "")
	var parts []string
	truncated := wasClipped
	for _, line := range strings.Split(wordWrapped, "\n") {
		if len(parts) >= maxLines {
			truncated = true
			break
		}
		if ansi.StringWidth(line) <= width {
			parts = append(parts, line)
			continue
		}
		for _, hard := range strings.Split(ansi.Hardwrap(line, width, true), "\n") {
			if len(parts) >= maxLines {
				truncated = true
				break
			}
			parts = append(parts, hard)
		}
	}
	if len(parts) == 0 {
		parts = []string{""}
	}
	if truncated && len(parts) > 0 {
		parts[len(parts)-1] = clampRenderedLine(parts[len(parts)-1]+"…", width)
	}
	return parts, truncated
}

// advanceMermaidQuote updates *inQuote at byte index i in s for Mermaid
// double-quoted strings and reports whether s[i] is inside (or toggles) a
// quoted span. Single quotes (') are ordinary text characters in Mermaid
// (e.g. "don't", "Q1 '24"). Single Source of Truth shared by indexUnquoted,
// splitStatements, splitAmpersand, findNextEdgeOp, stripNodeClassSuffix, and
// inline/pipe edge label scanning.
func advanceMermaidQuote(s string, i int, inQuote *byte) bool {
	ch := s[i]
	if *inQuote != 0 {
		if ch == *inQuote {
			*inQuote = 0
		}
		return true
	}
	if ch == '"' {
		*inQuote = '"'
		return true
	}
	return false
}

// indexUnquoted returns the first byte index of needle outside quoted spans in s.
func indexUnquoted(s, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	inQuote := byte(0)
	for i := 0; i <= len(s)-n; i++ {
		if advanceMermaidQuote(s, i, &inQuote) {
			continue
		}
		if s[i:i+n] == needle {
			return i
		}
	}
	return -1
}

// indexMermaidColon returns the byte index of the first unquoted ':' in s that
// is not part of a ':::' class-shorthand operator.
func indexMermaidColon(s string) int {
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		if advanceMermaidQuote(s, i, &inQuote) {
			continue
		}
		if s[i] == ':' {
			if strings.HasPrefix(s[i:], ":::") {
				i += 2
				continue
			}
			return i
		}
	}
	return -1
}

type mermaidOut struct {
	lines    []string
	budget   int
	overflow bool
}

func (o *mermaidOut) remaining() int {
	if o.budget <= 0 {
		return maxMermaidRenderedLines
	}
	return max(0, o.budget-len(o.lines))
}

func (o *mermaidOut) full() bool {
	return o.budget > 0 && len(o.lines) >= o.budget
}

func (o *mermaidOut) add(line string) bool {
	if o.full() {
		o.overflow = true
		return false
	}
	o.lines = append(o.lines, line)
	return true
}

// indexFoldASCIIUnquoted returns the first byte index of ASCII needle in s
// outside double-quoted strings using ASCII-only case folding.
func indexFoldASCIIUnquoted(s, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	inQuote := byte(0)
	for i := 0; i <= len(s)-n; i++ {
		if advanceMermaidQuote(s, i, &inQuote) {
			continue
		}
		matched := true
		for j := 0; j < n; j++ {
			a, b := s[i+j], needle[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// indexFoldASCII returns the first byte index of ASCII needle in s using
// ASCII-only case folding so the returned index is always valid in s even when
// s contains Unicode runes whose full case-folding changes UTF-8 byte length.
func indexFoldASCII(s, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-n; i++ {
		matched := true
		for j := 0; j < n; j++ {
			a, b := s[i+j], needle[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// hasPrefixFoldASCII reports whether s begins with ASCII prefix using
// ASCII-only case folding so slicing s[len(prefix):] is always safe.
func hasPrefixFoldASCII(s, prefix string) bool {
	if len(prefix) > len(s) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		a, b := s[i], prefix[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// renderMermaidDiagram renders a fenced ```mermaid block into readable Unicode
// box-drawing lines strictly bounded by width and maxLines (<=0 means unlimited).
// Unsupported, oversized, or malformed diagrams fall back gracefully to a framed
// sanitized source view.
func renderMermaidDiagram(src string, width, maxLines int) []string {
	width = max(1, width)
	rawLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n"), "\n")
	lines := make([]string, len(rawLines))
	for i, l := range rawLines {
		lines[i] = sanitizeMarkdownLine(l)
	}

	headerIdx := -1
	headerLine := ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		headerIdx = i
		headerLine = t
		break
	}
	if headerIdx < 0 {
		return frameMermaidDiagram("mermaid", []string{"(empty diagram)"}, width, maxLines)
	}

	headerStmts := splitStatements(headerLine)
	firstStmt := strings.TrimSpace(headerStmts[0])
	fields := strings.Fields(firstStmt)
	if len(fields) == 0 {
		return frameMermaidDiagram("mermaid", []string{"(empty diagram)"}, width, maxLines)
	}
	kind := strings.ToLower(fields[0])
	innerWidth := max(4, width-4)
	if width < 12 {
		innerWidth = width
	}

	// Compute a shared line budget applied inside layout and wrapping so huge
	// labels or repeated edge summaries cannot expand unboundedly before framing.
	bodyBudget := maxMermaidRenderedLines
	if maxLines > 0 && maxLines+1 < bodyBudget {
		bodyBudget = maxLines + 1
	}
	finishDiagram := func(label, fallbackKind string, body []string, overflow bool) []string {
		if overflow && maxLines <= 0 {
			return renderMermaidFallback(fallbackKind, lines, width, maxLines)
		}
		return frameMermaidDiagram(label, body, width, maxLines)
	}

	switch kind {
	case "flowchart", "graph":
		dir := "TD"
		var flowLines []string
		if len(fields) > 1 {
			d := strings.ToUpper(fields[1])
			switch d {
			case "TD", "TB", "BT", "LR", "RL":
				dir = d
				if len(fields) > 2 {
					if idx := indexFoldASCII(firstStmt, fields[1]); idx >= 0 {
						if rem := strings.TrimSpace(firstStmt[idx+len(fields[1]):]); rem != "" {
							flowLines = append(flowLines, rem)
						}
					}
				}
			default:
				if idx := indexFoldASCII(firstStmt, fields[0]); idx >= 0 {
					if rem := strings.TrimSpace(firstStmt[idx+len(fields[0]):]); rem != "" {
						flowLines = append(flowLines, rem)
					}
				}
			}
		}
		for _, extra := range headerStmts[1:] {
			if strings.TrimSpace(extra) != "" {
				flowLines = append(flowLines, extra)
			}
		}
		flowLines = append(flowLines, lines[headerIdx+1:]...)

		g := parseFlowchart(flowLines, dir)
		if g.overflow || len(g.nodes) == 0 {
			return renderMermaidFallback(kind, lines, width, maxLines)
		}
		body, overflow := renderMermaidGraph(g, innerWidth, bodyBudget)
		return finishDiagram("flowchart "+dir, kind, body, overflow)

	case "sequencediagram":
		seq := parseSequenceDiagram(lines[headerIdx+1:])
		if seq.overflow || (len(seq.participants) == 0 && len(seq.events) == 0) {
			return renderMermaidFallback("sequence", lines, width, maxLines)
		}
		body, overflow := renderSequenceDiagram(seq, innerWidth, bodyBudget)
		return finishDiagram("sequence", "sequence", body, overflow)

	case "statediagram", "statediagram-v2":
		g := parseStateDiagram(lines[headerIdx+1:])
		if g.overflow || len(g.nodes) == 0 {
			return renderMermaidFallback("state", lines, width, maxLines)
		}
		body, overflow := renderMermaidGraph(g, innerWidth, bodyBudget)
		return finishDiagram("state", "state", body, overflow)

	case "classdiagram":
		cd := parseClassDiagram(lines[headerIdx+1:])
		if cd.overflow || (len(cd.boxes) == 0 && len(cd.relations) == 0) {
			return renderMermaidFallback("class", lines, width, maxLines)
		}
		body, overflow := renderBoxRelationDiagram(cd, innerWidth, bodyBudget)
		return finishDiagram("class", "class", body, overflow)

	case "erdiagram":
		er := parseERDiagram(lines[headerIdx+1:])
		if er.overflow || (len(er.boxes) == 0 && len(er.relations) == 0) {
			return renderMermaidFallback("er", lines, width, maxLines)
		}
		body, overflow := renderBoxRelationDiagram(er, innerWidth, bodyBudget)
		return finishDiagram("er", "er", body, overflow)

	default:
		return renderMermaidFallback(kind, lines, width, maxLines)
	}
}

func frameMermaidDiagram(label string, body []string, width, maxLines int) []string {
	// Keep at most maxLines+1 lines when a caller budget is set so mdCollector
	// accurately records truncation without allocating unbounded output.
	if maxLines > 0 && len(body) > maxLines+1 {
		body = body[:maxLines+1]
	}
	title := "mermaid"
	if label != "" && label != "mermaid" {
		title = "mermaid · " + label
	}
	if width < 12 {
		out := []string{clampRenderedLine(mdDiagramFrame.Render("["+title+"]"), width)}
		for _, line := range body {
			out = append(out, clampRenderedLine(line, width))
		}
		return out
	}

	inner := width - 4
	headPrefix := "╭─ " + title + " "
	if ansi.StringWidth(headPrefix)+1 > width {
		headPrefix = "╭─ "
	}
	fill := max(0, width-ansi.StringWidth(headPrefix)-1)
	top := mdDiagramFrame.Render(clampRenderedLine(headPrefix+strings.Repeat("─", fill)+"╮", width))
	bottom := mdDiagramFrame.Render(clampRenderedLine("╰"+strings.Repeat("─", max(0, width-2))+"╯", width))

	left := mdDiagramFrame.Render("│ ")
	right := mdDiagramFrame.Render(" │")
	out := make([]string, 0, len(body)+2)
	out = append(out, top)
	for _, line := range body {
		clamped := clampRenderedLine(line, inner)
		pad := max(0, inner-ansi.StringWidth(clamped))
		out = append(out, left+clamped+strings.Repeat(" ", pad)+right)
	}
	out = append(out, bottom)
	return out
}

func renderMermaidFallback(kind string, lines []string, width, maxLines int) []string {
	inner := max(4, width-4)
	if width < 12 {
		inner = width
	}
	bodyLimit := maxMermaidRenderedLines
	if maxLines > 0 && maxLines+1 < bodyLimit {
		bodyLimit = maxLines + 1
	}
	var body []string
	dropped := false
	for idx, l := range lines {
		if strings.TrimSpace(l) == "" && len(body) == 0 {
			continue
		}
		rem := bodyLimit - len(body)
		if rem <= 0 {
			// Check if any remaining non-empty source rows exist.
			for _, tail := range lines[idx:] {
				if strings.TrimSpace(tail) != "" {
					dropped = true
					break
				}
			}
			break
		}
		parts, cut := wrapMermaidBounded(l, inner, rem)
		if cut {
			dropped = true
		}
		for _, part := range parts {
			body = append(body, mdCodeTextStyle.Render(part))
			if len(body) >= bodyLimit {
				break
			}
		}
		if cut {
			break
		}
	}
	if len(body) == 0 {
		body = []string{muted.Render("(empty diagram)")}
	} else if maxLines <= 0 && dropped {
		noticeText := "… (truncated at render limit)"
		if ansi.StringWidth(noticeText) > inner {
			noticeText = "… (truncated)"
		}
		noticeLine := muted.Render(clampRenderedLine(noticeText, inner))
		if len(body) >= bodyLimit {
			body[len(body)-1] = noticeLine
		} else {
			body = append(body, noticeLine)
		}
	}
	return frameMermaidDiagram(kind, body, width, maxLines)
}

// --- Shared Graph IR (Flowchart + State Diagram) ---

type nodeShape uint8

const (
	shapeRect nodeShape = iota
	shapeRound
	shapeStadium
	shapeDiamond
	shapeDB
	shapeCircle
	shapeSubroutine
	shapeStart
	shapeEnd
)

type edgeStyle uint8

const (
	edgeSolid edgeStyle = iota
	edgeDashed
	edgeThick
)

type edgeArrow uint8

const (
	arrowForward edgeArrow = iota
	arrowBidir
	arrowNone
)

type mermaidNode struct {
	id          string
	label       string
	shape       nodeShape
	subgraph    string
	explicitSub bool
}

type mermaidEdge struct {
	from   string
	to     string
	label  string
	style  edgeStyle
	arrow  edgeArrow
	isBack bool
}

type mermaidSubgraph struct {
	id     string
	title  string
	parent string
	nodes  []string
}

type mermaidGraph struct {
	dir       string
	nodes     []*mermaidNode
	nodeMap   map[string]*mermaidNode
	edges     []*mermaidEdge
	subgraphs []*mermaidSubgraph
	subMap    map[string]*mermaidSubgraph
	overflow  bool
}

func newMermaidGraph(dir string) *mermaidGraph {
	return &mermaidGraph{
		dir:     dir,
		nodeMap: make(map[string]*mermaidNode),
		subMap:  make(map[string]*mermaidSubgraph),
	}
}

func (g *mermaidGraph) addEdge(e *mermaidEdge) bool {
	if len(g.edges) >= maxMermaidEdges {
		g.overflow = true
		return false
	}
	g.edges = append(g.edges, e)
	return true
}

// isSubgraphAncestor reports whether ancestor strictly encloses sub
// (with root "" treated as enclosing every non-empty subgraph).
func (g *mermaidGraph) isSubgraphAncestor(ancestor, sub string) bool {
	if sub == "" || ancestor == sub {
		return false
	}
	if ancestor == "" {
		return true
	}
	seen := make(map[string]bool)
	for cur := sub; cur != "" && !seen[cur]; {
		seen[cur] = true
		sg, ok := g.subMap[cur]
		if !ok {
			return false
		}
		if sg.parent == ancestor {
			return true
		}
		cur = sg.parent
	}
	return false
}

// assignNodeSubgraph moves n to subID and keeps subgraph node lists in sync.
func (g *mermaidGraph) assignNodeSubgraph(n *mermaidNode, subID string) {
	if n.subgraph == subID {
		return
	}
	if n.subgraph != "" {
		if oldSG, ok := g.subMap[n.subgraph]; ok {
			oldSG.nodes = slices.DeleteFunc(oldSG.nodes, func(id string) bool { return id == n.id })
		}
	}
	n.subgraph = subID
	if subID != "" {
		if sg, ok := g.subMap[subID]; ok && !slices.Contains(sg.nodes, n.id) {
			sg.nodes = append(sg.nodes, n.id)
		}
	}
}

func (g *mermaidGraph) ensureNode(id, label string, shape nodeShape, hasExplicit bool, subID string, isDecl bool) *mermaidNode {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	decl := hasExplicit || isDecl
	n, ok := g.nodeMap[id]
	if !ok {
		if len(g.nodes) >= maxMermaidNodes {
			g.overflow = true
			return nil
		}
		lbl := strings.TrimSpace(label)
		if lbl == "" {
			lbl = id
		}
		n = &mermaidNode{id: id, label: lbl, shape: shape, explicitSub: subID != "" && decl}
		g.nodeMap[id] = n
		g.nodes = append(g.nodes, n)
		g.assignNodeSubgraph(n, subID)
		return n
	}
	if hasExplicit {
		if lbl := strings.TrimSpace(label); lbl != "" {
			n.label = lbl
		}
		n.shape = shape
	}
	if subID != "" {
		switch {
		case n.subgraph == subID:
			if decl {
				n.explicitSub = true
			}
		case g.isSubgraphAncestor(n.subgraph, subID):
			// Narrower enclosing subgraph always claims the node regardless of
			// statement order (root -> outer -> inner).
			g.assignNodeSubgraph(n, subID)
			n.explicitSub = decl
		case g.isSubgraphAncestor(subID, n.subgraph):
			// Keep existing membership in the deeper descendant subgraph.
		case !n.explicitSub && decl:
			// Explicit/standalone declaration in a sibling subgraph claims a
			// node that was only passively referenced by an earlier edge.
			g.assignNodeSubgraph(n, subID)
			n.explicitSub = true
		}
	}
	return n
}

func (g *mermaidGraph) ensureSubgraph(id, title, parent string) *mermaidSubgraph {
	if sg, ok := g.subMap[id]; ok {
		if sg.parent == "" && parent != "" && parent != id {
			sg.parent = parent
		}
		return sg
	}
	if title == "" {
		title = id
	}
	if parent == id {
		parent = ""
	}
	sg := &mermaidSubgraph{id: id, title: title, parent: parent}
	g.subMap[id] = sg
	g.subgraphs = append(g.subgraphs, sg)
	return sg
}

// subgraphTitle formats the full ancestor breadcrumb (e.g. "Outer › Inner")
// so nested subgraphs and nested composite states never drop enclosing scopes.
func (g *mermaidGraph) subgraphTitle(id string) string {
	var parts []string
	seen := make(map[string]bool)
	for cur := id; cur != "" && !seen[cur]; {
		seen[cur] = true
		sg, ok := g.subMap[cur]
		if !ok {
			parts = append(parts, cur)
			break
		}
		parts = append(parts, sg.title)
		cur = sg.parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, " › ")
}

func isMermaidDirectionDirective(t string) bool {
	fields := strings.Fields(t)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "direction") {
		return false
	}
	switch strings.ToUpper(fields[1]) {
	case "TB", "TD", "BT", "RL", "LR":
		return true
	}
	return false
}

func parseFlowchart(lines []string, dir string) *mermaidGraph {
	g := newMermaidGraph(dir)
	var subStack []string
	subCounter := 0

	for _, rawLine := range lines {
		if g.overflow {
			return g
		}
		for _, stmt := range splitStatements(rawLine) {
			if g.overflow {
				return g
			}
			t := strings.TrimSpace(stmt)
			if t == "" || strings.HasPrefix(t, "%%") || isMermaidDirectionDirective(t) {
				continue
			}
			if hasPrefixFoldASCII(t, "classdef ") || hasPrefixFoldASCII(t, "class ") ||
				hasPrefixFoldASCII(t, "style ") || hasPrefixFoldASCII(t, "linkstyle ") ||
				hasPrefixFoldASCII(t, "click ") {
				var st edgeScanState
				if _, hasEdge := findNextEdgeOp(t, 0, &st); !hasEdge {
					continue
				}
			}
			if strings.EqualFold(t, "end") {
				if len(subStack) > 0 {
					subStack = subStack[:len(subStack)-1]
				}
				continue
			}
			if hasPrefixFoldASCII(t, "subgraph") && (len(t) == 8 || t[8] == ' ') {
				rest := strings.TrimSpace(t[8:])
				subCounter++
				subID, subTitle := parseSubgraphHeader(rest, subCounter)
				parentSub := ""
				if len(subStack) > 0 {
					parentSub = subStack[len(subStack)-1]
				}
				g.ensureSubgraph(subID, subTitle, parentSub)
				subStack = append(subStack, subID)
				continue
			}

			curSub := ""
			if len(subStack) > 0 {
				curSub = subStack[len(subStack)-1]
			}
			parseFlowStatement(g, t, curSub)
		}
	}
	return g
}

func parseSubgraphHeader(rest string, seq int) (string, string) {
	if rest == "" {
		id := fmt.Sprintf("sub_%d", seq)
		return id, id
	}
	if lb := strings.IndexByte(rest, '['); lb > 0 && strings.HasSuffix(rest, "]") {
		id := strings.TrimSpace(rest[:lb])
		title := unquoteLabel(strings.TrimSpace(rest[lb+1 : len(rest)-1]))
		if id == "" {
			id = fmt.Sprintf("sub_%d", seq)
		}
		return id, title
	}
	title := unquoteLabel(rest)
	return title, title
}

func splitStatements(line string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	bracketDepth := 0
	for i := 0; i < len(line); i++ {
		if advanceMermaidQuote(line, i, &inQuote) {
			cur.WriteByte(line[i])
			continue
		}
		ch := line[i]
		switch ch {
		case '[', '(', '{':
			bracketDepth++
		case ']', ')', '}':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ';':
			if bracketDepth == 0 {
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	out = append(out, cur.String())
	return out
}

type parsedEdgeOp struct {
	start, end int
	label      string
	style      edgeStyle
	arrow      edgeArrow
}

// edgeScanState memoizes missing inline-edge terminators for a single
// flowchart statement so malformed lines (e.g. repeated "-- x ") stay O(N).
type edgeScanState struct {
	noInlineTerm      [3]bool
	noInlineBidirTerm [3]bool
	noPipe            bool
}

func parseFlowStatement(g *mermaidGraph, stmt, curSub string) {
	var segments []string
	var ops []parsedEdgeOp
	var st edgeScanState
	pos := 0
	for pos < len(stmt) {
		op, ok := findNextEdgeOp(stmt, pos, &st)
		if !ok {
			segments = append(segments, strings.TrimSpace(stmt[pos:]))
			break
		}
		segments = append(segments, strings.TrimSpace(stmt[pos:op.start]))
		ops = append(ops, op)
		pos = op.end
	}

	// Standalone node declaration without edges.
	if len(ops) == 0 {
		for _, part := range splitAmpersand(segments[0]) {
			registerNodeToken(g, part, curSub, true)
			if g.overflow {
				return
			}
		}
		return
	}

	var prevGroup []*mermaidNode
	for i, seg := range segments {
		var group []*mermaidNode
		for _, part := range splitAmpersand(seg) {
			if n := registerNodeToken(g, part, curSub, false); n != nil {
				group = append(group, n)
			}
			if g.overflow {
				return
			}
		}
		if i > 0 && len(prevGroup) > 0 && len(group) > 0 {
			op := ops[i-1]
			for _, src := range prevGroup {
				for _, dst := range group {
					if !g.addEdge(&mermaidEdge{
						from:  src.id,
						to:    dst.id,
						label: strings.TrimSpace(op.label),
						style: op.style,
						arrow: op.arrow,
					}) {
						return
					}
				}
			}
		}
		prevGroup = group
	}
}

func splitAmpersand(seg string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	depth := 0
	for i := 0; i < len(seg); i++ {
		if advanceMermaidQuote(seg, i, &inQuote) {
			cur.WriteByte(seg[i])
			continue
		}
		ch := seg[i]
		switch ch {
		case '[', '(', '{':
			depth++
		case ']', ')', '}':
			if depth > 0 {
				depth--
			}
		case '&':
			if depth == 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func findNextEdgeOp(s string, from int, st *edgeScanState) (parsedEdgeOp, bool) {
	inQuote := byte(0)
	depth := 0
	n := len(s)
	for i := from; i < n; i++ {
		if advanceMermaidQuote(s, i, &inQuote) {
			continue
		}
		ch := s[i]
		switch ch {
		case '[', '(', '{':
			depth++
			continue
		case ']', ')', '}':
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth > 0 {
			continue
		}
		if op, ok := matchEdgeAt(s, i, st); ok {
			return op, true
		}
	}
	return parsedEdgeOp{}, false
}

// matchLinkStrokeHead parses a single stroke + optional '>' arrowhead starting
// at s[pos] for the requested style (or any style when anyStyle is true).
// When inlineTerm is true, dashed terminators begin with '.' (e.g. ".->", "..->", ".-")
// rather than "-." because the opening "-. " already consumed the leading '-'.
func matchLinkStrokeHead(s string, pos int, leftHead, inlineTerm bool, reqStyle edgeStyle, anyStyle bool) (end int, style edgeStyle, arrow edgeArrow, ok bool) {
	if pos >= len(s) {
		return 0, 0, 0, false
	}
	var matched bool
	switch {
	case (anyStyle || reqStyle == edgeDashed) && inlineTerm && s[pos] == '.':
		p := pos
		dots := 0
		for p < len(s) && s[p] == '.' {
			p++
			dots++
		}
		if dots >= 1 && p < len(s) && s[p] == '-' {
			pos = p + 1
			style = edgeDashed
			matched = true
		}
	case (anyStyle || reqStyle == edgeDashed) && !inlineTerm && pos+2 <= len(s) && s[pos] == '-' && s[pos+1] == '.':
		p := pos + 1
		dots := 0
		for p < len(s) && s[p] == '.' {
			p++
			dots++
		}
		if dots >= 1 && p < len(s) && s[p] == '-' {
			pos = p + 1
			style = edgeDashed
			matched = true
		}
	case (anyStyle || reqStyle == edgeSolid) && pos+2 <= len(s) && s[pos] == '-' && s[pos+1] == '-':
		startDash := pos
		for pos < len(s) && s[pos] == '-' {
			pos++
		}
		dashes := pos - startDash
		rightHead := pos < len(s) && s[pos] == '>'
		if rightHead || (!leftHead && dashes >= 3) {
			style = edgeSolid
			matched = true
		}
	case (anyStyle || reqStyle == edgeThick) && pos+2 <= len(s) && s[pos] == '=' && s[pos+1] == '=':
		startEq := pos
		for pos < len(s) && s[pos] == '=' {
			pos++
		}
		eqs := pos - startEq
		rightHead := pos < len(s) && s[pos] == '>'
		if rightHead || (!leftHead && eqs >= 3) {
			style = edgeThick
			matched = true
		}
	}
	if !matched {
		return 0, 0, 0, false
	}

	rightHead := false
	if pos < len(s) && s[pos] == '>' {
		rightHead = true
		pos++
	}
	switch {
	case leftHead && rightHead:
		arrow = arrowBidir
	case !leftHead && rightHead:
		arrow = arrowForward
	case !leftHead && !rightHead:
		arrow = arrowNone
	default:
		// Left '<' without matching '>' is not a valid flowchart link operator.
		return 0, 0, 0, false
	}
	return pos, style, arrow, true
}

func matchEdgeAt(s string, i int, st *edgeScanState) (parsedEdgeOp, bool) {
	pos := i
	leftHead := false
	if pos < len(s) && s[pos] == '<' {
		leftHead = true
		pos++
	}

	// 1. Unified inline-labeled links:
	//    -- label --> / ----> / ---, <-- label --> / ---->
	//    -. label .-> / ..-> / .-,  <-. label .-> / ..->
	//    == label ==> / ===> / ===, <== label ==> / ===>
	// Scan forward to the EARLIEST valid stroke+head terminator of the same
	// style so chained links never swallow intermediate nodes.
	if pos+3 <= len(s) && s[pos+2] == ' ' {
		var (
			inlineStyle edgeStyle
			isInline    bool
		)
		switch s[pos : pos+2] {
		case "--":
			inlineStyle, isInline = edgeSolid, true
		case "-.":
			inlineStyle, isInline = edgeDashed, true
		case "==":
			inlineStyle, isInline = edgeThick, true
		}
		if isInline {
			alreadyExhausted := st.noInlineTerm[inlineStyle] || (leftHead && st.noInlineBidirTerm[inlineStyle])
			if !alreadyExhausted {
				labelStart := pos + 3
				inQuote := byte(0)
				for k := labelStart; k < len(s); k++ {
					if advanceMermaidQuote(s, k, &inQuote) {
						continue
					}
					if s[k] != ' ' {
						continue
					}
					end, style, arrow, ok := matchLinkStrokeHead(s, k+1, leftHead, true, inlineStyle, false)
					if ok {
						label := unquoteLabel(strings.TrimSpace(s[labelStart:k]))
						if label != "" {
							return parsedEdgeOp{start: i, end: end, label: label, style: style, arrow: arrow}, true
						}
					}
				}
				if leftHead {
					st.noInlineBidirTerm[inlineStyle] = true
				} else {
					st.noInlineTerm[inlineStyle] = true
				}
			}
		}
	}

	// 2. Variable-length bare links using the same stroke/head scanner.
	end, style, arrow, ok := matchLinkStrokeHead(s, pos, leftHead, false, 0, true)
	if !ok {
		return parsedEdgeOp{}, false
	}

	label := ""
	// Support trailing |label| using quote-aware scanning so quoted pipes like
	// A -->|"read | write"| B never split inside the quoted label.
	if !st.noPipe {
		after := strings.TrimLeft(s[end:], " ")
		if strings.HasPrefix(after, "|") {
			if closePipe := indexUnquoted(after[1:], "|"); closePipe >= 0 {
				label = unquoteLabel(strings.TrimSpace(after[1 : 1+closePipe]))
				ws := len(s[end:]) - len(after)
				end += ws + closePipe + 2
			} else {
				st.noPipe = true
			}
		}
	}
	return parsedEdgeOp{start: i, end: end, label: label, style: style, arrow: arrow}, true
}

func stripNodeClassSuffix(token string) string {
	inQuote := byte(0)
	depth := 0
	for i := 0; i < len(token); i++ {
		if advanceMermaidQuote(token, i, &inQuote) {
			continue
		}
		switch token[i] {
		case '[', '(', '{':
			depth++
		case ']', ')', '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 && strings.HasPrefix(token[i:], ":::") {
				return strings.TrimSpace(token[:i])
			}
		}
	}
	return token
}

func registerNodeToken(g *mermaidGraph, token, curSub string, standalone bool) *mermaidNode {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	// Strip optional class annotation :::className only outside node shape & quotes.
	token = stripNodeClassSuffix(token)
	if token == "" {
		return nil
	}

	openIdx := strings.IndexAny(token, "[({")
	if openIdx <= 0 {
		// Bare node ID (take first token if spaces).
		id := firstWord(token)
		return g.ensureNode(id, id, shapeRect, false, curSub, standalone)
	}
	id := strings.TrimSpace(token[:openIdx])
	shapePart := strings.TrimSpace(token[openIdx:])
	label, shape := extractNodeShape(shapePart)
	return g.ensureNode(id, label, shape, true, curSub, true)
}

func extractNodeShape(s string) (string, nodeShape) {
	type delimSpec struct {
		open, close string
		shape       nodeShape
	}
	specs := []delimSpec{
		{"(((", ")))", shapeCircle},
		{"((", "))", shapeCircle},
		{"([", "])", shapeStadium},
		{"[(", ")]", shapeDB},
		{"[[", "]]", shapeSubroutine},
		{"{{", "}}", shapeDiamond},
		{"[/", "/]", shapeRect},
		{"[\\", "\\]", shapeRect},
		{"[", "]", shapeRect},
		{"(", ")", shapeRound},
		{"{", "}", shapeDiamond},
	}
	for _, sp := range specs {
		if strings.HasPrefix(s, sp.open) && strings.HasSuffix(s, sp.close) && len(s) >= len(sp.open)+len(sp.close) {
			inner := strings.TrimSpace(s[len(sp.open) : len(s)-len(sp.close)])
			return unquoteLabel(inner), sp.shape
		}
	}
	return unquoteLabel(s), shapeRect
}

func unquoteLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	s = strings.ReplaceAll(s, "<br/>", " / ")
	s = strings.ReplaceAll(s, "<br>", " / ")
	s = strings.ReplaceAll(s, "<br />", " / ")
	return strings.TrimSpace(s)
}

// --- Cycle-safe Topological Layering & Rendering ---

func assignGraphLayers(g *mermaidGraph) (layers [][]*mermaidNode, nodeLayer map[string]int) {
	adj := make(map[string][]*mermaidEdge, len(g.nodes))
	inDeg := make(map[string]int, len(g.nodes))
	for _, e := range g.edges {
		if e.from == e.to {
			e.isBack = true
			continue
		}
		adj[e.from] = append(adj[e.from], e)
		inDeg[e.to]++
	}

	// DFS to mark back-edges so cycles never cause infinite loops.
	color := make(map[string]uint8, len(g.nodes)) // 0=unvisited, 1=visiting, 2=done
	var dfs func(id string)
	dfs = func(id string) {
		color[id] = 1
		for _, e := range adj[id] {
			switch color[e.to] {
			case 1:
				e.isBack = true
			case 0:
				dfs(e.to)
			}
		}
		color[id] = 2
	}
	// Prefer starting from natural roots (inDeg == 0) in declaration order.
	for _, n := range g.nodes {
		if inDeg[n.id] == 0 && color[n.id] == 0 {
			dfs(n.id)
		}
	}
	for _, n := range g.nodes {
		if color[n.id] == 0 {
			dfs(n.id)
		}
	}

	// Compute topological longest-path layer on DAG edges.
	dagIn := make(map[string]int, len(g.nodes))
	dagAdj := make(map[string][]string, len(g.nodes))
	for _, e := range g.edges {
		if e.isBack {
			continue
		}
		dagAdj[e.from] = append(dagAdj[e.from], e.to)
		dagIn[e.to]++
	}

	nodeLayer = make(map[string]int, len(g.nodes))
	var queue []string
	for _, n := range g.nodes {
		nodeLayer[n.id] = 0
		if dagIn[n.id] == 0 {
			queue = append(queue, n.id)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range dagAdj[cur] {
			if nodeLayer[cur]+1 > nodeLayer[next] {
				nodeLayer[next] = nodeLayer[cur] + 1
			}
			dagIn[next]--
			if dagIn[next] == 0 {
				queue = append(queue, next)
			}
		}
	}

	maxLayer := 0
	for _, n := range g.nodes {
		if l := nodeLayer[n.id]; l > maxLayer {
			maxLayer = l
		}
	}
	if g.dir == "BT" || g.dir == "RL" {
		for _, n := range g.nodes {
			nodeLayer[n.id] = maxLayer - nodeLayer[n.id]
		}
	}

	layers = make([][]*mermaidNode, maxLayer+1)
	for _, n := range g.nodes {
		l := nodeLayer[n.id]
		layers[l] = append(layers[l], n)
	}
	return layers, nodeLayer
}

func renderMermaidGraph(g *mermaidGraph, width, budget int) ([]string, bool) {
	layers, nodeLayer := assignGraphLayers(g)
	// Try horizontal layout for LR/RL when there are no subgraphs and it fits comfortably.
	if (g.dir == "LR" || g.dir == "RL") && len(g.subgraphs) == 0 && len(layers) > 1 {
		if horiz, overflow, ok := tryRenderHorizontalGraph(g, layers, nodeLayer, width, budget); ok {
			return horiz, overflow
		}
	}
	return renderVerticalGraph(g, layers, nodeLayer, width, budget)
}

func renderNodeBox(n *mermaidNode, maxW, maxLines int) ([]string, bool) {
	maxW = max(6, maxW)
	if n.shape == shapeStart {
		return []string{mdDiagramNode.Render("● " + clipMermaidText(n.label, maxW-2))}, false
	}
	if n.shape == shapeEnd {
		return []string{mdDiagramNode.Render("◎ " + clipMermaidText(n.label, maxW-2))}, false
	}

	innerMax := max(2, maxW-4)
	contentBudget := max(1, maxLines-2)
	if maxLines <= 0 {
		contentBudget = maxMermaidRenderedLines
	}
	wrapped, overflow := wrapMermaidBounded(n.label, innerMax, contentBudget)
	textW := 0
	for _, line := range wrapped {
		textW = max(textW, ansi.StringWidth(line))
	}
	boxInner := textW + 2

	tl, tr, bl, br, h, v := "┌", "┐", "└", "┘", "─", "│"
	switch n.shape {
	case shapeRound, shapeStadium:
		tl, tr, bl, br = "╭", "╮", "╰", "╯"
	case shapeDiamond:
		tl, tr, bl, br = "╭", "╮", "╰", "╯"
		// Prefix label indicator on first line when space allows.
		if len(wrapped) == 1 && textW+2 <= innerMax {
			wrapped[0] = "◇ " + wrapped[0]
			textW = ansi.StringWidth(wrapped[0])
			boxInner = textW + 2
		}
	case shapeDB:
		tl, tr, bl, br, h = "╭", "╮", "╰", "╯", "═"
	case shapeCircle:
		tl, tr, bl, br = "╭", "╮", "╰", "╯"
		v = "│"
		if len(wrapped) == 1 && textW+2 <= innerMax {
			wrapped[0] = "○ " + wrapped[0]
			textW = ansi.StringWidth(wrapped[0])
			boxInner = textW + 2
		}
	case shapeSubroutine:
		tl, tr, bl, br, h, v = "╔", "╗", "╚", "╝", "═", "║"
	}

	top := mdDiagramNode.Render(tl + strings.Repeat(h, boxInner) + tr)
	bot := mdDiagramNode.Render(bl + strings.Repeat(h, boxInner) + br)
	lines := make([]string, 0, len(wrapped)+2)
	lines = append(lines, top)
	for _, line := range wrapped {
		pad := max(0, textW-ansi.StringWidth(line))
		leftPad := pad / 2
		rightPad := pad - leftPad
		lines = append(lines, mdDiagramNode.Render(v)+" "+strings.Repeat(" ", leftPad)+mdDiagramNode.Render(line)+strings.Repeat(" ", rightPad)+" "+mdDiagramNode.Render(v))
	}
	lines = append(lines, bot)
	return lines, overflow
}

func tryRenderHorizontalGraph(g *mermaidGraph, layers [][]*mermaidNode, nodeLayer map[string]int, width, budget int) ([]string, bool, bool) {
	// Only render horizontal when each layer has a manageable number of nodes.
	colBoxes := make([][][]string, len(layers))
	colWidths := make([]int, len(layers))
	gapWidths := make([]int, len(layers)-1)

	for li, layer := range layers {
		if len(layer) > 3 {
			return nil, false, false
		}
		colBoxes[li] = make([][]string, len(layer))
		for ni, node := range layer {
			box, overflow := renderNodeBox(node, max(12, width/len(layers)), budget)
			if overflow {
				return nil, false, false
			}
			colBoxes[li][ni] = box
			colWidths[li] = max(colWidths[li], ansi.StringWidth(box[0]))
		}
	}

	// Compute connector labels between adjacent layers. Normalize RL reversed
	// layers and ONLY draw an inline connector for a real singleton edge; pad
	// non-singleton or empty gaps with spaces so we never invent arrows.
	gapHasInline := make([]bool, len(layers)-1)
	gapLabels := make([]string, len(layers)-1)
	gapStyles := make([]edgeStyle, len(layers)-1)
	gapArrowsKind := make([]edgeArrow, len(layers)-1)
	gapEdges := make([][]*mermaidEdge, len(layers)-1)
	var extraEdges []*mermaidEdge
	reverse := g.dir == "RL"
	for _, e := range g.edges {
		fl, tl := nodeLayer[e.from], nodeLayer[e.to]
		if !e.isBack && !reverse && tl == fl+1 {
			gapEdges[fl] = append(gapEdges[fl], e)
		} else if !e.isBack && reverse && tl == fl-1 {
			gapEdges[tl] = append(gapEdges[tl], e)
		} else {
			extraEdges = append(extraEdges, e)
		}
	}
	for li, edges := range gapEdges {
		if len(edges) == 1 && len(layers[li]) == 1 && len(layers[li+1]) == 1 {
			gapHasInline[li] = true
			gapLabels[li] = clipMermaidText(edges[0].label, max(8, width/2))
			gapStyles[li] = edges[0].style
			gapArrowsKind[li] = edges[0].arrow
		} else if len(edges) > 0 {
			extraEdges = append(extraEdges, edges...)
		}
	}

	// Render each horizontal gap connector once and measure its exact width
	// so layout budget and rendered columns share a Single Source of Truth.
	gapArrows := make([]string, len(layers)-1)
	totalW := 0
	for li, w := range colWidths {
		totalW += w
		if li < len(gapWidths) {
			if gapHasInline[li] {
				minW := 5
				if gapArrowsKind[li] == arrowBidir {
					minW = 6
				}
				gapArrows[li] = renderHorizArrow(gapLabels[li], gapStyles[li], gapArrowsKind[li], minW, reverse)
			} else {
				gapArrows[li] = "   "
			}
			gw := ansi.StringWidth(gapArrows[li])
			gapWidths[li] = gw
			totalW += gw
		}
	}
	if totalW > width {
		return nil, false, false
	}

	// Stack each column vertically into a single block of equal height.
	colLines := make([][]string, len(layers))
	maxH := 0
	for li := range layers {
		var stacked []string
		for ni, box := range colBoxes[li] {
			if ni > 0 {
				stacked = append(stacked, strings.Repeat(" ", colWidths[li]))
			}
			for _, bl := range box {
				pad := max(0, colWidths[li]-ansi.StringWidth(bl))
				stacked = append(stacked, bl+strings.Repeat(" ", pad))
			}
		}
		colLines[li] = stacked
		maxH = max(maxH, len(stacked))
	}
	// Vertically center shorter columns.
	for li := range colLines {
		padTop := (maxH - len(colLines[li])) / 2
		padded := make([]string, maxH)
		blank := strings.Repeat(" ", colWidths[li])
		for r := 0; r < maxH; r++ {
			srcIdx := r - padTop
			if srcIdx >= 0 && srcIdx < len(colLines[li]) {
				padded[r] = colLines[li][srcIdx]
			} else {
				padded[r] = blank
			}
		}
		colLines[li] = padded
	}

	midRow := maxH / 2
	out := &mermaidOut{budget: budget}
	for r := 0; r < maxH; r++ {
		var row strings.Builder
		for li := range layers {
			row.WriteString(colLines[li][r])
			if li < len(gapWidths) {
				if r == midRow && gapHasInline[li] {
					row.WriteString(gapArrows[li])
				} else {
					row.WriteString(strings.Repeat(" ", gapWidths[li]))
				}
			}
		}
		if !out.add(row.String()) {
			return out.lines, true, true
		}
	}

	// Emit any non-adjacent, multi-edge, multi-branch, or cycle edges concisely underneath.
	for _, e := range extraEdges {
		if out.full() {
			out.overflow = true
			return out.lines, true, true
		}
		elLines, ov := formatEdgeSummary(g, e, width, out.remaining())
		for _, el := range elLines {
			if !out.add(el) {
				return out.lines, true, true
			}
		}
		if ov {
			out.overflow = true
			return out.lines, true, true
		}
	}
	return out.lines, out.overflow, true
}

func renderHorizArrow(label string, style edgeStyle, arrow edgeArrow, width int, reverse bool) string {
	ch := "─"
	switch style {
	case edgeDashed:
		ch = "┄"
	case edgeThick:
		ch = "═"
	}
	if arrow == arrowBidir {
		if label == "" {
			stem := strings.Repeat(ch, max(1, width-4))
			return mdDiagramEdge.Render(" ◀" + stem + "▶ ")
		}
		return mdDiagramEdge.Render(" ◀" + ch + " " + label + " " + ch + "▶ ")
	}
	if arrow == arrowNone {
		if label == "" {
			stem := strings.Repeat(ch, max(1, width-2))
			return mdDiagramEdge.Render(" " + stem + " ")
		}
		return mdDiagramEdge.Render(" " + ch + " " + label + " " + ch + " ")
	}
	head := "▶"
	if reverse {
		head = "◀"
	}
	if label == "" {
		stem := strings.Repeat(ch, max(1, width-3))
		if reverse {
			return mdDiagramEdge.Render(" " + head + stem + " ")
		}
		return mdDiagramEdge.Render(" " + stem + head + " ")
	}
	if reverse {
		return mdDiagramEdge.Render(" " + head + ch + " " + label + " " + ch + " ")
	}
	return mdDiagramEdge.Render(" " + ch + " " + label + " " + ch + head + " ")
}

func renderVerticalGraph(g *mermaidGraph, layers [][]*mermaidNode, nodeLayer map[string]int, width, budget int) ([]string, bool) {
	out := &mermaidOut{budget: budget}
	// Track subgraph headers rendered so grouped nodes appear cleanly inside a container banner.
	activeSub := ""
	closeSub := func() bool {
		if activeSub == "" {
			return true
		}
		activeSub = ""
		return out.add(mdDiagramFrame.Render("╰" + strings.Repeat("─", max(2, width-2)) + "╯"))
	}
	openSub := func(subID string) bool {
		if subID == activeSub {
			return true
		}
		if !closeSub() {
			return false
		}
		if subID == "" {
			return true
		}
		title := g.subgraphTitle(subID)
		head := "╭─ " + clipMermaidText(title, max(4, width-5)) + " "
		fill := max(0, width-ansi.StringWidth(head)-1)
		activeSub = subID
		return out.add(mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"╮", width)))
	}

	wrapInSub := func(line string) string {
		if activeSub == "" || width < 8 {
			return line
		}
		inner := width - 4
		clamped := clampRenderedLine(line, inner)
		pad := max(0, inner-ansi.StringWidth(clamped))
		return mdDiagramFrame.Render("│ ") + clamped + strings.Repeat(" ", pad) + mdDiagramFrame.Render(" │")
	}

	// Pre-index outgoing edges by source layer once (O(L + E) instead of O(L * E)).
	directByLayer := make([][]*mermaidEdge, len(layers))
	sideByLayer := make([][]*mermaidEdge, len(layers))
	for _, e := range g.edges {
		fl, okFrom := nodeLayer[e.from]
		tl, okTo := nodeLayer[e.to]
		if !okFrom || !okTo || fl < 0 || fl >= len(layers) {
			continue
		}
		if !e.isBack && tl == fl+1 {
			directByLayer[fl] = append(directByLayer[fl], e)
		} else {
			sideByLayer[fl] = append(sideByLayer[fl], e)
		}
	}

	renderNodeGroup := func(nodes []*mermaidNode, avail int) (center int, ok bool) {
		gap := 2
		perNodeMax := avail
		if len(nodes) > 1 {
			perNodeMax = max(10, (avail-gap*(len(nodes)-1))/len(nodes))
		}
		boxes := make([][]string, len(nodes))
		totalW := 0
		boxOverflow := false
		for ni, node := range nodes {
			var ov bool
			boxes[ni], ov = renderNodeBox(node, perNodeMax, out.remaining())
			if ov {
				boxOverflow = true
			}
			if ni > 0 {
				totalW += gap
			}
			totalW += ansi.StringWidth(boxes[ni][0])
		}
		if totalW <= avail {
			maxH := 0
			for _, b := range boxes {
				maxH = max(maxH, len(b))
			}
			leftMargin := max(0, (avail-totalW)/2)
			center = leftMargin + totalW/2
			for r := 0; r < maxH; r++ {
				var row strings.Builder
				row.WriteString(strings.Repeat(" ", leftMargin))
				for ni, b := range boxes {
					if ni > 0 {
						row.WriteString(strings.Repeat(" ", gap))
					}
					bw := ansi.StringWidth(b[0])
					if r < len(b) {
						row.WriteString(b[r])
					} else {
						row.WriteString(strings.Repeat(" ", bw))
					}
				}
				if !out.add(wrapInSub(row.String())) {
					return center, false
				}
			}
			if boxOverflow {
				out.overflow = true
				return center, false
			}
			return center, true
		}
		center = min(4, avail/2)
		for ni, node := range nodes {
			if ni > 0 {
				if !out.add(wrapInSub("")) {
					return center, false
				}
			}
			nodeBox, ov := renderNodeBox(node, avail, out.remaining())
			for _, line := range nodeBox {
				if !out.add(wrapInSub(line)) {
					return center, false
				}
			}
			if ov {
				out.overflow = true
				return center, false
			}
		}
		return center, true
	}

	layerCenter := make([]int, len(layers))
	for li, layer := range layers {
		if out.full() {
			out.overflow = true
			return out.lines, true
		}
		// Partition this layer into subgraph groups so subgraph banners are
		// preserved even when a layer mixes inner and outer nodes.
		type subGroup struct {
			sub   string
			nodes []*mermaidNode
		}
		var groups []subGroup
		groupIdx := make(map[string]int)
		for _, n := range layer {
			if idx, ok := groupIdx[n.subgraph]; ok {
				groups[idx].nodes = append(groups[idx].nodes, n)
			} else {
				groupIdx[n.subgraph] = len(groups)
				groups = append(groups, subGroup{sub: n.subgraph, nodes: []*mermaidNode{n}})
			}
		}
		if len(groups) > 1 {
			// Keep currently active subgraph first to avoid closing/reopening,
			// and place any subgraph continuing into the next layer last so its
			// banner can stay open across layers.
			if idx, ok := groupIdx[activeSub]; ok && idx > 0 {
				groups[0], groups[idx] = groups[idx], groups[0]
			}
			if li+1 < len(layers) {
				nextSubs := make(map[string]bool)
				for _, n := range layers[li+1] {
					if n.subgraph != "" {
						nextSubs[n.subgraph] = true
					}
				}
				for i := len(groups) - 2; i >= 0; i-- {
					if nextSubs[groups[i].sub] && !nextSubs[groups[len(groups)-1].sub] {
						groups[i], groups[len(groups)-1] = groups[len(groups)-1], groups[i]
						break
					}
				}
			}
		}

		edgeScope := func(e *mermaidEdge) string {
			fn, tn := g.nodeMap[e.from], g.nodeMap[e.to]
			if fn != nil && tn != nil && fn.subgraph != "" && fn.subgraph == tn.subgraph {
				return fn.subgraph
			}
			return ""
		}

		directEdges := directByLayer[li]
		sideEdges := sideByLayer[li]
		emittedDirect := make([]bool, len(directEdges))
		emittedSide := make([]bool, len(sideEdges))

		emitDirectConnector := func(e *mermaidEdge, center, connAvail int) bool {
			cx := min(center, max(0, connAvail-1))
			stem := "│"
			switch e.style {
			case edgeDashed:
				stem = "┆"
			case edgeThick:
				stem = "║"
			}
			pad := strings.Repeat(" ", cx)
			if e.arrow == arrowBidir {
				if !out.add(wrapInSub(pad + mdDiagramEdge.Render("▲"))) {
					return false
				}
			}
			if e.label != "" {
				lbl := clipMermaidText(e.label, max(4, connAvail-cx-2))
				if !out.add(wrapInSub(pad + mdDiagramEdge.Render(stem+" "+lbl))) {
					return false
				}
			} else {
				if !out.add(wrapInSub(pad + mdDiagramEdge.Render(stem))) {
					return false
				}
			}
			head := "▼"
			if e.arrow == arrowNone {
				head = stem
			}
			return out.add(wrapInSub(pad + mdDiagramEdge.Render(head)))
		}

		emitEdgeSummary := func(e *mermaidEdge, connAvail int) bool {
			if out.full() {
				out.overflow = true
				return false
			}
			elLines, ov := formatEdgeSummary(g, e, connAvail, out.remaining())
			for _, el := range elLines {
				if !out.add(wrapInSub(el)) {
					return false
				}
			}
			if ov {
				out.overflow = true
				return false
			}
			return true
		}

		// Render each subgraph group and immediately emit any edges scoped
		// strictly inside that group (including outer self/back/skip edges when
		// grp.sub == "") so outer edges NEVER leak inside a subgraph frame.
		for _, grp := range groups {
			if !openSub(grp.sub) {
				return out.lines, true
			}
			avail := width
			if activeSub != "" && width >= 8 {
				avail = width - 4
			}
			center, ok := renderNodeGroup(grp.nodes, avail)
			layerCenter[li] = center
			if !ok {
				return out.lines, true
			}

			var grpDirectIdx []int
			for idx, e := range directEdges {
				if !emittedDirect[idx] && edgeScope(e) == grp.sub {
					if grp.sub != "" {
						grpDirectIdx = append(grpDirectIdx, idx)
					}
				}
			}
			if len(grpDirectIdx) == 1 && len(layer) == 1 && li+1 < len(layers) && len(layers[li+1]) == 1 && len(directEdges) == 1 {
				emittedDirect[grpDirectIdx[0]] = true
				if !emitDirectConnector(directEdges[grpDirectIdx[0]], center, avail) {
					return out.lines, true
				}
			} else {
				for _, idx := range grpDirectIdx {
					emittedDirect[idx] = true
					if !emitEdgeSummary(directEdges[idx], avail) {
						return out.lines, true
					}
				}
			}
			for idx, e := range sideEdges {
				if emittedSide[idx] || edgeScope(e) != grp.sub {
					continue
				}
				if grp.sub == "" {
					fn := g.nodeMap[e.from]
					if fn != nil && fn.subgraph != "" {
						continue
					}
				}
				emittedSide[idx] = true
				if !emitEdgeSummary(e, avail) {
					return out.lines, true
				}
			}
		}

		// Collect any remaining outer or cross-subgraph edges for this layer.
		var remDirect, remSide []*mermaidEdge
		for idx, e := range directEdges {
			if !emittedDirect[idx] {
				remDirect = append(remDirect, e)
			}
		}
		for idx, e := range sideEdges {
			if !emittedSide[idx] {
				remSide = append(remSide, e)
			}
		}

		// Close activeSub before emitting any outer/cross-subgraph edges or
		// when the next layer has no nodes in activeSub.
		if activeSub != "" {
			nextHasActive := false
			if li+1 < len(layers) {
				for _, n := range layers[li+1] {
					if n.subgraph == activeSub {
						nextHasActive = true
						break
					}
				}
			}
			if !nextHasActive || len(remDirect) > 0 || len(remSide) > 0 {
				if !closeSub() {
					return out.lines, true
				}
			}
		}

		connAvail := width
		if activeSub != "" && width >= 8 {
			connAvail = width - 4
		}
		if len(remDirect) == 1 && len(directEdges) == 1 && len(layer) == 1 && li+1 < len(layers) && len(layers[li+1]) == 1 {
			if !emitDirectConnector(remDirect[0], layerCenter[li], connAvail) {
				return out.lines, true
			}
		} else {
			for _, e := range remDirect {
				if !emitEdgeSummary(e, connAvail) {
					return out.lines, true
				}
			}
		}
		for _, e := range remSide {
			if !emitEdgeSummary(e, connAvail) {
				return out.lines, true
			}
		}
	}
	closeSub()
	return out.lines, out.overflow
}

func formatEdgeSummary(g *mermaidGraph, e *mermaidEdge, width, maxLines int) ([]string, bool) {
	labelCap := min(max(16, width), 120)
	srcLabel := e.from
	if n := g.nodeMap[e.from]; n != nil {
		srcLabel = n.label
	}
	srcLabel = clipMermaidText(srcLabel, labelCap)
	dstLabel := e.to
	if n := g.nodeMap[e.to]; n != nil {
		dstLabel = n.label
	}
	dstLabel = clipMermaidText(dstLabel, labelCap)
	ch := "─"
	switch e.style {
	case edgeDashed:
		ch = "┄"
	case edgeThick:
		ch = "═"
	}
	var op string
	switch e.arrow {
	case arrowBidir:
		op = "◀" + ch + "▶"
	case arrowNone:
		op = ch + ch + ch
	default:
		op = ch + ch + "▶"
	}
	prefix := "  "
	if e.isBack {
		prefix = "  ↩ "
	}
	var line string
	if e.label != "" {
		edgeLbl := clipMermaidText(e.label, labelCap)
		line = fmt.Sprintf("%s%s %s %s (%s)", prefix, srcLabel, op, dstLabel, edgeLbl)
	} else {
		line = fmt.Sprintf("%s%s %s %s", prefix, srcLabel, op, dstLabel)
	}
	wrapped, overflow := wrapMermaidBounded(line, max(4, width), maxLines)
	for i, part := range wrapped {
		wrapped[i] = mdDiagramEdge.Render(part)
	}
	return wrapped, overflow
}

// --- Sequence Diagram ---

type seqParticipant struct {
	id    string
	label string
	actor bool
}

type seqEventKind uint8

const (
	seqMsg seqEventKind = iota
	seqNote
	seqBlockStart
	seqBlockMid
	seqBlockEnd
)

type seqEvent struct {
	kind   seqEventKind
	from   string
	to     string
	text   string
	dashed bool
	cross  bool
	tag    string // alt, else, opt, loop, par, Note
}

type sequenceDiagram struct {
	participants []*seqParticipant
	partMap      map[string]*seqParticipant
	events       []seqEvent
	overflow     bool
}

func (sd *sequenceDiagram) ensureParticipant(id, label string, actor, explicit bool) *seqParticipant {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if p, ok := sd.partMap[id]; ok {
		if explicit && label != "" {
			p.label = label
		}
		if actor {
			p.actor = true
		}
		return p
	}
	if len(sd.participants) >= maxMermaidNodes {
		sd.overflow = true
		return nil
	}
	if label == "" {
		label = id
	}
	p := &seqParticipant{id: id, label: label, actor: actor}
	sd.partMap[id] = p
	sd.participants = append(sd.participants, p)
	return p
}

func (sd *sequenceDiagram) addEvent(ev seqEvent) bool {
	if len(sd.events) >= maxMermaidEvents {
		sd.overflow = true
		return false
	}
	sd.events = append(sd.events, ev)
	return true
}

func parseSequenceDiagram(lines []string) *sequenceDiagram {
	sd := &sequenceDiagram{partMap: make(map[string]*seqParticipant)}
	for _, raw := range lines {
		if sd.overflow {
			return sd
		}
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		// participant / actor declarations.
		if hasPrefixFoldASCII(t, "participant ") || hasPrefixFoldASCII(t, "actor ") {
			isActor := hasPrefixFoldASCII(t, "actor ")
			rest := strings.TrimSpace(t[strings.IndexByte(t, ' ')+1:])
			id, alias := rest, rest
			if idx := indexFoldASCIIUnquoted(rest, " as "); idx > 0 {
				id = strings.TrimSpace(rest[:idx])
				alias = strings.TrimSpace(rest[idx+4:])
			}
			sd.ensureParticipant(id, unquoteLabel(alias), isActor, true)
			continue
		}
		// Block frames: alt / opt / loop / par / critical / rect / else / and / option / end
		if strings.EqualFold(t, "end") {
			sd.addEvent(seqEvent{kind: seqBlockEnd})
			continue
		}
		if matched := matchSeqBlock(t, []string{"alt", "opt", "loop", "par", "critical", "rect"}); matched != nil {
			sd.addEvent(seqEvent{kind: seqBlockStart, tag: matched[0], text: matched[1]})
			continue
		}
		if matched := matchSeqBlock(t, []string{"else", "and", "option"}); matched != nil {
			sd.addEvent(seqEvent{kind: seqBlockMid, tag: matched[0], text: matched[1]})
			continue
		}
		// Note left/right/over
		if hasPrefixFoldASCII(t, "note ") {
			if ev, ok := parseSeqNote(sd, t); ok {
				sd.addEvent(ev)
				continue
			}
		}
		// Message arrow: From ->> To: Text
		if ev, ok := parseSeqMessage(sd, t); ok {
			sd.addEvent(ev)
		}
	}
	return sd
}

func matchSeqBlock(line string, keywords []string) []string {
	for _, kw := range keywords {
		if strings.EqualFold(line, kw) {
			return []string{kw, ""}
		}
		if hasPrefixFoldASCII(line, kw+" ") {
			return []string{kw, strings.TrimSpace(line[len(kw)+1:])}
		}
	}
	return nil
}

func parseSeqNote(sd *sequenceDiagram, line string) (seqEvent, bool) {
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return seqEvent{}, false
	}
	header := strings.TrimSpace(line[:colon])
	text := strings.TrimSpace(line[colon+1:])
	var target string
	switch {
	case hasPrefixFoldASCII(header, "note over "):
		target = strings.TrimSpace(header[len("note over "):])
	case hasPrefixFoldASCII(header, "note left of "):
		target = strings.TrimSpace(header[len("note left of "):])
	case hasPrefixFoldASCII(header, "note right of "):
		target = strings.TrimSpace(header[len("note right of "):])
	default:
		return seqEvent{}, false
	}
	parts := strings.Split(target, ",")
	from := strings.TrimSpace(parts[0])
	to := from
	if len(parts) > 1 {
		to = strings.TrimSpace(parts[len(parts)-1])
	}
	sd.ensureParticipant(from, "", false, false)
	sd.ensureParticipant(to, "", false, false)
	return seqEvent{kind: seqNote, from: from, to: to, text: text, tag: "Note"}, true
}

func parseSeqMessage(sd *sequenceDiagram, line string) (seqEvent, bool) {
	// Split at the first colon before matching arrows so arrow-like tokens
	// inside the message text never hijack the real sender->receiver operator.
	header, text := line, ""
	if colon := strings.IndexByte(line, ':'); colon >= 0 {
		header = line[:colon]
		text = strings.TrimSpace(line[colon+1:])
	}
	// Strip any Mermaid comment (%%...) from the header before scanning arrows
	// so directive comments like `autonumber %% A->>B: example` stay ignored.
	if cmt := strings.Index(header, "%%"); cmt >= 0 {
		header = header[:cmt]
	}

	type arrowSpec struct {
		token  string
		dashed bool
		cross  bool
	}
	specs := []arrowSpec{
		{"-->>", true, false},
		{"->>", false, false},
		{"--x", true, true},
		{"-x", false, true},
		{"--)", true, false},
		{"-)", false, false},
		{"-->", true, false},
		{"->", false, false},
	}
	bestIdx := -1
	var bestSpec arrowSpec
	for _, sp := range specs {
		idx := strings.Index(header, sp.token)
		if idx <= 0 {
			continue
		}
		if bestIdx < 0 || idx < bestIdx || (idx == bestIdx && len(sp.token) > len(bestSpec.token)) {
			bestIdx = idx
			bestSpec = sp
		}
	}
	if bestIdx <= 0 {
		return seqEvent{}, false
	}
	from := strings.TrimSpace(header[:bestIdx])
	rest := header[bestIdx+len(bestSpec.token):]
	// Strip optional activation +/- prefix.
	if strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-") {
		rest = rest[1:]
	}
	to := strings.TrimSpace(rest)
	if from == "" || to == "" {
		return seqEvent{}, false
	}
	sd.ensureParticipant(from, "", false, false)
	sd.ensureParticipant(to, "", false, false)
	return seqEvent{kind: seqMsg, from: from, to: to, text: text, dashed: bestSpec.dashed, cross: bestSpec.cross}, true
}

func renderSequenceDiagram(sd *sequenceDiagram, width, budget int) ([]string, bool) {
	n := len(sd.participants)
	if n == 0 {
		return []string{muted.Render("(empty sequence diagram)")}, false
	}
	// Decide between wide lifeline layout and narrow structured timeline.
	colW := width / n
	if n <= 6 && colW >= 14 {
		return renderSequenceLifelines(sd, width, colW, budget)
	}
	return renderSequenceCompact(sd, width, budget)
}

func renderSequenceLifelines(sd *sequenceDiagram, width, colW, budget int) ([]string, bool) {
	n := len(sd.participants)
	idxMap := make(map[string]int, n)
	centers := make([]int, n)
	for i, p := range sd.participants {
		idxMap[p.id] = i
		centers[i] = i*colW + colW/2
	}

	// Render participant header row.
	var topRow, midRow, botRow strings.Builder
	for i, p := range sd.participants {
		boxMax := max(6, colW-2)
		lbl := clipMermaidText(p.label, max(2, boxMax-4))
		innerW := ansi.StringWidth(lbl) + 2
		boxW := innerW + 2
		leftPad := max(0, (colW-boxW)/2)
		rightPad := max(0, colW-boxW-leftPad)
		topRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("┌"+strings.Repeat("─", innerW)+"┐") + strings.Repeat(" ", rightPad))
		midRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("│ "+lbl+" │") + strings.Repeat(" ", rightPad))
		botRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("└"+strings.Repeat("─", innerW)+"┘") + strings.Repeat(" ", rightPad))
		centers[i] = i*colW + leftPad + boxW/2
	}

	lifelineRow := func() []string {
		buf := make([]string, width)
		for i := range buf {
			buf[i] = " "
		}
		for _, c := range centers {
			if c >= 0 && c < width {
				buf[c] = "│"
			}
		}
		return buf
	}

	placeString := func(buf []string, start int, s string) {
		col := start
		state := -1
		for rest := s; len(rest) > 0; {
			var cluster string
			var w int
			cluster, rest, w, state = ansi.FirstGraphemeCluster(rest, state)
			if w <= 0 {
				if col > start && col-1 < len(buf) {
					for prev := col - 1; prev >= start; prev-- {
						if buf[prev] != "" {
							buf[prev] += cluster
							break
						}
					}
				}
				continue
			}
			if col < 0 || col+w > len(buf) {
				break
			}
			buf[col] = cluster
			for k := 1; k < w; k++ {
				buf[col+k] = ""
			}
			col += w
		}
	}

	renderCells := func(buf []string) string {
		var b strings.Builder
		b.Grow(len(buf))
		for _, cell := range buf {
			b.WriteString(cell)
		}
		return b.String()
	}

	out := &mermaidOut{budget: budget}
	for _, hdr := range []string{topRow.String(), midRow.String(), botRow.String()} {
		if !out.add(hdr) {
			return out.lines, true
		}
	}
	for _, ev := range sd.events {
		if out.full() {
			out.overflow = true
			return out.lines, true
		}
		switch ev.kind {
		case seqBlockStart:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + clipMermaidText(ev.text, max(4, width-len(label)-6))
			}
			head := "┌─ " + label + " "
			fill := max(0, width-ansi.StringWidth(head)-1)
			if !out.add(mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"┐", width))) {
				return out.lines, true
			}

		case seqBlockMid:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + clipMermaidText(ev.text, max(4, width-len(label)-6))
			}
			head := "├─ " + label + " "
			fill := max(0, width-ansi.StringWidth(head)-1)
			if !out.add(mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"┤", width))) {
				return out.lines, true
			}

		case seqBlockEnd:
			if !out.add(mdDiagramFrame.Render("└" + strings.Repeat("─", max(0, width-2)) + "┘")) {
				return out.lines, true
			}

		case seqNote:
			fIdx, tIdx := idxMap[ev.from], idxMap[ev.to]
			leftC, rightC := centers[min(fIdx, tIdx)], centers[max(fIdx, tIdx)]
			note := "[Note: " + clipMermaidText(ev.text, max(4, width-8)) + "]"
			noteW := ansi.StringWidth(note)
			start := max(0, (leftC+rightC)/2-noteW/2)
			if start+noteW > width {
				start = max(0, width-noteW)
			}
			if !out.add(strings.Repeat(" ", start) + notice.Render(clampRenderedLine(note, width-start))) {
				return out.lines, true
			}

		case seqMsg:
			fIdx, tIdx := idxMap[ev.from], idxMap[ev.to]
			fc, tc := centers[fIdx], centers[tIdx]
			if fIdx == tIdx {
				// Self-call loop.
				buf1 := lifelineRow()
				if fc+2 < width {
					buf1[fc] = "├"
					buf1[fc+1] = "─"
					buf1[fc+2] = "┐"
				}
				line1 := renderCells(buf1)
				if ev.text != "" && fc+4 < width {
					avail := width - (fc + 4)
					line1 = renderCells(buf1[:fc+3]) + " " + mdDiagramEdge.Render(clipMermaidText(ev.text, avail))
				}
				buf2 := lifelineRow()
				if fc+2 < width {
					buf2[fc] = "◀"
					buf2[fc+1] = "─"
					buf2[fc+2] = "┘"
				}
				if !out.add(line1) || !out.add(renderCells(buf2)) {
					return out.lines, true
				}
				continue
			}

			leftC, rightC := min(fc, tc), max(fc, tc)
			span := max(2, rightC-leftC)
			if ev.text != "" {
				lblBuf := lifelineRow()
				lbl := clipMermaidText(ev.text, max(2, span-2))
				start := leftC + max(1, (span-ansi.StringWidth(lbl))/2)
				placeString(lblBuf, start, lbl)
				if !out.add(mdDiagramEdge.Render(renderCells(lblBuf))) {
					return out.lines, true
				}
			}
			arrowBuf := lifelineRow()
			stem := "─"
			if ev.dashed {
				stem = "┄"
			}
			for x := leftC + 1; x < rightC; x++ {
				arrowBuf[x] = stem
			}
			if fc < tc {
				arrowBuf[leftC] = "├"
				head := "▶"
				if ev.cross {
					head = "✕"
				}
				arrowBuf[rightC-1] = head
			} else {
				arrowBuf[rightC] = "┤"
				head := "◀"
				if ev.cross {
					head = "✕"
				}
				arrowBuf[leftC+1] = head
			}
			if !out.add(renderCells(arrowBuf)) {
				return out.lines, true
			}
		}
	}
	out.add(renderCells(lifelineRow()))
	return out.lines, out.overflow
}

func renderSequenceCompact(sd *sequenceDiagram, width, budget int) ([]string, bool) {
	aliasCap := min(max(12, width), 80)
	textCap := min(max(16, width*4), 512)
	names := make([]string, 0, len(sd.participants))
	for _, p := range sd.participants {
		names = append(names, clipMermaidText(p.label, aliasCap))
	}
	out := &mermaidOut{budget: budget}
	hdrParts, ov := wrapMermaidBounded("Participants: "+strings.Join(names, ", "), width, out.remaining())
	for _, part := range hdrParts {
		if !out.add(mdDiagramNode.Render(part)) {
			return out.lines, true
		}
	}
	if ov {
		return out.lines, true
	}
	nameOf := func(id string) string {
		if p := sd.partMap[id]; p != nil {
			return clipMermaidText(p.label, aliasCap)
		}
		return clipMermaidText(id, aliasCap)
	}
	indent := 0
	for _, ev := range sd.events {
		if out.full() {
			out.overflow = true
			return out.lines, true
		}
		pad := strings.Repeat("  ", min(indent, 3))
		switch ev.kind {
		case seqBlockStart:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + clipMermaidText(ev.text, textCap)
			}
			if !out.add(pad + mdDiagramFrame.Render("┌ "+label)) {
				return out.lines, true
			}
			indent++
		case seqBlockMid:
			cur := strings.Repeat("  ", max(0, min(indent-1, 3)))
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + clipMermaidText(ev.text, textCap)
			}
			if !out.add(cur + mdDiagramFrame.Render("├ "+label)) {
				return out.lines, true
			}
		case seqBlockEnd:
			indent = max(0, indent-1)
			cur := strings.Repeat("  ", min(indent, 3))
			if !out.add(cur + mdDiagramFrame.Render("└ end")) {
				return out.lines, true
			}
		case seqNote:
			target := nameOf(ev.from)
			if ev.to != "" && ev.to != ev.from {
				target += ", " + nameOf(ev.to)
			}
			line := fmt.Sprintf("%s[Note %s] %s", pad, target, clipMermaidText(ev.text, textCap))
			parts, cut := wrapMermaidBounded(line, width, out.remaining())
			for _, part := range parts {
				if !out.add(notice.Render(part)) {
					return out.lines, true
				}
			}
			if cut {
				return out.lines, true
			}
		case seqMsg:
			fromName := nameOf(ev.from)
			toName := nameOf(ev.to)
			op := "──▶"
			if ev.dashed {
				op = "┄┄▶"
			}
			if ev.cross {
				op = "──✕"
			}
			line := fmt.Sprintf("%s%s %s %s: %s", pad, fromName, op, toName, clipMermaidText(ev.text, textCap))
			parts, cut := wrapMermaidBounded(line, width, out.remaining())
			for _, part := range parts {
				if !out.add(mdDiagramEdge.Render(part)) {
					return out.lines, true
				}
			}
			if cut {
				return out.lines, true
			}
		}
	}
	return out.lines, out.overflow
}

// --- State Diagram (compiles to shared mermaidGraph IR) ---

func parseStateDiagram(lines []string) *mermaidGraph {
	g := newMermaidGraph("TD")
	var subStack []string
	stateDescs := make(map[string][]string)
	totalDescs := 0
	for _, raw := range lines {
		if g.overflow {
			return g
		}
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") || isMermaidDirectionDirective(t) {
			continue
		}
		if t == "}" {
			if len(subStack) > 0 {
				subStack = subStack[:len(subStack)-1]
			}
			continue
		}
		curSub := ""
		if len(subStack) > 0 {
			curSub = subStack[len(subStack)-1]
		}
		// Unsupported state constructs (notes, concurrency bars, stereotypes) fall
		// back cleanly to the framed source view rather than silently dropping content.
		if hasPrefixFoldASCII(t, "note ") || strings.EqualFold(t, "end note") || t == "--" || strings.Contains(t, "<<") {
			g.overflow = true
			return g
		}
		// Composite state: state Name { or state "Label" as ID {
		if hasPrefixFoldASCII(t, "state ") && strings.HasSuffix(t, "{") {
			rest := strings.TrimSpace(t[6 : len(t)-1])
			var subID, subTitle string
			if idx := indexFoldASCIIUnquoted(rest, " as "); idx > 0 {
				subTitle = unquoteLabel(strings.TrimSpace(rest[:idx]))
				subID = stripNodeClassSuffix(strings.TrimSpace(rest[idx+4:]))
			} else {
				subID = stripNodeClassSuffix(rest)
				subTitle = unquoteLabel(subID)
			}
			if subID == "" {
				g.overflow = true
				return g
			}
			g.ensureSubgraph(subID, subTitle, curSub)
			subStack = append(subStack, subID)
			continue
		}
		// state "Label" as ID (or bare `state ID`)
		if hasPrefixFoldASCII(t, "state ") {
			rest := strings.TrimSpace(t[6:])
			if idx := indexFoldASCIIUnquoted(rest, " as "); idx > 0 {
				lbl := unquoteLabel(strings.TrimSpace(rest[:idx]))
				id := stripNodeClassSuffix(strings.TrimSpace(rest[idx+4:]))
				if id == "" || strings.ContainsAny(id, " \t") {
					g.overflow = true
					return g
				}
				g.ensureNode(id, lbl, shapeRound, true, curSub, true)
				continue
			}
			if fields := splitQuotedFields(rest); len(fields) == 1 && fields[0] != "" {
				id := stripNodeClassSuffix(fields[0])
				if id != "" && !strings.ContainsAny(id, " \t") {
					g.ensureNode(id, id, shapeRound, false, curSub, true)
					continue
				}
			}
			g.overflow = true
			return g
		}
		// Classify by first structural delimiter: split at the first unquoted
		// single colon (skipping ':::' class shorthand) so arrow-like tokens
		// inside state descriptions (`s1 : tap --> confirm`) are never mistaken
		// for transitions while `Crash:::alert --> [*]` stays a transition.
		header, afterColon, hasColon := t, "", false
		if colon := indexMermaidColon(t); colon >= 0 {
			header = strings.TrimSpace(t[:colon])
			afterColon = strings.TrimSpace(t[colon+1:])
			hasColon = true
		}
		// Transition: A --> B [: label]
		if arrow := indexUnquoted(header, "-->"); arrow > 0 {
			fromRaw := strings.TrimSpace(header[:arrow])
			toRaw := strings.TrimSpace(header[arrow+3:])
			fromID, fromLabel, fromShape, fromPseudo := stateEndpoint(fromRaw, true, curSub)
			toID, toLabel, toShape, toPseudo := stateEndpoint(toRaw, false, curSub)
			if fromID != "" && toID != "" {
				g.ensureNode(fromID, fromLabel, fromShape, fromPseudo, curSub, false)
				g.ensureNode(toID, toLabel, toShape, toPseudo, curSub, false)
				if !g.addEdge(&mermaidEdge{from: fromID, to: toID, label: afterColon, style: edgeSolid}) {
					return g
				}
				continue
			}
		}
		// State description: StateID : description (accumulates ordered entries).
		if hasColon && header != "" && afterColon != "" && !strings.ContainsAny(header, " \t") {
			if id := stripNodeClassSuffix(header); id != "" {
				if totalDescs >= maxMermaidMembers {
					g.overflow = true
					return g
				}
				g.ensureNode(id, id, shapeRound, false, curSub, true)
				stateDescs[id] = append(stateDescs[id], afterColon)
				totalDescs++
				continue
			}
		}
		// Bare standalone state declaration (e.g. `Standby` or `Standby:::alert`).
		if !hasColon && !strings.ContainsAny(header, " \t") && header != "" {
			if id := stripNodeClassSuffix(header); id != "" {
				g.ensureNode(id, id, shapeRound, false, curSub, true)
				continue
			}
		}
		// Skip top-level styling directives only after structural transitions,
		// descriptions, and bare states so states named Style/Class still parse.
		if hasPrefixFoldASCII(t, "classdef ") || hasPrefixFoldASCII(t, "class ") || hasPrefixFoldASCII(t, "style ") {
			continue
		}
		// Any remaining unrecognized statement falls back to framed source.
		g.overflow = true
		return g
	}
	// Resolve any transition endpoint referencing a composite state ID against
	// its declared composite alias regardless of declaration order, and ensure
	// empty declared composites remain visible.
	hasChildSub := make(map[string]bool)
	for _, sg := range g.subgraphs {
		if sg.parent != "" {
			hasChildSub[sg.parent] = true
		}
	}
	for _, sg := range g.subgraphs {
		if n := g.nodeMap[sg.id]; n != nil {
			// Resolve both composite alias and enclosing parent scope through
			// the same ensureNode membership logic used for new composite nodes.
			hasAlias := sg.title != "" && n.label == sg.id
			g.ensureNode(sg.id, sg.title, shapeRound, hasAlias, sg.parent, true)
		} else if len(sg.nodes) == 0 && !hasChildSub[sg.id] {
			g.ensureNode(sg.id, sg.title, shapeRound, true, sg.parent, true)
		}
	}
	// Attach ordered state descriptions after aliases resolve.
	for _, n := range g.nodes {
		descs := stateDescs[n.id]
		if len(descs) == 0 {
			continue
		}
		if len(descs) == 1 {
			n.label = n.label + ": " + descs[0]
		} else {
			n.label = n.label + "\n" + strings.Join(descs, "\n")
		}
	}
	return g
}

func stateEndpoint(raw string, isSource bool, curSub string) (id, label string, shape nodeShape, isPseudo bool) {
	clean := stripNodeClassSuffix(strings.TrimSpace(raw))
	if clean == "" || strings.ContainsAny(clean, " \t") {
		return "", "", shapeRound, false
	}
	if clean == "[*]" {
		// Scope [*] pseudostates by enclosing composite state using '*' and ':'
		// which are reserved in Mermaid state IDs (strictly disjoint from user IDs).
		if isSource {
			return "*start:" + curSub, "Start", shapeStart, true
		}
		return "*end:" + curSub, "End", shapeEnd, true
	}
	return clean, clean, shapeRound, false
}

// --- Class & ER Diagrams ---

type boxRecord struct {
	name    string
	members []string
}

type boxRelation struct {
	left  string
	op    string
	right string
	label string
}

type boxRelationDiagram struct {
	boxes        []*boxRecord
	boxMap       map[string]*boxRecord
	relations    []boxRelation
	totalMembers int
	overflow     bool
}

func newBoxRelationDiagram() *boxRelationDiagram {
	return &boxRelationDiagram{boxMap: make(map[string]*boxRecord)}
}

func (d *boxRelationDiagram) ensureBox(name string) *boxRecord {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	if b, ok := d.boxMap[name]; ok {
		return b
	}
	if len(d.boxes) >= maxMermaidBoxes {
		d.overflow = true
		return nil
	}
	b := &boxRecord{name: name}
	d.boxMap[name] = b
	d.boxes = append(d.boxes, b)
	return b
}

func (d *boxRelationDiagram) addMember(b *boxRecord, member string) bool {
	if b == nil {
		return false
	}
	if d.totalMembers >= maxMermaidMembers {
		d.overflow = true
		return false
	}
	b.members = append(b.members, member)
	d.totalMembers++
	return true
}

func (d *boxRelationDiagram) addRelation(rel boxRelation) bool {
	if len(d.relations) >= maxMermaidEdges {
		d.overflow = true
		return false
	}
	d.relations = append(d.relations, rel)
	return true
}

func isClassOpBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '"' || b == '\''
}

// matchClassRelationOp parses a complete Mermaid classDiagram relation operator
// ([<||<|*|o] (--|..) [|>|>|*|o]) at pos, enforcing token boundaries on letter
// endpoints ('o') so identifiers ending or starting with 'o' (e.g. Foo-->Bar,
// Order:::hero-->LineItem, Foo--order) are never split into o-- / --o.
func matchClassRelationOp(s string, pos int) (end int, op string, ok bool) {
	if pos <= 0 || pos >= len(s) {
		return 0, "", false
	}
	leftLen := 0
	switch {
	case strings.HasPrefix(s[pos:], "<|"):
		leftLen = 2
	case s[pos] == '<' || s[pos] == '*':
		leftLen = 1
	case s[pos] == 'o':
		if isClassOpBoundary(s[pos-1]) {
			leftLen = 1
		}
	}
	stemStart := pos + leftLen
	if stemStart+2 > len(s) {
		return 0, "", false
	}
	stem := s[stemStart : stemStart+2]
	if stem != "--" && stem != ".." {
		return 0, "", false
	}
	stemEnd := stemStart + 2
	if stemEnd < len(s) && s[stemEnd] == stem[0] {
		return 0, "", false
	}
	rightLen := 0
	if stemEnd < len(s) {
		switch {
		case strings.HasPrefix(s[stemEnd:], "|>"):
			rightLen = 2
		case s[stemEnd] == '>' || s[stemEnd] == '*':
			rightLen = 1
		case s[stemEnd] == 'o':
			if stemEnd+1 < len(s) && isClassOpBoundary(s[stemEnd+1]) {
				rightLen = 1
			}
		}
	}
	opEnd := stemEnd + rightLen
	return opEnd, s[pos:opEnd], true
}

// extractClassName strips optional quoted cardinality annotations adjacent to
// a class relation operator (e.g. `A "1"` on the left or `"*" B` on the right)
// and validates that the remaining endpoint is a single clean class name.
func extractClassName(side string, leftOfOp bool) string {
	s := strings.TrimSpace(side)
	if s == "" {
		return ""
	}
	if leftOfOp {
		if n := len(s); n >= 2 && (s[n-1] == '"' || s[n-1] == '\'') {
			q := s[n-1]
			if open := strings.LastIndexByte(s[:n-1], q); open >= 0 {
				s = strings.TrimSpace(s[:open])
			}
		}
	} else {
		if s[0] == '"' || s[0] == '\'' {
			q := s[0]
			if closeIdx := strings.IndexByte(s[1:], q); closeIdx >= 0 {
				s = strings.TrimSpace(s[closeIdx+2:])
			}
		}
	}
	if s == "" || strings.ContainsAny(s, " \t") {
		return ""
	}
	name := stripNodeClassSuffix(s)
	if name == "" || strings.ContainsAny(name, "<>|*") {
		return ""
	}
	return name
}

func parseClassDiagram(lines []string) *boxRelationDiagram {
	d := newBoxRelationDiagram()
	var activeClass *boxRecord

	for _, raw := range lines {
		if d.overflow {
			return d
		}
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		// Handle active class bodies before top-level directive filters so
		// members like "Style theme" or "Direction facing" are never dropped.
		if activeClass != nil {
			if t == "}" {
				activeClass = nil
				continue
			}
			d.addMember(activeClass, t)
			continue
		}
		if isMermaidDirectionDirective(t) {
			continue
		}
		// Split optional label at the first unquoted non-`:::` colon before
		// matching relation operators outside quoted cardinality strings so
		// ranges like "0..*" are never mistaken for the ".." relation operator.
		header, label, hasColon := t, "", false
		if colon := indexMermaidColon(t); colon >= 0 {
			header = strings.TrimSpace(t[:colon])
			label = strings.TrimSpace(t[colon+1:])
			hasColon = true
		}
		matchedRel := false
		inQuote := byte(0)
		for i := 0; i < len(header); i++ {
			if advanceMermaidQuote(header, i, &inQuote) {
				continue
			}
			if opEnd, op, ok := matchClassRelationOp(header, i); ok {
				left := extractClassName(header[:i], true)
				right := extractClassName(header[opEnd:], false)
				if left != "" && right != "" {
					d.ensureBox(left)
					d.ensureBox(right)
					d.addRelation(boxRelation{left: left, op: op, right: right, label: label})
					matchedRel = true
					break
				}
			}
		}
		if matchedRel {
			continue
		}
		// Inline member: ClassName : +member (single identifier before ':').
		if hasColon && header != "" && !strings.ContainsAny(header, " \t") {
			name := stripNodeClassSuffix(header)
			if b := d.ensureBox(name); b != nil && label != "" {
				d.addMember(b, label)
			}
			continue
		}
		// Class declaration: `class Name` or `class Name {`
		if hasPrefixFoldASCII(t, "class ") {
			rest := strings.TrimSpace(t[6:])
			openBrace := strings.HasSuffix(rest, "{")
			name := stripNodeClassSuffix(strings.TrimSpace(strings.TrimSuffix(rest, "{")))
			b := d.ensureBox(name)
			if openBrace {
				activeClass = b
			}
			continue
		}
		// Skip top-level styling directives after structural relations and
		// single-identifier inline members so classes named Style/Direction work.
		if hasPrefixFoldASCII(t, "classdef ") || hasPrefixFoldASCII(t, "style ") || hasPrefixFoldASCII(t, "cssclass ") {
			continue
		}
	}
	return d
}

// splitQuotedFields splits s on ASCII whitespace outside double-quoted spans
// and unquotes each token, preserving spaces and colons inside quoted names.
func splitQuotedFields(s string) []string {
	var fields []string
	inQuote := byte(0)
	start := -1
	for i := 0; i < len(s); i++ {
		if advanceMermaidQuote(s, i, &inQuote) {
			if start < 0 {
				start = i
			}
			continue
		}
		if s[i] == ' ' || s[i] == '\t' {
			if start >= 0 {
				fields = append(fields, unquoteLabel(s[start:i]))
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		fields = append(fields, unquoteLabel(s[start:]))
	}
	return fields
}

func parseERDiagram(lines []string) *boxRelationDiagram {
	d := newBoxRelationDiagram()
	var activeEntity *boxRecord
	for _, raw := range lines {
		if d.overflow {
			return d
		}
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		if activeEntity != nil {
			if t == "}" {
				activeEntity = nil
				continue
			}
			d.addMember(activeEntity, t)
			continue
		}
		if strings.HasSuffix(t, "{") {
			name := unquoteLabel(strings.TrimSpace(strings.TrimSuffix(t, "{")))
			activeEntity = d.ensureBox(name)
			continue
		}
		// ER relation: ENTITY1 ||--o{ ENTITY2 : label (including quoted entity names)
		header, label := t, ""
		if colon := indexUnquoted(t, ":"); colon >= 0 {
			header = strings.TrimSpace(t[:colon])
			label = unquoteLabel(strings.TrimSpace(t[colon+1:]))
		}
		fields := splitQuotedFields(header)
		if len(fields) == 3 && (strings.Contains(fields[1], "--") || strings.Contains(fields[1], "..")) {
			left, op, right := fields[0], fields[1], fields[2]
			d.ensureBox(left)
			d.ensureBox(right)
			d.addRelation(boxRelation{left: left, op: op, right: right, label: label})
		}
	}
	return d
}

func renderBoxRelationDiagram(d *boxRelationDiagram, width, budget int) ([]string, bool) {
	out := &mermaidOut{budget: budget}
	labelCap := min(max(16, width), 120)
	for i, b := range d.boxes {
		if out.full() {
			out.overflow = true
			return out.lines, true
		}
		if i > 0 {
			if !out.add("") {
				return out.lines, true
			}
		}
		innerMax := max(4, width-4)
		title := clipMermaidText(b.name, innerMax)
		boxW := ansi.StringWidth(title)
		var wrappedMembers []string
		memberBudget := max(1, out.remaining()-3)
		memberOverflow := false
		for _, m := range b.members {
			rem := memberBudget - len(wrappedMembers)
			if rem <= 0 {
				memberOverflow = true
				break
			}
			parts, cut := wrapMermaidBounded(m, innerMax, rem)
			for _, part := range parts {
				wrappedMembers = append(wrappedMembers, part)
				boxW = max(boxW, ansi.StringWidth(part))
			}
			if cut {
				memberOverflow = true
				break
			}
		}
		innerW := boxW + 2
		if !out.add(mdDiagramNode.Render("┌" + strings.Repeat("─", innerW) + "┐")) {
			return out.lines, true
		}
		tPad := max(0, boxW-ansi.StringWidth(title))
		if !out.add(mdDiagramNode.Render("│ " + title + strings.Repeat(" ", tPad) + " │")) {
			return out.lines, true
		}
		if len(wrappedMembers) > 0 {
			if !out.add(mdDiagramNode.Render("├" + strings.Repeat("─", innerW) + "┤")) {
				return out.lines, true
			}
			for _, m := range wrappedMembers {
				mPad := max(0, boxW-ansi.StringWidth(m))
				if !out.add(mdDiagramNode.Render("│ ") + mdCodeTextStyle.Render(m) + strings.Repeat(" ", mPad) + mdDiagramNode.Render(" │")) {
					return out.lines, true
				}
			}
		}
		if !out.add(mdDiagramNode.Render("└" + strings.Repeat("─", innerW) + "┘")) {
			return out.lines, true
		}
		if memberOverflow {
			out.overflow = true
			return out.lines, true
		}
	}
	if len(d.relations) > 0 {
		if len(out.lines) > 0 {
			if !out.add("") {
				return out.lines, true
			}
		}
		for _, r := range d.relations {
			if out.full() {
				out.overflow = true
				return out.lines, true
			}
			line := fmt.Sprintf("  %s %s %s", clipMermaidText(r.left, labelCap), r.op, clipMermaidText(r.right, labelCap))
			if r.label != "" {
				line += " : " + clipMermaidText(r.label, labelCap)
			}
			parts, cut := wrapMermaidBounded(line, max(4, width), out.remaining())
			for _, part := range parts {
				if !out.add(mdDiagramEdge.Render(part)) {
					return out.lines, true
				}
			}
			if cut {
				out.overflow = true
				return out.lines, true
			}
		}
	}
	return out.lines, out.overflow
}
