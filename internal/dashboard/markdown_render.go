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
				diagLines := renderMermaidDiagram(strings.Join(codeLines, "\n"), width, remainingLines(c))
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
	hasLeadingPipe := strings.HasPrefix(s, "|")
	start := 0
	if hasLeadingPipe {
		start = 1
	}
	var cells []string
	var cur strings.Builder
	hasUnescapedPipe := hasLeadingPipe
	endedWithUnescapedPipe := false
	for i := start; i < len(s); {
		if s[i] == '\\' {
			bs := 0
			for i+bs < len(s) && s[i+bs] == '\\' {
				bs++
			}
			if i+bs < len(s) && s[i+bs] == '|' {
				if bs%2 == 1 {
					for k := 0; k < bs-1; k++ {
						cur.WriteByte('\\')
					}
					cur.WriteByte('|')
					i += bs + 1
					endedWithUnescapedPipe = false
					continue
				}
				for k := 0; k < bs; k++ {
					cur.WriteByte('\\')
				}
				i += bs
				continue
			}
			for k := 0; k < bs; k++ {
				cur.WriteByte('\\')
			}
			i += bs
			endedWithUnescapedPipe = false
			continue
		}
		if s[i] == '|' {
			hasUnescapedPipe = true
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			i++
			endedWithUnescapedPipe = (i == len(s))
			continue
		}
		cur.WriteByte(s[i])
		i++
		endedWithUnescapedPipe = false
	}
	if !hasUnescapedPipe {
		return nil
	}
	if !endedWithUnescapedPipe {
		cells = append(cells, strings.TrimSpace(cur.String()))
	}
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

func hasWideRune(styled string) bool {
	for _, r := range ansi.Strip(styled) {
		if r >= 0x80 && ansi.StringWidth(string(r)) > 1 {
			return true
		}
	}
	return false
}

func renderMarkdownTable(header []string, aligns []tableAlign, body [][]string, width int, c *mdCollector) bool {
	cols := max(len(header), len(aligns))
	for _, row := range body {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return true
	}

	renderCompact := func() bool {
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

	overhead := cols*3 + 1
	if width < overhead+cols {
		return renderCompact()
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

	// Render inline content for width and minimum wide-rune width calculation.
	hdrRendered := make([]string, cols)
	colWidths := make([]int, cols)
	minColWidths := make([]int, cols)
	for j := 0; j < cols; j++ {
		hdrRendered[j] = renderInlineWithBase(hdr[j], mdTableHeaderStyle)
		colWidths[j] = max(1, ansi.StringWidth(hdrRendered[j]))
		minColWidths[j] = 1
		if hasWideRune(hdrRendered[j]) {
			minColWidths[j] = 2
		}
	}
	bodyRendered := make([][]string, len(rows))
	for i, r := range rows {
		bodyRendered[i] = make([]string, cols)
		for j := 0; j < cols; j++ {
			bodyRendered[i][j] = renderInlineMarkdown(r[j])
			colWidths[j] = max(colWidths[j], ansi.StringWidth(bodyRendered[i][j]))
			if minColWidths[j] < 2 && hasWideRune(bodyRendered[i][j]) {
				minColWidths[j] = 2
			}
		}
	}

	minTotal := 0
	for _, mw := range minColWidths {
		minTotal += mw
	}
	if width < overhead+minTotal {
		return renderCompact()
	}

	// Shrink widest columns until total width <= available width without
	// crushing wide-rune columns below display width 2.
	avail := width - overhead
	sumWidths := func() int {
		s := 0
		for _, w := range colWidths {
			s += w
		}
		return s
	}
	targetMin := make([]int, cols)
	prefSum := 0
	for j := 0; j < cols; j++ {
		targetMin[j] = max(3, minColWidths[j])
		prefSum += targetMin[j]
	}
	if avail < prefSum {
		copy(targetMin, minColWidths)
	}
	for sumWidths() > avail {
		widest := -1
		for j, w := range colWidths {
			if w > targetMin[j] && (widest < 0 || w > colWidths[widest]) {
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

const maxInlineDepth = 4

func renderInlineMarkdown(s string) string {
	return renderInlineWithBaseDepth(s, lipgloss.NewStyle(), 0)
}

func renderInlineWithBase(s string, base lipgloss.Style) string {
	return renderInlineWithBaseDepth(s, base, 0)
}

// linkMatchIndex caches O(N) bracket and parenthesis matches for a string so
// arbitrarily many unmatched '[' characters never cause O(N^2) rescans.
type linkMatchIndex struct {
	built        bool
	hasCandidate bool
	bracketMatch map[int]int
	parenMatch   map[int]int
}

func (idx *linkMatchIndex) ensure(s string) {
	if idx.built {
		return
	}
	idx.built = true
	if !strings.Contains(s, "](") {
		return
	}
	idx.hasCandidate = true
	idx.bracketMatch = make(map[int]int)
	idx.parenMatch = make(map[int]int)
	var bStack []int
	var pStack []int
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		switch s[i] {
		case '[':
			bStack = append(bStack, i)
		case ']':
			if len(bStack) > 0 {
				open := bStack[len(bStack)-1]
				bStack = bStack[:len(bStack)-1]
				idx.bracketMatch[open] = i
			}
		case '(':
			pStack = append(pStack, i)
		case ')':
			if len(pStack) > 0 {
				open := pStack[len(pStack)-1]
				pStack = pStack[:len(pStack)-1]
				idx.parenMatch[open] = i
			}
		}
	}
}

func (idx *linkMatchIndex) parseAt(s string, start int) (label, url string, nextIdx int, ok bool) {
	if start >= len(s) || s[start] != '[' {
		return "", "", 0, false
	}
	idx.ensure(s)
	if !idx.hasCandidate {
		return "", "", 0, false
	}
	closeBracket, ok := idx.bracketMatch[start]
	if !ok || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", "", 0, false
	}
	closeParen, ok := idx.parenMatch[closeBracket+1]
	if !ok {
		return "", "", 0, false
	}
	label = s[start+1 : closeBracket]
	url = strings.TrimSpace(s[closeBracket+2 : closeParen])
	if sp := strings.IndexByte(url, ' '); sp > 0 {
		url = url[:sp]
	}
	return label, url, closeParen + 1, true
}

// backtickRunIndex indexes contiguous backtick runs by length once in O(N) so
// even descending unmatched run lengths (k, k-1, ..., 1) match in O(1) amortized.
type backtickRunIndex struct {
	built  bool
	byLen  map[int][]int
	cursor map[int]int
}

func (idx *backtickRunIndex) ensure(s string) {
	if idx.built {
		return
	}
	idx.built = true
	idx.byLen = make(map[int][]int)
	idx.cursor = make(map[int]int)
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		start := i
		for i < len(s) && s[i] == '`' {
			i++
		}
		runLen := i - start
		idx.byLen[runLen] = append(idx.byLen[runLen], start)
	}
}

func (idx *backtickRunIndex) nextAfter(s string, pos, ticks int) int {
	idx.ensure(s)
	positions := idx.byLen[ticks]
	c := idx.cursor[ticks]
	for c < len(positions) && positions[c] <= pos {
		c++
	}
	idx.cursor[ticks] = c
	if c < len(positions) {
		return positions[c]
	}
	return -1
}

func renderInlineWithBaseDepth(s string, base lipgloss.Style, depth int) string {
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
	if depth >= maxInlineDepth {
		if hasBase {
			return base.Render(s)
		}
		return s
	}

	var b strings.Builder
	var plain strings.Builder
	flushPlain := func() {
		if plain.Len() > 0 {
			emitPlain(&b, plain.String())
			plain.Reset()
		}
	}

	var (
		links         linkMatchIndex
		ticksIdx      backtickRunIndex
		noAngleClose  bool
		noStrike      bool
		noBoldItalic  bool
		noBoldStar    bool
		noBoldUnder   bool
		noItalicStar  bool
		noItalicUnder bool
	)

	n := len(s)
	for i := 0; i < n; {
		// Backslash escape of ASCII punctuation.
		if s[i] == '\\' && i+1 < n && isASCIIPunct(s[i+1]) {
			plain.WriteByte(s[i+1])
			i += 2
			continue
		}

		// Inline code span: `...` or ``...`` (strictly O(N) via backtickRunIndex)
		if s[i] == '`' {
			ticks := 0
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			if closePos := ticksIdx.nextAfter(s, i, ticks); closePos >= 0 {
				code := s[i+ticks : closePos]
				if len(code) >= 2 && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				flushPlain()
				b.WriteString(mdInlineCodeStyle.Render(code))
				i = closePos + ticks
				continue
			}
			// Emit the entire unmatched backtick run at once.
			plain.WriteString(s[i : i+ticks])
			i += ticks
			continue
		}

		// Image: ![alt](url)
		if s[i] == '!' && i+1 < n && s[i+1] == '[' {
			if label, _, nextIdx, ok := links.parseAt(s, i+1); ok {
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
			if label, url, nextIdx, ok := links.parseAt(s, i); ok {
				flushPlain()
				b.WriteString(renderInlineWithBaseDepth(label, link, depth+1))
				if url != "" && url != label {
					b.WriteString(muted.Render(" (" + url + ")"))
				}
				i = nextIdx
				continue
			}
		}

		// Autolink: <https://...> or <http://...>
		if s[i] == '<' && !noAngleClose && (strings.HasPrefix(s[i+1:], "https://") || strings.HasPrefix(s[i+1:], "http://")) {
			end := -1
			hitBad := false
			for j := i + 1; j < n; j++ {
				if s[j] == '>' {
					end = j
					break
				}
				if s[j] == ' ' || s[j] == '\t' || s[j] == '<' {
					hitBad = true
					break
				}
			}
			if end > i+1 {
				candidate := s[i+1 : end]
				flushPlain()
				b.WriteString(link.Render(candidate))
				i = end + 1
				continue
			}
			if !hitBad {
				noAngleClose = true
			}
		}

		// Strikethrough: ~~text~~
		if !noStrike && strings.HasPrefix(s[i:], "~~") {
			end, exhausted := findClosingDelim(s, i+2, "~~", false)
			if end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(mdStrikeStyle.Render(inner))
					i = end + 2
					continue
				}
			} else if exhausted {
				noStrike = true
			}
		}

		// Bold+Italic: ***text***
		if !noBoldItalic && strings.HasPrefix(s[i:], "***") {
			end, exhausted := findClosingDelim(s, i+3, "***", false)
			if end >= 0 {
				inner := s[i+3 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBaseDepth(inner, mdBoldItalicStyle, depth+1))
					i = end + 3
					continue
				}
			} else if exhausted {
				noBoldItalic = true
			}
		}

		// Bold: **text** or __text__ (word-boundary guarded for _)
		if !noBoldStar && strings.HasPrefix(s[i:], "**") {
			end, exhausted := findClosingDelim(s, i+2, "**", false)
			if end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBaseDepth(inner, mdBoldStyle, depth+1))
					i = end + 2
					continue
				}
			} else if exhausted {
				noBoldStar = true
			}
		}
		if !noBoldUnder && strings.HasPrefix(s[i:], "__") && isUnderscoreOpenBoundary(s, i) {
			end, exhausted := findClosingDelim(s, i+2, "__", true)
			if end >= 0 {
				inner := s[i+2 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBaseDepth(inner, mdBoldStyle, depth+1))
					i = end + 2
					continue
				}
			} else if exhausted {
				noBoldUnder = true
			}
		}

		// Italic: *text* or _text_ (word-boundary guarded for _)
		if !noItalicStar && s[i] == '*' && (i+1 < n && s[i+1] != ' ' && s[i+1] != '*') {
			end, exhausted := findSingleItalicEnd(s, i+1, '*')
			if end >= 0 {
				inner := s[i+1 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBaseDepth(inner, mdItalicStyle, depth+1))
					i = end + 1
					continue
				}
			} else if exhausted {
				noItalicStar = true
			}
		}
		if !noItalicUnder && s[i] == '_' && isUnderscoreOpenBoundary(s, i) && (i+1 < n && s[i+1] != ' ' && s[i+1] != '_') {
			end, exhausted := findSingleItalicEnd(s, i+1, '_')
			if end >= 0 {
				inner := s[i+1 : end]
				if inner != "" {
					flushPlain()
					b.WriteString(renderInlineWithBaseDepth(inner, mdItalicStyle, depth+1))
					i = end + 1
					continue
				}
			} else if exhausted {
				noItalicUnder = true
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

func findClosingDelim(s string, start int, delim string, underscoreWordGuard bool) (int, bool) {
	if start >= len(s) || s[start] == ' ' {
		return -1, false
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
			return pos, false
		}
	}
	return -1, true
}

func findSingleItalicEnd(s string, start int, ch byte) (int, bool) {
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
			return pos, false
		}
	}
	return -1, true
}
