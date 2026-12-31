package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// renderMermaidDiagram renders a fenced ```mermaid block into readable Unicode
// box-drawing lines strictly bounded by width. Unsupported or malformed
// diagrams fall back gracefully to a framed sanitized source view.
func renderMermaidDiagram(src string, width int) []string {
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
		return frameMermaidDiagram("mermaid", []string{"(empty diagram)"}, width)
	}

	fields := strings.Fields(headerLine)
	kind := strings.ToLower(fields[0])
	innerWidth := max(4, width-4)
	if width < 12 {
		innerWidth = width
	}

	switch kind {
	case "flowchart", "graph":
		dir := "TD"
		if len(fields) > 1 {
			d := strings.ToUpper(strings.TrimRight(fields[1], ";"))
			switch d {
			case "TD", "TB", "BT", "LR", "RL":
				dir = d
			}
		}
		g := parseFlowchart(lines[headerIdx+1:], dir)
		if len(g.nodes) == 0 {
			return renderMermaidFallback(kind, lines, width)
		}
		body := renderMermaidGraph(g, innerWidth)
		return frameMermaidDiagram("flowchart "+dir, body, width)

	case "sequencediagram":
		seq := parseSequenceDiagram(lines[headerIdx+1:])
		if len(seq.participants) == 0 && len(seq.events) == 0 {
			return renderMermaidFallback("sequence", lines, width)
		}
		body := renderSequenceDiagram(seq, innerWidth)
		return frameMermaidDiagram("sequence", body, width)

	case "statediagram", "statediagram-v2":
		g := parseStateDiagram(lines[headerIdx+1:])
		if len(g.nodes) == 0 {
			return renderMermaidFallback("state", lines, width)
		}
		body := renderMermaidGraph(g, innerWidth)
		return frameMermaidDiagram("state", body, width)

	case "classdiagram":
		cd := parseClassDiagram(lines[headerIdx+1:])
		if len(cd.boxes) == 0 && len(cd.relations) == 0 {
			return renderMermaidFallback("class", lines, width)
		}
		body := renderBoxRelationDiagram(cd, innerWidth)
		return frameMermaidDiagram("class", body, width)

	case "erdiagram":
		er := parseERDiagram(lines[headerIdx+1:])
		if len(er.boxes) == 0 && len(er.relations) == 0 {
			return renderMermaidFallback("er", lines, width)
		}
		body := renderBoxRelationDiagram(er, innerWidth)
		return frameMermaidDiagram("er", body, width)

	default:
		return renderMermaidFallback(kind, lines, width)
	}
}

func frameMermaidDiagram(label string, body []string, width int) []string {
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

func renderMermaidFallback(kind string, lines []string, width int) []string {
	inner := max(4, width-4)
	if width < 12 {
		inner = width
	}
	var body []string
	for _, l := range lines {
		if strings.TrimSpace(l) == "" && len(body) == 0 {
			continue
		}
		for _, part := range strings.Split(ansi.Hardwrap(l, inner, true), "\n") {
			body = append(body, mdCodeTextStyle.Render(part))
		}
	}
	if len(body) == 0 {
		body = []string{muted.Render("(empty diagram)")}
	}
	return frameMermaidDiagram(kind, body, width)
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
	edgeUndirected
)

type mermaidNode struct {
	id       string
	label    string
	shape    nodeShape
	subgraph string
}

type mermaidEdge struct {
	from   string
	to     string
	label  string
	style  edgeStyle
	bidir  bool
	isBack bool
}

type mermaidSubgraph struct {
	id    string
	title string
	nodes []string
}

type mermaidGraph struct {
	dir       string
	nodes     []*mermaidNode
	nodeMap   map[string]*mermaidNode
	edges     []*mermaidEdge
	subgraphs []*mermaidSubgraph
	subMap    map[string]*mermaidSubgraph
}

func newMermaidGraph(dir string) *mermaidGraph {
	return &mermaidGraph{
		dir:     dir,
		nodeMap: make(map[string]*mermaidNode),
		subMap:  make(map[string]*mermaidSubgraph),
	}
}

func (g *mermaidGraph) ensureNode(id, label string, shape nodeShape, hasExplicit bool, subID string) *mermaidNode {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	n, ok := g.nodeMap[id]
	if !ok {
		lbl := strings.TrimSpace(label)
		if lbl == "" {
			lbl = id
		}
		n = &mermaidNode{id: id, label: lbl, shape: shape, subgraph: subID}
		g.nodeMap[id] = n
		g.nodes = append(g.nodes, n)
		if subID != "" {
			if sg, ok := g.subMap[subID]; ok {
				sg.nodes = append(sg.nodes, id)
			}
		}
		return n
	}
	if hasExplicit {
		if lbl := strings.TrimSpace(label); lbl != "" {
			n.label = lbl
		}
		n.shape = shape
	}
	if n.subgraph == "" && subID != "" {
		n.subgraph = subID
		if sg, ok := g.subMap[subID]; ok && !slices.Contains(sg.nodes, id) {
			sg.nodes = append(sg.nodes, id)
		}
	}
	return n
}

func (g *mermaidGraph) ensureSubgraph(id, title string) *mermaidSubgraph {
	if sg, ok := g.subMap[id]; ok {
		return sg
	}
	if title == "" {
		title = id
	}
	sg := &mermaidSubgraph{id: id, title: title}
	g.subMap[id] = sg
	g.subgraphs = append(g.subgraphs, sg)
	return sg
}

func parseFlowchart(lines []string, dir string) *mermaidGraph {
	g := newMermaidGraph(dir)
	var subStack []string
	subCounter := 0

	for _, rawLine := range lines {
		for _, stmt := range splitStatements(rawLine) {
			t := strings.TrimSpace(stmt)
			if t == "" || strings.HasPrefix(t, "%%") {
				continue
			}
			lower := strings.ToLower(t)
			if strings.HasPrefix(lower, "classdef ") || strings.HasPrefix(lower, "class ") ||
				strings.HasPrefix(lower, "style ") || strings.HasPrefix(lower, "linkstyle ") ||
				strings.HasPrefix(lower, "click ") || strings.HasPrefix(lower, "direction ") {
				continue
			}
			if lower == "end" {
				if len(subStack) > 0 {
					subStack = subStack[:len(subStack)-1]
				}
				continue
			}
			if strings.HasPrefix(lower, "subgraph") && (len(t) == 8 || t[8] == ' ') {
				rest := strings.TrimSpace(t[8:])
				subCounter++
				subID, subTitle := parseSubgraphHeader(rest, subCounter)
				g.ensureSubgraph(subID, subTitle)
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
		ch := line[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			cur.WriteByte(ch)
			continue
		}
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
	bidir      bool
}

func parseFlowStatement(g *mermaidGraph, stmt, curSub string) {
	var segments []string
	var ops []parsedEdgeOp
	pos := 0
	for pos < len(stmt) {
		op, ok := findNextEdgeOp(stmt, pos)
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
			registerNodeToken(g, part, curSub)
		}
		return
	}

	var prevGroup []*mermaidNode
	for i, seg := range segments {
		var group []*mermaidNode
		for _, part := range splitAmpersand(seg) {
			if n := registerNodeToken(g, part, curSub); n != nil {
				group = append(group, n)
			}
		}
		if i > 0 && len(prevGroup) > 0 && len(group) > 0 {
			op := ops[i-1]
			for _, src := range prevGroup {
				for _, dst := range group {
					g.edges = append(g.edges, &mermaidEdge{
						from:  src.id,
						to:    dst.id,
						label: strings.TrimSpace(op.label),
						style: op.style,
						bidir: op.bidir,
					})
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
		ch := seg[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			cur.WriteByte(ch)
			continue
		}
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

func findNextEdgeOp(s string, from int) (parsedEdgeOp, bool) {
	inQuote := byte(0)
	depth := 0
	n := len(s)
	for i := from; i < n; i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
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
		if op, ok := matchEdgeAt(s, i); ok {
			return op, true
		}
	}
	return parsedEdgeOp{}, false
}

func matchEdgeAt(s string, i int) (parsedEdgeOp, bool) {
	rest := s[i:]
	// Check inline labeled forms: -- label -->, -. label .->, == label ==>
	if strings.HasPrefix(rest, "-- ") {
		if idx := strings.Index(rest[3:], " -->"); idx >= 0 {
			return parsedEdgeOp{start: i, end: i + 3 + idx + 4, label: strings.TrimSpace(rest[3 : 3+idx]), style: edgeSolid}, true
		}
		if idx := strings.Index(rest[3:], " ---"); idx >= 0 {
			return parsedEdgeOp{start: i, end: i + 3 + idx + 4, label: strings.TrimSpace(rest[3 : 3+idx]), style: edgeUndirected}, true
		}
	}
	if strings.HasPrefix(rest, "-. ") {
		if idx := strings.Index(rest[3:], " .->"); idx >= 0 {
			return parsedEdgeOp{start: i, end: i + 3 + idx + 4, label: strings.TrimSpace(rest[3 : 3+idx]), style: edgeDashed}, true
		}
	}
	if strings.HasPrefix(rest, "== ") {
		if idx := strings.Index(rest[3:], " ==>"); idx >= 0 {
			return parsedEdgeOp{start: i, end: i + 3 + idx + 4, label: strings.TrimSpace(rest[3 : 3+idx]), style: edgeThick}, true
		}
	}

	type opSpec struct {
		token string
		style edgeStyle
		bidir bool
	}
	specs := []opSpec{
		{"<-->", edgeSolid, true},
		{"<==>", edgeThick, true},
		{"<-.->", edgeDashed, true},
		{"-.->", edgeDashed, false},
		{"-.-", edgeDashed, false},
		{"===>", edgeThick, false},
		{"==>", edgeThick, false},
		{"--->", edgeSolid, false},
		{"-->", edgeSolid, false},
		{"---", edgeUndirected, false},
		{"===", edgeThick, false},
	}
	for _, sp := range specs {
		if strings.HasPrefix(rest, sp.token) {
			end := i + len(sp.token)
			// Skip optional extra - or = chars in long arrows like ---->
			for end < len(s) && (sp.token == "---" && s[end] == '-') {
				end++
			}
			label := ""
			// Support trailing |label|
			after := strings.TrimLeft(s[end:], " ")
			if strings.HasPrefix(after, "|") {
				if closePipe := strings.IndexByte(after[1:], '|'); closePipe >= 0 {
					label = unquoteLabel(strings.TrimSpace(after[1 : 1+closePipe]))
					ws := len(s[end:]) - len(after)
					end += ws + closePipe + 2
				}
			}
			return parsedEdgeOp{start: i, end: end, label: label, style: sp.style, bidir: sp.bidir}, true
		}
	}
	return parsedEdgeOp{}, false
}

func registerNodeToken(g *mermaidGraph, token, curSub string) *mermaidNode {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	// Strip optional class annotation :::className
	if idx := strings.Index(token, ":::"); idx >= 0 {
		token = strings.TrimSpace(token[:idx])
	}
	if token == "" {
		return nil
	}

	openIdx := strings.IndexAny(token, "[({")
	if openIdx <= 0 {
		// Bare node ID (take first token if spaces).
		id := firstWord(token)
		return g.ensureNode(id, id, shapeRect, false, curSub)
	}
	id := strings.TrimSpace(token[:openIdx])
	shapePart := strings.TrimSpace(token[openIdx:])
	label, shape := extractNodeShape(shapePart)
	return g.ensureNode(id, label, shape, true, curSub)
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
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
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

func renderMermaidGraph(g *mermaidGraph, width int) []string {
	layers, nodeLayer := assignGraphLayers(g)
	// Try horizontal layout for LR/RL when there are no subgraphs and it fits comfortably.
	if (g.dir == "LR" || g.dir == "RL") && len(g.subgraphs) == 0 && len(layers) > 1 {
		if horiz, ok := tryRenderHorizontalGraph(g, layers, nodeLayer, width); ok {
			return horiz
		}
	}
	return renderVerticalGraph(g, layers, nodeLayer, width)
}

func renderNodeBox(n *mermaidNode, maxW int) []string {
	maxW = max(6, maxW)
	if n.shape == shapeStart {
		return []string{mdDiagramNode.Render("● " + n.label)}
	}
	if n.shape == shapeEnd {
		return []string{mdDiagramNode.Render("◎ " + n.label)}
	}

	innerMax := max(2, maxW-4)
	wrapped := strings.Split(ansi.Hardwrap(n.label, innerMax, true), "\n")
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
	return lines
}

func tryRenderHorizontalGraph(g *mermaidGraph, layers [][]*mermaidNode, nodeLayer map[string]int, width int) ([]string, bool) {
	// Only render horizontal when each layer has a manageable number of nodes.
	colBoxes := make([][][]string, len(layers))
	colWidths := make([]int, len(layers))
	gapWidths := make([]int, len(layers)-1)

	for li, layer := range layers {
		if len(layer) > 3 {
			return nil, false
		}
		colBoxes[li] = make([][]string, len(layer))
		for ni, node := range layer {
			box := renderNodeBox(node, max(12, width/len(layers)))
			colBoxes[li][ni] = box
			colWidths[li] = max(colWidths[li], ansi.StringWidth(box[0]))
		}
	}

	// Compute connector labels between adjacent layers.
	gapLabels := make([]string, len(layers)-1)
	gapStyles := make([]edgeStyle, len(layers)-1)
	var extraEdges []*mermaidEdge
	for _, e := range g.edges {
		fl, tl := nodeLayer[e.from], nodeLayer[e.to]
		if !e.isBack && tl == fl+1 && len(layers[fl]) == 1 && len(layers[tl]) == 1 {
			gapLabels[fl] = e.label
			gapStyles[fl] = e.style
		} else if !e.isBack && tl == fl+1 {
			if gapLabels[fl] == "" {
				gapLabels[fl] = e.label
				gapStyles[fl] = e.style
			}
			extraEdges = append(extraEdges, e)
		} else {
			extraEdges = append(extraEdges, e)
		}
	}

	totalW := 0
	for li, w := range colWidths {
		totalW += w
		if li < len(gapWidths) {
			gw := 5
			if gapLabels[li] != "" {
				gw = ansi.StringWidth(gapLabels[li]) + 6
			}
			gapWidths[li] = gw
			totalW += gw
		}
	}
	if totalW > width {
		return nil, false
	}

	// Stack each column vertically into a single block of equal height.
	colLines := make([][]string, len(layers))
	maxH := 0
	for li := range layers {
		var stacked []string
		for ni, box := range colBoxes[li] {
			if ni > 0 {
				stacked = append(stacked, "")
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
	out := make([]string, 0, maxH+len(extraEdges)+1)
	for r := 0; r < maxH; r++ {
		var row strings.Builder
		for li := range layers {
			row.WriteString(colLines[li][r])
			if li < len(gapWidths) {
				gw := gapWidths[li]
				if r == midRow {
					row.WriteString(renderHorizArrow(gapLabels[li], gapStyles[li], gw, g.dir == "RL"))
				} else {
					row.WriteString(strings.Repeat(" ", gw))
				}
			}
		}
		out = append(out, row.String())
	}

	// Emit any non-adjacent, multi-branch, or cycle edges concisely underneath.
	for _, e := range extraEdges {
		if e.isBack || nodeLayer[e.to] != nodeLayer[e.from]+1 || len(layers[nodeLayer[e.from]]) > 1 || len(layers[nodeLayer[e.to]]) > 1 {
			out = append(out, formatEdgeSummary(g, e, width)...)
		}
	}
	return out, true
}

func renderHorizArrow(label string, style edgeStyle, width int, reverse bool) string {
	ch := "─"
	switch style {
	case edgeDashed:
		ch = "┄"
	case edgeThick:
		ch = "═"
	}
	arrow := "▶"
	if reverse {
		arrow = "◀"
	}
	if style == edgeUndirected {
		arrow = ch
	}
	if label == "" {
		stem := strings.Repeat(ch, max(1, width-3))
		if reverse {
			return mdDiagramEdge.Render(" " + arrow + stem + " ")
		}
		return mdDiagramEdge.Render(" " + stem + arrow + " ")
	}
	if reverse {
		return mdDiagramEdge.Render(" " + arrow + ch + " " + label + " " + ch + " ")
	}
	return mdDiagramEdge.Render(" " + ch + " " + label + " " + ch + arrow + " ")
}

func renderVerticalGraph(g *mermaidGraph, layers [][]*mermaidNode, nodeLayer map[string]int, width int) []string {
	var out []string
	// Track subgraph headers rendered so grouped nodes appear cleanly inside a container banner.
	activeSub := ""
	closeSub := func() {
		if activeSub == "" {
			return
		}
		out = append(out, mdDiagramFrame.Render("╰"+strings.Repeat("─", max(2, width-2))+"╯"))
		activeSub = ""
	}
	openSub := func(subID string) {
		if subID == activeSub {
			return
		}
		closeSub()
		if subID == "" {
			return
		}
		title := subID
		if sg, ok := g.subMap[subID]; ok {
			title = sg.title
		}
		head := "╭─ " + title + " "
		fill := max(0, width-ansi.StringWidth(head)-1)
		out = append(out, mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"╮", width)))
		activeSub = subID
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

	layerCenter := make([]int, len(layers))
	for li, layer := range layers {
		// Determine whether entire layer belongs to one subgraph.
		layerSub := ""
		if len(layer) > 0 && layer[0].subgraph != "" {
			same := true
			for _, n := range layer[1:] {
				if n.subgraph != layer[0].subgraph {
					same = false
					break
				}
			}
			if same {
				layerSub = layer[0].subgraph
			}
		}
		openSub(layerSub)

		avail := width
		if activeSub != "" && width >= 8 {
			avail = width - 4
		}

		// Render all nodes in this layer side-by-side when they fit; otherwise stack them cleanly.
		gap := 2
		perNodeMax := avail
		if len(layer) > 1 {
			perNodeMax = max(10, (avail-gap*(len(layer)-1))/len(layer))
		}
		boxes := make([][]string, len(layer))
		totalW := 0
		for ni, node := range layer {
			boxes[ni] = renderNodeBox(node, perNodeMax)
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
			layerCenter[li] = leftMargin + totalW/2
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
				out = append(out, wrapInSub(row.String()))
			}
		} else {
			layerCenter[li] = min(4, avail/2)
			for ni, node := range layer {
				if ni > 0 {
					out = append(out, wrapInSub(""))
				}
				for _, line := range renderNodeBox(node, avail) {
					out = append(out, wrapInSub(line))
				}
			}
		}

		// Render outgoing edges from this layer.
		var directEdges, sideEdges []*mermaidEdge
		for _, e := range g.edges {
			if nodeLayer[e.from] != li {
				continue
			}
			if !e.isBack && nodeLayer[e.to] == li+1 {
				directEdges = append(directEdges, e)
			} else {
				sideEdges = append(sideEdges, e)
			}
		}

		// Close subgraph before drawing connectors if next layer leaves this subgraph.
		if li+1 < len(layers) && activeSub != "" {
			nextSame := len(layers[li+1]) > 0 && layers[li+1][0].subgraph == activeSub
			if nextSame {
				for _, n := range layers[li+1][1:] {
					if n.subgraph != activeSub {
						nextSame = false
						break
					}
				}
			}
			if !nextSame {
				closeSub()
			}
		}

		connAvail := width
		if activeSub != "" && width >= 8 {
			connAvail = width - 4
		}
		if len(directEdges) == 1 && len(layer) == 1 && li+1 < len(layers) && len(layers[li+1]) == 1 {
			e := directEdges[0]
			cx := min(layerCenter[li], max(0, connAvail-1))
			stem := "│"
			switch e.style {
			case edgeDashed:
				stem = "┆"
			case edgeThick:
				stem = "║"
			}
			pad := strings.Repeat(" ", cx)
			if e.label != "" {
				out = append(out, wrapInSub(pad+mdDiagramEdge.Render(stem+" "+e.label)))
			} else {
				out = append(out, wrapInSub(pad+mdDiagramEdge.Render(stem)))
			}
			head := "▼"
			if e.style == edgeUndirected {
				head = stem
			}
			out = append(out, wrapInSub(pad+mdDiagramEdge.Render(head)))
		} else if len(directEdges) > 0 {
			for _, e := range directEdges {
				for _, el := range formatEdgeSummary(g, e, connAvail) {
					out = append(out, wrapInSub(el))
				}
			}
			if li+1 < len(layers) {
				cx := min(layerCenter[li], max(0, connAvail-1))
				out = append(out, wrapInSub(strings.Repeat(" ", cx)+mdDiagramEdge.Render("▼")))
			}
		}

		for _, e := range sideEdges {
			for _, el := range formatEdgeSummary(g, e, connAvail) {
				out = append(out, wrapInSub(el))
			}
		}
	}
	closeSub()
	return out
}

func formatEdgeSummary(g *mermaidGraph, e *mermaidEdge, width int) []string {
	srcLabel := e.from
	if n := g.nodeMap[e.from]; n != nil {
		srcLabel = n.label
	}
	dstLabel := e.to
	if n := g.nodeMap[e.to]; n != nil {
		dstLabel = n.label
	}
	op := "──▶"
	switch e.style {
	case edgeDashed:
		op = "┄┄▶"
	case edgeThick:
		op = "══▶"
	case edgeUndirected:
		op = "───"
	}
	if e.bidir {
		op = "◀─▶"
	}
	prefix := "  "
	if e.isBack {
		prefix = "  ↩ "
	}
	var line string
	if e.label != "" {
		line = fmt.Sprintf("%s%s %s %s (%s)", prefix, srcLabel, op, dstLabel, e.label)
	} else {
		line = fmt.Sprintf("%s%s %s %s", prefix, srcLabel, op, dstLabel)
	}
	wrapped := strings.Split(ansi.Hardwrap(line, max(4, width), true), "\n")
	for i, part := range wrapped {
		wrapped[i] = mdDiagramEdge.Render(part)
	}
	return wrapped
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
	if label == "" {
		label = id
	}
	p := &seqParticipant{id: id, label: label, actor: actor}
	sd.partMap[id] = p
	sd.participants = append(sd.participants, p)
	return p
}

func parseSequenceDiagram(lines []string) *sequenceDiagram {
	sd := &sequenceDiagram{partMap: make(map[string]*seqParticipant)}
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		lower := strings.ToLower(t)
		if strings.HasPrefix(lower, "autonumber") || strings.HasPrefix(lower, "activate ") || strings.HasPrefix(lower, "deactivate ") {
			continue
		}
		// participant / actor declarations.
		if strings.HasPrefix(lower, "participant ") || strings.HasPrefix(lower, "actor ") {
			isActor := strings.HasPrefix(lower, "actor ")
			rest := strings.TrimSpace(t[strings.IndexByte(t, ' ')+1:])
			id, alias := rest, rest
			if idx := strings.Index(strings.ToLower(rest), " as "); idx > 0 {
				id = strings.TrimSpace(rest[:idx])
				alias = strings.TrimSpace(rest[idx+4:])
			}
			sd.ensureParticipant(id, unquoteLabel(alias), isActor, true)
			continue
		}
		// Block frames: alt / opt / loop / par / critical / rect / else / and / option / end
		if lower == "end" {
			sd.events = append(sd.events, seqEvent{kind: seqBlockEnd})
			continue
		}
		if matched := matchSeqBlock(t, []string{"alt", "opt", "loop", "par", "critical", "rect"}); matched != nil {
			sd.events = append(sd.events, seqEvent{kind: seqBlockStart, tag: matched[0], text: matched[1]})
			continue
		}
		if matched := matchSeqBlock(t, []string{"else", "and", "option"}); matched != nil {
			sd.events = append(sd.events, seqEvent{kind: seqBlockMid, tag: matched[0], text: matched[1]})
			continue
		}
		// Note left/right/over
		if strings.HasPrefix(lower, "note ") {
			if ev, ok := parseSeqNote(sd, t); ok {
				sd.events = append(sd.events, ev)
				continue
			}
		}
		// Message arrow: From ->> To: Text
		if ev, ok := parseSeqMessage(sd, t); ok {
			sd.events = append(sd.events, ev)
		}
	}
	return sd
}

func matchSeqBlock(line string, keywords []string) []string {
	lower := strings.ToLower(line)
	for _, kw := range keywords {
		if lower == kw {
			return []string{kw, ""}
		}
		if strings.HasPrefix(lower, kw+" ") {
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
	lower := strings.ToLower(header)
	var target string
	switch {
	case strings.HasPrefix(lower, "note over "):
		target = strings.TrimSpace(header[len("note over "):])
	case strings.HasPrefix(lower, "note left of "):
		target = strings.TrimSpace(header[len("note left of "):])
	case strings.HasPrefix(lower, "note right of "):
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
	for _, sp := range specs {
		idx := strings.Index(line, sp.token)
		if idx <= 0 {
			continue
		}
		from := strings.TrimSpace(line[:idx])
		rest := line[idx+len(sp.token):]
		// Strip optional activation +/- prefix.
		if strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-") {
			rest = rest[1:]
		}
		to := rest
		text := ""
		if colon := strings.IndexByte(rest, ':'); colon >= 0 {
			to = strings.TrimSpace(rest[:colon])
			text = strings.TrimSpace(rest[colon+1:])
		} else {
			to = strings.TrimSpace(to)
		}
		if from == "" || to == "" {
			return seqEvent{}, false
		}
		sd.ensureParticipant(from, "", false, false)
		sd.ensureParticipant(to, "", false, false)
		return seqEvent{kind: seqMsg, from: from, to: to, text: text, dashed: sp.dashed, cross: sp.cross}, true
	}
	return seqEvent{}, false
}

func renderSequenceDiagram(sd *sequenceDiagram, width int) []string {
	n := len(sd.participants)
	if n == 0 {
		return []string{muted.Render("(empty sequence diagram)")}
	}
	// Decide between wide lifeline layout and narrow structured timeline.
	colW := width / n
	if n <= 6 && colW >= 14 {
		return renderSequenceLifelines(sd, width, colW)
	}
	return renderSequenceCompact(sd, width)
}

func renderSequenceLifelines(sd *sequenceDiagram, width, colW int) []string {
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
		lbl := ansi.Truncate(p.label, max(2, boxMax-4), "…")
		innerW := ansi.StringWidth(lbl) + 2
		boxW := innerW + 2
		leftPad := max(0, (colW-boxW)/2)
		rightPad := max(0, colW-boxW-leftPad)
		topRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("┌"+strings.Repeat("─", innerW)+"┐") + strings.Repeat(" ", rightPad))
		midRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("│ "+lbl+" │") + strings.Repeat(" ", rightPad))
		botRow.WriteString(strings.Repeat(" ", leftPad) + mdDiagramNode.Render("└"+strings.Repeat("─", innerW)+"┘") + strings.Repeat(" ", rightPad))
		centers[i] = i*colW + leftPad + boxW/2
	}

	lifelineRow := func() []rune {
		buf := make([]rune, width)
		for i := range buf {
			buf[i] = ' '
		}
		for _, c := range centers {
			if c >= 0 && c < width {
				buf[c] = '│'
			}
		}
		return buf
	}

	placeString := func(buf []rune, start int, s string) {
		col := start
		for _, r := range s {
			rw := ansi.StringWidth(string(r))
			if rw <= 0 {
				continue
			}
			if col < 0 || col+rw > len(buf) {
				break
			}
			buf[col] = r
			for k := 1; k < rw; k++ {
				buf[col+k] = 0
			}
			col += rw
		}
	}

	renderCells := func(buf []rune) string {
		var b strings.Builder
		b.Grow(len(buf))
		for _, r := range buf {
			if r != 0 {
				b.WriteRune(r)
			}
		}
		return b.String()
	}

	out := []string{topRow.String(), midRow.String(), botRow.String()}
	for _, ev := range sd.events {
		switch ev.kind {
		case seqBlockStart:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + ev.text
			}
			head := "┌─ " + label + " "
			fill := max(0, width-ansi.StringWidth(head)-1)
			out = append(out, mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"┐", width)))

		case seqBlockMid:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + ev.text
			}
			head := "├─ " + label + " "
			fill := max(0, width-ansi.StringWidth(head)-1)
			out = append(out, mdDiagramFrame.Render(clampRenderedLine(head+strings.Repeat("─", fill)+"┤", width)))

		case seqBlockEnd:
			out = append(out, mdDiagramFrame.Render("└"+strings.Repeat("─", max(0, width-2))+"┘"))

		case seqNote:
			fIdx, tIdx := idxMap[ev.from], idxMap[ev.to]
			leftC, rightC := centers[min(fIdx, tIdx)], centers[max(fIdx, tIdx)]
			note := "[Note: " + ev.text + "]"
			noteW := ansi.StringWidth(note)
			start := max(0, (leftC+rightC)/2-noteW/2)
			if start+noteW > width {
				start = max(0, width-noteW)
			}
			out = append(out, strings.Repeat(" ", start)+notice.Render(clampRenderedLine(note, width-start)))

		case seqMsg:
			fIdx, tIdx := idxMap[ev.from], idxMap[ev.to]
			fc, tc := centers[fIdx], centers[tIdx]
			if fIdx == tIdx {
				// Self-call loop.
				buf1 := lifelineRow()
				if fc+2 < width {
					buf1[fc] = '├'
					buf1[fc+1] = '─'
					buf1[fc+2] = '┐'
				}
				line1 := string(buf1)
				if ev.text != "" && fc+4 < width {
					avail := width - (fc + 4)
					line1 = string(buf1[:fc+3]) + " " + mdDiagramEdge.Render(ansi.Truncate(ev.text, avail, "…"))
				}
				buf2 := lifelineRow()
				if fc+2 < width {
					buf2[fc] = '◀'
					buf2[fc+1] = '─'
					buf2[fc+2] = '┘'
				}
				out = append(out, line1, string(buf2))
				continue
			}

			leftC, rightC := min(fc, tc), max(fc, tc)
			span := max(2, rightC-leftC)
			if ev.text != "" {
				lblBuf := lifelineRow()
				lbl := ansi.Truncate(ev.text, max(2, span-2), "…")
				start := leftC + max(1, (span-ansi.StringWidth(lbl))/2)
				placeString(lblBuf, start, lbl)
				out = append(out, mdDiagramEdge.Render(renderCells(lblBuf)))
			}
			arrowBuf := lifelineRow()
			stem := '─'
			if ev.dashed {
				stem = '┄'
			}
			for x := leftC + 1; x < rightC; x++ {
				arrowBuf[x] = stem
			}
			if fc < tc {
				arrowBuf[leftC] = '├'
				head := '▶'
				if ev.cross {
					head = '✕'
				}
				arrowBuf[rightC-1] = head
			} else {
				arrowBuf[rightC] = '┤'
				head := '◀'
				if ev.cross {
					head = '✕'
				}
				arrowBuf[leftC+1] = head
			}
			out = append(out, string(arrowBuf))
		}
	}
	out = append(out, string(lifelineRow()))
	return out
}

func renderSequenceCompact(sd *sequenceDiagram, width int) []string {
	var names []string
	for _, p := range sd.participants {
		names = append(names, p.label)
	}
	var out []string
	for _, part := range wrapStyledLines(mdDiagramNode.Render("Participants: "+strings.Join(names, ", ")), width) {
		out = append(out, part)
	}
	nameOf := func(id string) string {
		if p := sd.partMap[id]; p != nil {
			return p.label
		}
		return id
	}
	indent := 0
	for _, ev := range sd.events {
		pad := strings.Repeat("  ", min(indent, 3))
		switch ev.kind {
		case seqBlockStart:
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + ev.text
			}
			out = append(out, pad+mdDiagramFrame.Render("┌ "+label))
			indent++
		case seqBlockMid:
			cur := strings.Repeat("  ", max(0, min(indent-1, 3)))
			label := "[" + ev.tag + "]"
			if ev.text != "" {
				label += " " + ev.text
			}
			out = append(out, cur+mdDiagramFrame.Render("├ "+label))
		case seqBlockEnd:
			indent = max(0, indent-1)
			cur := strings.Repeat("  ", min(indent, 3))
			out = append(out, cur+mdDiagramFrame.Render("└ end"))
		case seqNote:
			target := nameOf(ev.from)
			if ev.to != "" && ev.to != ev.from {
				target += ", " + nameOf(ev.to)
			}
			line := fmt.Sprintf("%s[Note %s] %s", pad, target, ev.text)
			for _, part := range wrapStyledLines(notice.Render(line), width) {
				out = append(out, part)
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
			line := fmt.Sprintf("%s%s %s %s: %s", pad, fromName, op, toName, ev.text)
			for _, part := range wrapStyledLines(mdDiagramEdge.Render(line), width) {
				out = append(out, part)
			}
		}
	}
	return out
}

// --- State Diagram (compiles to shared mermaidGraph IR) ---

func parseStateDiagram(lines []string) *mermaidGraph {
	g := newMermaidGraph("TD")
	var subStack []string
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") || strings.HasPrefix(strings.ToLower(t), "direction ") {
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
		// Composite state: state Name {
		if strings.HasPrefix(strings.ToLower(t), "state ") && strings.HasSuffix(t, "{") {
			name := strings.TrimSpace(t[6 : len(t)-1])
			g.ensureSubgraph(name, unquoteLabel(name))
			subStack = append(subStack, name)
			continue
		}
		// state "Label" as ID
		if strings.HasPrefix(strings.ToLower(t), "state ") {
			rest := strings.TrimSpace(t[6:])
			if idx := strings.Index(strings.ToLower(rest), " as "); idx > 0 {
				lbl := unquoteLabel(strings.TrimSpace(rest[:idx]))
				id := strings.TrimSpace(rest[idx+4:])
				g.ensureNode(id, lbl, shapeRound, true, curSub)
				continue
			}
		}
		// Transition: A --> B : label
		if arrow := strings.Index(t, "-->"); arrow > 0 {
			fromRaw := strings.TrimSpace(t[:arrow])
			rest := strings.TrimSpace(t[arrow+3:])
			toRaw, label := rest, ""
			if colon := strings.IndexByte(rest, ':'); colon >= 0 {
				toRaw = strings.TrimSpace(rest[:colon])
				label = strings.TrimSpace(rest[colon+1:])
			}
			fromID, fromLabel, fromShape := stateEndpoint(fromRaw, true)
			toID, toLabel, toShape := stateEndpoint(toRaw, false)
			g.ensureNode(fromID, fromLabel, fromShape, true, curSub)
			g.ensureNode(toID, toLabel, toShape, true, curSub)
			g.edges = append(g.edges, &mermaidEdge{from: fromID, to: toID, label: label, style: edgeSolid})
			continue
		}
		// State description: StateID : description
		if colon := strings.IndexByte(t, ':'); colon > 0 {
			id := strings.TrimSpace(t[:colon])
			desc := strings.TrimSpace(t[colon+1:])
			if id != "" && desc != "" {
				g.ensureNode(id, id+": "+desc, shapeRound, true, curSub)
			}
		}
	}
	return g
}

func stateEndpoint(raw string, isSource bool) (id, label string, shape nodeShape) {
	if raw == "[*]" {
		if isSource {
			return "__start__", "Start", shapeStart
		}
		return "__end__", "End", shapeEnd
	}
	return raw, raw, shapeRound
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
	boxes     []*boxRecord
	boxMap    map[string]*boxRecord
	relations []boxRelation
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
	b := &boxRecord{name: name}
	d.boxMap[name] = b
	d.boxes = append(d.boxes, b)
	return b
}

func parseClassDiagram(lines []string) *boxRelationDiagram {
	d := newBoxRelationDiagram()
	var activeClass *boxRecord
	classOps := []string{"<|--", "--|>", "*--", "--*", "o--", "--o", "<..", "..>", "<--", "-->", "..|>", "<|..", "--", ".."}

	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") || strings.HasPrefix(strings.ToLower(t), "direction ") {
			continue
		}
		if activeClass != nil {
			if t == "}" {
				activeClass = nil
				continue
			}
			activeClass.members = append(activeClass.members, t)
			continue
		}
		if strings.HasPrefix(strings.ToLower(t), "class ") {
			rest := strings.TrimSpace(t[6:])
			openBrace := strings.HasSuffix(rest, "{")
			name := strings.TrimSpace(strings.TrimSuffix(rest, "{"))
			b := d.ensureBox(name)
			if openBrace {
				activeClass = b
			}
			continue
		}
		// Check relation operators.
		matchedRel := false
		for _, op := range classOps {
			if idx := strings.Index(t, op); idx > 0 {
				left := firstWord(strings.TrimSpace(t[:idx]))
				rest := strings.TrimSpace(t[idx+len(op):])
				right, label := rest, ""
				if colon := strings.IndexByte(rest, ':'); colon >= 0 {
					right = firstWord(strings.TrimSpace(rest[:colon]))
					label = strings.TrimSpace(rest[colon+1:])
				} else {
					right = firstWord(rest)
				}
				if left != "" && right != "" {
					d.ensureBox(left)
					d.ensureBox(right)
					d.relations = append(d.relations, boxRelation{left: left, op: op, right: right, label: label})
					matchedRel = true
					break
				}
			}
		}
		if matchedRel {
			continue
		}
		// Inline member: ClassName : +member
		if colon := strings.IndexByte(t, ':'); colon > 0 {
			name := firstWord(strings.TrimSpace(t[:colon]))
			member := strings.TrimSpace(t[colon+1:])
			if b := d.ensureBox(name); b != nil && member != "" {
				b.members = append(b.members, member)
			}
		}
	}
	return d
}

func parseERDiagram(lines []string) *boxRelationDiagram {
	d := newBoxRelationDiagram()
	var activeEntity *boxRecord
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		if activeEntity != nil {
			if t == "}" {
				activeEntity = nil
				continue
			}
			activeEntity.members = append(activeEntity.members, t)
			continue
		}
		if strings.HasSuffix(t, "{") {
			name := strings.TrimSpace(strings.TrimSuffix(t, "{"))
			activeEntity = d.ensureBox(name)
			continue
		}
		// ER relation: ENTITY1 ||--o{ ENTITY2 : label
		fields := strings.Fields(t)
		if len(fields) >= 3 && (strings.Contains(fields[1], "--") || strings.Contains(fields[1], "..")) {
			left, op, right := fields[0], fields[1], fields[2]
			label := ""
			if colon := strings.IndexByte(t, ':'); colon >= 0 {
				label = unquoteLabel(strings.TrimSpace(t[colon+1:]))
			}
			d.ensureBox(left)
			d.ensureBox(right)
			d.relations = append(d.relations, boxRelation{left: left, op: op, right: right, label: label})
		}
	}
	return d
}

func renderBoxRelationDiagram(d *boxRelationDiagram, width int) []string {
	var out []string
	for i, b := range d.boxes {
		if i > 0 {
			out = append(out, "")
		}
		innerMax := max(4, width-4)
		title := ansi.Truncate(b.name, innerMax, "…")
		boxW := ansi.StringWidth(title)
		var wrappedMembers []string
		for _, m := range b.members {
			for _, part := range strings.Split(ansi.Hardwrap(m, innerMax, true), "\n") {
				wrappedMembers = append(wrappedMembers, part)
				boxW = max(boxW, ansi.StringWidth(part))
			}
		}
		innerW := boxW + 2
		out = append(out, mdDiagramNode.Render("┌"+strings.Repeat("─", innerW)+"┐"))
		tPad := max(0, boxW-ansi.StringWidth(title))
		out = append(out, mdDiagramNode.Render("│ "+title+strings.Repeat(" ", tPad)+" │"))
		if len(wrappedMembers) > 0 {
			out = append(out, mdDiagramNode.Render("├"+strings.Repeat("─", innerW)+"┤"))
			for _, m := range wrappedMembers {
				mPad := max(0, boxW-ansi.StringWidth(m))
				out = append(out, mdDiagramNode.Render("│ ")+mdCodeTextStyle.Render(m)+strings.Repeat(" ", mPad)+mdDiagramNode.Render(" │"))
			}
		}
		out = append(out, mdDiagramNode.Render("└"+strings.Repeat("─", innerW)+"┘"))
	}
	if len(d.relations) > 0 {
		if len(out) > 0 {
			out = append(out, "")
		}
		for _, r := range d.relations {
			line := fmt.Sprintf("  %s %s %s", r.left, r.op, r.right)
			if r.label != "" {
				line += " : " + r.label
			}
			for _, part := range strings.Split(ansi.Hardwrap(line, max(4, width), true), "\n") {
				out = append(out, mdDiagramEdge.Render(part))
			}
		}
	}
	return out
}
