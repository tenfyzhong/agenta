package dashboard

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	mdH1Style          = lipgloss.NewStyle().Bold(true).Underline(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	mdH2Style          = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	mdH3Style          = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "30", Dark: "152"})
	mdHeadingMarkStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "245"})
	mdBoldStyle        = lipgloss.NewStyle().Bold(true)
	mdItalicStyle      = lipgloss.NewStyle().Italic(true)
	mdBoldItalicStyle  = lipgloss.NewStyle().Bold(true).Italic(true)
	mdStrikeStyle      = lipgloss.NewStyle().Strikethrough(true).Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "245"})
	mdInlineCodeStyle  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "125", Dark: "218"}).Background(lipgloss.AdaptiveColor{Light: "254", Dark: "236"})
	mdCodeFrameStyle   = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "245"})
	mdCodeTextStyle    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "236", Dark: "252"})
	mdQuoteBarStyle    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "67", Dark: "74"})
	mdQuoteTextStyle   = lipgloss.NewStyle().Italic(true).Foreground(lipgloss.AdaptiveColor{Light: "242", Dark: "248"})
	mdTableBorderStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "245"})
	mdTableHeaderStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	mdRuleStyle        = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "243", Dark: "245"})
	mdDiagramFrame     = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "30", Dark: "110"})
	mdDiagramNode      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "24", Dark: "117"})
	mdDiagramEdge      = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "130", Dark: "221"})
)

type mdCollector struct {
	lines        []string
	maxLines     int
	truncated    bool
	pendingBlank bool
}

func (c *mdCollector) full() bool {
	return c.maxLines > 0 && len(c.lines) >= c.maxLines
}

func (c *mdCollector) wantBlank() {
	if len(c.lines) > 0 {
		c.pendingBlank = true
	}
}

func (c *mdCollector) emit(line string, width int) bool {
	if c.pendingBlank {
		c.pendingBlank = false
		if c.full() {
			c.truncated = true
			return false
		}
		c.lines = append(c.lines, "")
	}
	if c.full() {
		c.truncated = true
		return false
	}
	c.lines = append(c.lines, clampRenderedLine(line, width))
	return true
}

func clampRenderedLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(line) <= width {
		return line
	}
	if width == 1 {
		return ansi.Truncate(line, 1, "")
	}
	return ansi.Truncate(line, width, "…")
}

func sanitizeMarkdownLine(raw string) string {
	if strings.ContainsRune(raw, '\t') {
		raw = strings.ReplaceAll(raw, "\t", "    ")
	}
	return CleanText(raw)
}

// renderMarkdownLines renders Markdown (including embedded ```mermaid blocks)
// to styled terminal lines bounded by width and maxLines (<=0 means unlimited).
// Single Source of Truth shared by chatPanel, discussionChatPanel, and previewPanel.
func renderMarkdownLines(src string, width, maxLines int) ([]string, bool) {
	width = max(1, width)
	normalized := strings.ReplaceAll(src, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimRight(normalized, "\n")
	if normalized == "" {
		return []string{""}, false
	}

	rawLines := strings.Split(normalized, "\n")
	c := &mdCollector{maxLines: maxLines}
	renderMarkdownBlocks(rawLines, width, c, 0)
	if len(c.lines) == 0 {
		return []string{""}, c.truncated
	}
	return c.lines, c.truncated
}

// appendRenderedMarkdown renders Markdown (with embedded Mermaid diagrams) into
// prefixed docLines for chatPanel and discussionChatPanel, preserving line caps
// and optional truncation hints.
func appendRenderedMarkdown(rows *[]docLine, anchor, prefix, body string, borderStyle lipgloss.Style, totalWidth, maxLines int, truncated bool, truncHint string) {
	bodyWidth := max(12, totalWidth-ansi.StringWidth(prefix)-1)
	rendered, cut := renderMarkdownLines(body, bodyWidth, maxLines)
	if cut {
		truncated = true
	}
	renderedPrefix := borderStyle.Render(prefix)
	for _, line := range rendered {
		if line == "" {
			*rows = append(*rows, docLine{text: renderedPrefix, anchor: anchor})
		} else {
			*rows = append(*rows, docLine{text: renderedPrefix + line, anchor: anchor})
		}
	}
	if truncated && truncHint != "" {
		wrappedHint := ansi.Hardwrap("… ("+truncHint+")", bodyWidth, true)
		for part := range strings.SplitSeq(wrappedHint, "\n") {
			*rows = append(*rows, docLine{text: renderedPrefix + muted.Render(part), anchor: anchor})
		}
	}
}

// appendPlainBlock wraps non-Markdown system/error notices with a card border prefix.
func appendPlainBlock(rows *[]docLine, anchor, prefix, text string, borderStyle lipgloss.Style, totalWidth, maxLines int) {
	bodyWidth := max(12, totalWidth-ansi.StringWidth(prefix)-1)
	renderedPrefix := borderStyle.Render(prefix)
	cleaned := CleanText(strings.TrimSpace(text))
	wrapped := strings.Split(ansi.Hardwrap(cleaned, bodyWidth, true), "\n")
	if maxLines > 0 && len(wrapped) > maxLines {
		wrapped = wrapped[:maxLines]
	}
	for _, part := range wrapped {
		*rows = append(*rows, docLine{text: renderedPrefix + part, anchor: anchor})
	}
}

const maxMarkdownNesting = 4

func renderMarkdownBlocks(rawLines []string, width int, c *mdCollector, depth int) {
	n := len(rawLines)
	for i := 0; i < n; {
		if c.full() {
			c.truncated = true
			return
		}
		line := sanitizeMarkdownLine(rawLines[i])
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			c.wantBlank()
			i++
			continue
		}

		// 1. Fenced code block (``` or ~~~)
		if fenceChar, fenceLen, info, ok := parseFenceOpen(line); ok {
			var codeLines []string
			i++
			for i < n {
				candidate := sanitizeMarkdownLine(rawLines[i])
				if isFenceClose(candidate, fenceChar, fenceLen) {
					i++
					break
				}
				codeLines = append(codeLines, candidate)
				i++
			}
			lang := strings.ToLower(firstWord(info))
			if lang == "mermaid" || lang == "mermaidjs" {
				diagLines := renderMermaidDiagram(strings.Join(codeLines, "\n"), width)
				for _, dl := range diagLines {
					if !c.emit(dl, width) {
						return
					}
				}
			} else {
				if !renderCodeBlock(lang, codeLines, width, c) {
					return
				}
			}
			continue
		}

		// 2. ATX heading (#..######)
		if level, headingText, ok := parseATXHeading(line); ok {
			if !renderHeading(level, headingText, width, c) {
				return
			}
			i++
			continue
		}

		// 3. Thematic break (---, ***, ___)
		if isThematicBreak(trimmed) {
			if !c.emit(mdRuleStyle.Render(strings.Repeat("─", width)), width) {
				return
			}
			i++
			continue
		}

		// 4. Blockquote (> ...)
		if isBlockquoteLine(line) && depth < maxMarkdownNesting {
			var qLines []string
			for i < n {
				ql := sanitizeMarkdownLine(rawLines[i])
				stripped, ok := stripBlockquotePrefix(ql)
				if !ok {
					break
				}
				qLines = append(qLines, stripped)
				i++
			}
			innerWidth := max(4, width-2)
			sub := &mdCollector{maxLines: remainingLines(c)}
			renderMarkdownBlocks(qLines, innerWidth, sub, depth+1)
			bar := mdQuoteBarStyle.Render("▎ ")
			for _, sl := range sub.lines {
				if sl == "" {
					if !c.emit(mdQuoteBarStyle.Render("▎"), width) {
						return
					}
					continue
				}
				if !c.emit(bar+mdQuoteTextStyle.Render(sl), width) {
					return
				}
			}
			if sub.truncated {
				c.truncated = true
				return
			}
			continue
		}

		// 5. GFM Pipe Table
		if i+1 < n {
			nextLine := sanitizeMarkdownLine(rawLines[i+1])
			if aligns, ok := parseTableDelimiter(nextLine); ok {
				headerCells := splitTableRow(line)
				if len(headerCells) > 0 {
					var bodyRows [][]string
					i += 2
					for i < n {
						rowLine := sanitizeMarkdownLine(rawLines[i])
						if strings.TrimSpace(rowLine) == "" || !strings.ContainsRune(rowLine, '|') {
							break
						}
						if _, _, _, isFence := parseFenceOpen(rowLine); isFence {
							break
						}
						bodyRows = append(bodyRows, splitTableRow(rowLine))
						i++
					}
					if !renderMarkdownTable(headerCells, aligns, bodyRows, width, c) {
						return
					}
					continue
				}
			}
		}

		// 6. List item (unordered, task, ordered)
		if item, ok := parseListItem(line); ok {
			if !renderListItem(item, width, c) {
				return
			}
			i++
			continue
		}

		// 7. Setext heading (next line is === or ---)
		if i+1 < n {
			nextTrim := strings.TrimSpace(sanitizeMarkdownLine(rawLines[i+1]))
			if level := parseSetextUnderline(nextTrim); level > 0 {
				if !renderHeading(level, trimmed, width, c) {
					return
				}
				i += 2
				continue
			}
		}

		// 8. Standard paragraph line (preserves line breaks in chat messages)
		rendered := renderInlineMarkdown(line)
		for _, wrapped := range wrapStyledLines(rendered, width) {
			if !c.emit(wrapped, width) {
				return
			}
		}
		i++
	}
}

func remainingLines(c *mdCollector) int {
	if c.maxLines <= 0 {
		return 0
	}
	rem := c.maxLines - len(c.lines)
	if c.pendingBlank {
		rem--
	}
	if rem < 1 {
		return 1
	}
	return rem
}

func firstWord(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func parseFenceOpen(line string) (byte, int, string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, "", false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(trimmed[count:])
	if ch == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	return ch, count, info, true
}

func isFenceClose(line string, ch byte, minLen int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < minLen {
		return false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	if count < minLen {
		return false
	}
	return strings.TrimSpace(trimmed[count:]) == ""
}

func parseATXHeading(line string) (int, string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, "", false
	}
	rest := trimmed[level:]
	if rest != "" && rest[0] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(rest)
	// Strip optional closing ### sequence.
	if idx := strings.LastIndex(text, " #"); idx >= 0 {
		suffix := strings.TrimSpace(text[idx+1:])
		if suffix != "" && strings.Trim(suffix, "#") == "" {
			text = strings.TrimSpace(text[:idx])
		}
	}
	return level, text, true
}

func parseSetextUnderline(trimmed string) int {
	if len(trimmed) < 3 {
		return 0
	}
	if strings.Trim(trimmed, "=") == "" {
		return 1
	}
	if strings.Trim(trimmed, "-") == "" {
		return 2
	}
	return 0
}

func isThematicBreak(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var ch rune
	count := 0
	for _, r := range trimmed {
		if r == ' ' {
			continue
		}
		if r != '-' && r != '*' && r != '_' {
			return false
		}
		if ch == 0 {
			ch = r
		} else if r != ch {
			return false
		}
		count++
	}
	return count >= 3
}

func isBlockquoteLine(line string) bool {
	trimmed := strings.TrimLeft(line, " ")
	return len(line)-len(trimmed) <= 3 && strings.HasPrefix(trimmed, ">")
}

func stripBlockquotePrefix(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, ">") {
		return "", false
	}
	rest := trimmed[1:]
	if strings.HasPrefix(rest, " ") {
		rest = rest[1:]
	}
	return rest, true
}

func renderHeading(level int, text string, width int, c *mdCollector) bool {
	prefixPlain := strings.Repeat("#", level) + " "
	style := mdH3Style
	switch level {
	case 1:
		style = mdH1Style
	case 2:
		style = mdH2Style
	}
	content := renderInlineWithBase(text, style)
	prefixW := len(prefixPlain)
	if width <= prefixW+2 {
		for _, part := range wrapStyledLines(mdHeadingMarkStyle.Render(prefixPlain)+content, width) {
			if !c.emit(part, width) {
				return false
			}
		}
		return true
	}
	wrapped := wrapStyledLines(content, width-prefixW)
	indent := strings.Repeat(" ", prefixW)
	for i, part := range wrapped {
		pfx := indent
		if i == 0 {
			pfx = mdHeadingMarkStyle.Render(prefixPlain)
		}
		if !c.emit(pfx+part, width) {
			return false
		}
	}
	return true
}

func renderCodeBlock(lang string, codeLines []string, width int, c *mdCollector) bool {
	label := "code"
	if lang != "" {
		label = lang
	}
	if width >= 10 {
		headPrefix := "╭─ " + label + " "
		fill := max(0, width-ansi.StringWidth(headPrefix)-1)
		top := headPrefix + strings.Repeat("─", fill) + "╮"
		if !c.emit(mdCodeFrameStyle.Render(clampRenderedLine(top, width)), width) {
			return false
		}
		innerWidth := max(1, width-2)
		bar := mdCodeFrameStyle.Render("│ ")
		if len(codeLines) == 0 {
			if !c.emit(bar, width) {
				return false
			}
		}
		for _, cl := range codeLines {
			if cl == "" {
				if !c.emit(bar, width) {
					return false
				}
				continue
			}
			wrapped := strings.Split(ansi.Hardwrap(cl, innerWidth, true), "\n")
			for _, part := range wrapped {
				if !c.emit(bar+mdCodeTextStyle.Render(part), width) {
					return false
				}
			}
		}
		bottom := "╰" + strings.Repeat("─", max(0, width-2)) + "╯"
		return c.emit(mdCodeFrameStyle.Render(clampRenderedLine(bottom, width)), width)
	}

	// Ultra-narrow fallback.
	for _, cl := range codeLines {
		wrapped := strings.Split(ansi.Hardwrap(cl, width, true), "\n")
		for _, part := range wrapped {
			if !c.emit(mdCodeTextStyle.Render(part), width) {
				return false
			}
		}
	}
	return true
}

type mdListItem struct {
	indent int
	marker string
	style  lipgloss.Style
	body   string
}

func parseListItem(line string) (mdListItem, bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	if len(trimmed) < 2 {
		return mdListItem{}, false
	}

	// Unordered / Task list: - / * / + followed by space.
	if (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && trimmed[1] == ' ' {
		body := trimmed[2:]
		if strings.HasPrefix(body, "[ ] ") {
			return mdListItem{indent: indent, marker: "☐ ", style: muted, body: body[4:]}, true
		}
		if strings.HasPrefix(body, "[x] ") || strings.HasPrefix(body, "[X] ") {
			return mdListItem{indent: indent, marker: "☑ ", style: good, body: body[4:]}, true
		}
		return mdListItem{indent: indent, marker: "• ", style: accent, body: body}, true
	}

	// Ordered list: digits followed by '.' or ')' and space.
	digits := 0
	for digits < len(trimmed) && digits < 6 && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+1 < len(trimmed) && (trimmed[digits] == '.' || trimmed[digits] == ')') && trimmed[digits+1] == ' ' {
		marker := trimmed[:digits+1] + " "
		return mdListItem{indent: indent, marker: marker, style: accent, body: trimmed[digits+2:]}, true
	}

	return mdListItem{}, false
}

func renderListItem(item mdListItem, width int, c *mdCollector) bool {
	nestSpaces := min(item.indent, max(0, width/3))
	lead := strings.Repeat(" ", nestSpaces)
	markerW := ansi.StringWidth(item.marker)
	prefixW := nestSpaces + markerW
	rendered := renderInlineMarkdown(item.body)
	if width <= prefixW+4 {
		for _, part := range wrapStyledLines(lead+item.style.Render(item.marker)+rendered, width) {
			if !c.emit(part, width) {
				return false
			}
		}
		return true
	}
	wrapped := wrapStyledLines(rendered, width-prefixW)
	contIndent := strings.Repeat(" ", prefixW)
	for i, part := range wrapped {
		pfx := contIndent
		if i == 0 {
			pfx = lead + item.style.Render(item.marker)
		}
		if !c.emit(pfx+part, width) {
			return false
		}
	}
	return true
}

type tableAlign uint8

const (
	alignLeft tableAlign = iota
	alignCenter
	alignRight
)

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	if !strings.ContainsRune(s, '|') {
		return nil
	}
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	var cells []string
	var cur strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && i+1 < len(s) && s[i+1] == '|' {
			escaped = true
			continue
		}
		if ch == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func parseTableDelimiter(line string) ([]tableAlign, bool) {
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return nil, false
	}
	aligns := make([]tableAlign, len(cells))
	for i, cell := range cells {
		cell = strings.TrimSpace(cell)
		if len(cell) < 2 {
			return nil, false
		}
		leftColon := strings.HasPrefix(cell, ":")
		rightColon := strings.HasSuffix(cell, ":")
		core := strings.Trim(cell, ":")
		if len(core) < 1 || strings.Trim(core, "-") != "" {
			return nil, false
		}
		if len(core) < 3 && !leftColon && !rightColon {
			return nil, false
		}
		switch {
		case leftColon && rightColon:
			aligns[i] = alignCenter
		case rightColon:
			aligns[i] = alignRight
		default:
			aligns[i] = alignLeft
		}
	}
	return aligns, true
}

func renderMarkdownTable(header []string, aligns []tableAlign, body [][]string, width int, c *mdCollector) bool {
	cols := max(len(header), len(aligns))
	for _, row := range body {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return true
	}
	// If terminal is too tiny for box borders (need at least 4*cols+1), render compact rows.
	if width < cols*4+1 {
		for rIdx := -1; rIdx < len(body); rIdx++ {
			var src []string
			if rIdx == -1 {
				src = header
			} else {
				src = body[rIdx]
			}
			line := strings.Join(src, " | ")
			if rIdx == -1 {
				line = mdTableHeaderStyle.Render(line)
			} else {
				line = renderInlineMarkdown(line)
			}
			for _, part := range wrapStyledLines(line, width) {
				if !c.emit(part, width) {
					return false
				}
			}
		}
		return true
	}

	normRow := func(r []string) []string {
		out := make([]string, cols)
		copy(out, r)
		return out
	}
	hdr := normRow(header)
	normAligns := make([]tableAlign, cols)
	copy(normAligns, aligns)
	rows := make([][]string, len(body))
	for i, r := range body {
		rows[i] = normRow(r)
	}

	// Render inline content for width calculation.
	hdrRendered := make([]string, cols)
	colWidths := make([]int, cols)
	for j := 0; j < cols; j++ {
		hdrRendered[j] = renderInlineWithBase(hdr[j], mdTableHeaderStyle)
		colWidths[j] = max(1, ansi.StringWidth(hdrRendered[j]))
	}
	bodyRendered := make([][]string, len(rows))
	for i, r := range rows {
		bodyRendered[i] = make([]string, cols)
		for j := 0; j < cols; j++ {
			bodyRendered[i][j] = renderInlineMarkdown(r[j])
			colWidths[j] = max(colWidths[j], ansi.StringWidth(bodyRendered[i][j]))
		}
	}

	// Shrink widest columns until total width <= available width.
	overhead := cols*3 + 1
	avail := max(cols, width-overhead)
	sumWidths := func() int {
		s := 0
		for _, w := range colWidths {
			s += w
		}
		return s
	}
	minCol := 3
	if avail < cols*minCol {
		minCol = 1
	}
	for sumWidths() > avail {
		widest := -1
		for j, w := range colWidths {
			if w > minCol && (widest < 0 || w > colWidths[widest]) {
				widest = j
			}
		}
		if widest < 0 {
			break
		}
		colWidths[widest]--
	}

	borderLine := func(left, mid, right string) string {
		var b strings.Builder
		b.WriteString(left)
		for j, w := range colWidths {
			if j > 0 {
				b.WriteString(mid)
			}
			b.WriteString(strings.Repeat("─", w+2))
		}
		b.WriteString(right)
		return mdTableBorderStyle.Render(b.String())
	}

	emitRow := func(cells []string) bool {
		wrapped := make([][]string, cols)
		height := 1
		for j := 0; j < cols; j++ {
			wrapped[j] = wrapStyledLines(cells[j], colWidths[j])
			height = max(height, len(wrapped[j]))
		}
		sep := mdTableBorderStyle.Render("│")
		for lineIdx := 0; lineIdx < height; lineIdx++ {
			var b strings.Builder
			b.WriteString(sep)
			for j := 0; j < cols; j++ {
				part := ""
				if lineIdx < len(wrapped[j]) {
					part = wrapped[j][lineIdx]
				}
				b.WriteByte(' ')
				b.WriteString(alignCell(part, colWidths[j], normAligns[j]))
				b.WriteByte(' ')
				b.WriteString(sep)
			}
			if !c.emit(b.String(), width) {
				return false
			}
		}
		return true
	}

	if !c.emit(borderLine("┌", "┬", "┐"), width) {
		return false
	}
	if !emitRow(hdrRendered) {
		return false
	}
	if !c.emit(borderLine("├", "┼", "┤"), width) {
		return false
	}
	for _, r := range bodyRendered {
		if !emitRow(r) {
			return false
		}
	}
	return c.emit(borderLine("└", "┴", "┘"), width)
}

func alignCell(text string, width int, align tableAlign) string {
	text = clampRenderedLine(text, width)
	pad := max(0, width-ansi.StringWidth(text))
	switch align {
	case alignRight:
		return strings.Repeat(" ", pad) + text
	case alignCenter:
		left := pad / 2
		return strings.Repeat(" ", left) + text + strings.Repeat(" ", pad-left)
	default:
		return text + strings.Repeat(" ", pad)
	}
}

func wrapStyledLines(styled string, width int) []string {
	if width <= 0 {
		return []string{""}
	}
	if styled == "" {
		return []string{""}
	}
	if ansi.StringWidth(styled) <= width {
		return []string{styled}
	}
	wrapped := ansi.Wordwrap(styled, width, "")
	var out []string
	for _, line := range strings.Split(wrapped, "\n") {
		if ansi.StringWidth(line) <= width {
			out = append(out, line)
			continue
		}
		hard := ansi.Hardwrap(line, width, true)
		out = append(out, strings.Split(hard, "\n")...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func renderInlineMarkdown(s string) string {
	return renderInlineWithBase(s, lipgloss.NewStyle())
}

func renderInlineWithBase(s string, base lipgloss.Style) string {
	hasBase := base.GetBold() || base.GetItalic() || base.GetUnderline() || base.GetForeground() != (lipgloss.NoColor{})
	emitPlain := func(b *strings.Builder, txt string) {
		if txt == "" {
			return
		}
		if hasBase {
			b.WriteString(base.Render(txt))
		} else {
			b.WriteString(txt)
		}
	}

	var b strings.Builder
	var plain strings.Builder
	flushPlain := func() {
		if plain.Len() > 0 {
			emitPlain(&b, plain.String())
			plain.Reset()
		}
	}

	n := len(s)
	for i := 0; i < n; {
		// Backslash escape of ASCII punctuation.
		if s[i] == '\\' && i+1 < n && isASCIIPunct(s[i+1]) {
			plain.WriteByte(s[i+1])
			i += 2
			continue
		}

		// Inline code span: `...` or ``...``
		if s[i] == '`' {
			ticks := 0
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			delim := s[i : i+ticks]
			if end := strings.Index(s[i+ticks:], delim); end >= 0 {
				code := s[i+ticks : i+ticks+end]
				if len(code) >= 2 && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				flushPlain()
				b.WriteString(mdInlineCodeStyle.Render(code))
				i += ticks + end + ticks
				continue
			}
		}

		// Image: ![alt](url)
		if s[i] == '!' && i+1 < n && s[i+1] == '[' {
			if label, _, nextIdx, ok := parseMarkdownLink(s, i+1); ok {
				flushPlain()
				if label == "" {
					b.WriteString(muted.Render("[img]"))
				} else {
					b.WriteString(muted.Render("[img: ") + link.Render(label) + muted.Render("]"))
				}
				i = nextIdx
				continue
			}
		}

		// Link: [label](url)
		if s[i] == '[' {
			if label, url, nextIdx, ok := parseMarkdownLink(s, i); ok {
				flushPlain()
				b.WriteString(renderInlineWithBase(label, link))
				if url != "" && url != label {
					b.WriteString(muted.Render(" (" + url + ")"))
				}
				i = nextIdx
				continue
			}
		}

		// Autolink: <https://...> or <http://...>
		if s[i] == '<' {
			if end := strings.IndexByte(s[i+1:], '>'); end > 0 {
				candidate := s[i+1 : i+1+end]
				if (strings.HasPrefix(candidate, "https://") || strings.HasPrefix(candidate, "http://")) && !strings.ContainsAny(candidate, " \t") {
					flushPlain()
					b.WriteString(link.Render(candidate))
					i += end + 2
					continue
				}
			}
		}

		// Strikethrough: ~~text~~
		if strings.HasPrefix(s[i:], "~~") {
			if end := findClosingDelim(s, i+2, "~~", false); end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(mdStrikeStyle.Render(inner))
					i = end + 2
					continue
				}
			}
		}

		// Bold+Italic: ***text***
		if strings.HasPrefix(s[i:], "***") {
			if end := findClosingDelim(s, i+3, "***", false); end >= 0 {
				inner := s[i+3 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBase(inner, mdBoldItalicStyle))
					i = end + 3
					continue
				}
			}
		}

		// Bold: **text** or __text__ (word-boundary guarded for _)
		if strings.HasPrefix(s[i:], "**") {
			if end := findClosingDelim(s, i+2, "**", false); end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBase(inner, mdBoldStyle))
					i = end + 2
					continue
				}
			}
		}
		if strings.HasPrefix(s[i:], "__") && isUnderscoreOpenBoundary(s, i) {
			if end := findClosingDelim(s, i+2, "__", true); end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBase(inner, mdBoldStyle))
					i = end + 2
					continue
				}
			}
		}

		// Italic: *text* or _text_ (word-boundary guarded for _)
		if s[i] == '*' && (i+1 < n && s[i+1] != ' ' && s[i+1] != '*') {
			if end := findSingleItalicEnd(s, i+1, '*'); end >= 0 {
				inner := s[i+1 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBase(inner, mdItalicStyle))
					i = end + 1
					continue
				}
			}
		}
		if s[i] == '_' && isUnderscoreOpenBoundary(s, i) && (i+1 < n && s[i+1] != ' ' && s[i+1] != '_') {
			if end := findSingleItalicEnd(s, i+1, '_'); end >= 0 {
				inner := s[i+1 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBase(inner, mdItalicStyle))
					i = end + 1
					continue
				}
			}
		}

		plain.WriteByte(s[i])
		i++
	}
	flushPlain()
	return b.String()
}

func isASCIIPunct(ch byte) bool {
	return strings.IndexByte("\\`*_{}[]()#+-.!|~<>", ch) >= 0
}

func isWordByte(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
}

func isUnderscoreOpenBoundary(s string, idx int) bool {
	return idx == 0 || !isWordByte(s[idx-1])
}

func isUnderscoreCloseBoundary(s string, endIdx int) bool {
	return endIdx >= len(s) || !isWordByte(s[endIdx])
}

func findClosingDelim(s string, start int, delim string, underscoreWordGuard bool) int {
	if start >= len(s) || s[start] == ' ' {
		return -1
	}
	for pos := start; pos+len(delim) <= len(s); pos++ {
		if s[pos] == '\\' && pos+1 < len(s) {
			pos++
			continue
		}
		if s[pos] == '`' {
			// Skip inline code span so delimiters inside code don't close emphasis.
			if end := strings.IndexByte(s[pos+1:], '`'); end >= 0 {
				pos += end + 1
				continue
			}
		}
		if strings.HasPrefix(s[pos:], delim) && pos > start && s[pos-1] != ' ' {
			if underscoreWordGuard && !isUnderscoreCloseBoundary(s, pos+len(delim)) {
				continue
			}
			return pos
		}
	}
	return -1
}

func findSingleItalicEnd(s string, start int, ch byte) int {
	for pos := start; pos < len(s); pos++ {
		if s[pos] == '\\' && pos+1 < len(s) {
			pos++
			continue
		}
		if s[pos] == '`' {
			if end := strings.IndexByte(s[pos+1:], '`'); end >= 0 {
				pos += end + 1
				continue
			}
		}
		if s[pos] == ch && pos > start && s[pos-1] != ' ' {
			if pos+1 < len(s) && s[pos+1] == ch {
				// Skip double marker ** / __ inside italic.
				pos++
				continue
			}
			if ch == '_' && !isUnderscoreCloseBoundary(s, pos+1) {
				continue
			}
			return pos
		}
	}
	return -1
}

func parseMarkdownLink(s string, start int) (label, url string, nextIdx int, ok bool) {
	if start >= len(s) || s[start] != '[' {
		return "", "", 0, false
	}
	closeBracket := -1
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				closeBracket = i
				break
			}
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", "", 0, false
	}
	parenDepth := 0
	closeParen := -1
	for i := closeBracket + 1; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '(' {
			parenDepth++
		} else if s[i] == ')' {
			parenDepth--
			if parenDepth == 0 {
				closeParen = i
				break
			}
		}
	}
	if closeParen < 0 {
		return "", "", 0, false
	}
	label = s[start+1 : closeBracket]
	url = strings.TrimSpace(s[closeBracket+2 : closeParen])
	if sp := strings.IndexByte(url, ' '); sp > 0 {
		url = url[:sp]
	}
	return label, url, closeParen + 1, true
}
