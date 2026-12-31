package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

const (
	streamSidebarWidth = 28
	streamDividerWidth = 3
)

type streamLayoutKey struct {
	snapVersion  int64
	bodyVersion  int64
	width        int
	pendingCount int
	query        string
	selected     string
	compact      bool
	follow       bool
}

func (m *model) inTeamChat() bool {
	return m.team != "" && m.panel == chatPanel
}

func (m *model) streamIsSplit(width, room int) bool {
	return width >= 104 && room >= 7
}

func (m *model) streamViewportWidth() int {
	width, height := max(1, m.width), max(1, m.height)
	header, footer, _ := m.frame(width, height)
	room := max(1, height-len(header)-len(footer))
	if m.streamIsSplit(width, room) {
		return max(24, width-streamSidebarWidth-streamDividerWidth)
	}
	return max(24, width)
}

func (m *model) visibleStreamMessages() []board.ChatMessage {
	query := strings.ToLower(strings.TrimSpace(string(m.streamQuery)))
	if query == "" {
		return m.snapshot.Chat
	}
	var out []board.ChatMessage
	// Search deterministically across projected snapshot fields only (never
	// dependent on which document bodies happen to reside in the 48-doc cache).
	for _, msg := range m.snapshot.Chat {
		if match(query, msg.SenderName, msg.SenderProvider, msg.SenderRole, msg.RecipientName, msg.Title, msg.Summary, msg.Stance, msg.Kind, msg.State, msg.Commit) {
			out = append(out, msg)
		}
	}
	return out
}

func (m *model) selectedStreamMessage() board.ChatMessage {
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		return board.ChatMessage{}
	}
	for _, msg := range msgs {
		if msg.ID == m.streamSelected {
			return msg
		}
	}
	return msgs[len(msgs)-1]
}

func (m *model) syncStreamSelection() {
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		m.streamSelected = ""
		return
	}
	if m.streamFollow {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Kind != "status" {
				m.streamSelected = msgs[i].ID
				return
			}
		}
		m.streamSelected = msgs[len(msgs)-1].ID
		return
	}
	for _, msg := range msgs {
		if msg.ID == m.streamSelected {
			return
		}
	}
	m.streamSelected = msgs[0].ID
}

func (m *model) syncStreamSelectionToViewport() {
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		m.streamSelected = ""
		return
	}
	if m.streamFollow {
		m.syncStreamSelection()
		return
	}
	lines := m.streamLines(m.streamViewportWidth())
	if len(lines) == 0 {
		return
	}
	idx := max(0, min(m.scroll, len(lines)-1))
	for i := idx; i < len(lines); i++ {
		if lines[i].anchor != "" {
			m.streamSelected = lines[i].anchor
			return
		}
	}
	for i := idx; i >= 0; i-- {
		if lines[i].anchor != "" {
			m.streamSelected = lines[i].anchor
			return
		}
	}
}

func (m *model) currentStreamAnchor() chatAnchor {
	lines := m.streamLines(m.streamViewportWidth())
	if len(lines) == 0 {
		return chatAnchor{}
	}
	idx := max(0, min(m.scroll, len(lines)-1))
	anchor := lines[idx].anchor
	if anchor == "" {
		return chatAnchor{}
	}
	start := idx
	for start > 0 && lines[start-1].anchor == anchor {
		start--
	}
	return chatAnchor{id: anchor, offset: idx - start}
}

func (m *model) restoreStreamAnchor(a chatAnchor, fallbackScroll int) {
	if a.id == "" {
		m.clampStreamScroll(fallbackScroll)
		return
	}
	lines := m.streamLines(m.streamViewportWidth())
	for i, line := range lines {
		if line.anchor != a.id {
			continue
		}
		end := i
		for end+1 < len(lines) && lines[end+1].anchor == a.id {
			end++
		}
		off := min(a.offset, max(0, end-i))
		m.clampStreamScroll(i + off)
		return
	}
	m.clampStreamScroll(fallbackScroll)
}

func (m *model) clampStreamScroll(target int) {
	last := max(0, len(m.streamLines(m.streamViewportWidth()))-m.pageSize())
	m.scroll = max(0, min(target, last))
}

func (m *model) snapStreamScroll() {
	if !m.inTeamChat() || !m.streamFollow {
		return
	}
	last := max(0, len(m.streamLines(m.streamViewportWidth()))-m.pageSize())
	m.scroll = last
	m.syncStreamSelection()
}

func (m *model) clampOrSnapStreamScroll() {
	if !m.inTeamChat() {
		return
	}
	if m.streamFollow {
		m.snapStreamScroll()
		return
	}
	m.clampStreamScroll(m.scroll)
}

func (m *model) restoreStreamViewport() {
	if !m.inTeamChat() {
		return
	}
	m.syncStreamSelection()
	if m.streamFollow {
		m.snapStreamScroll()
		return
	}
	if m.streamSelected != "" {
		m.restoreStreamAnchor(chatAnchor{id: m.streamSelected, offset: 0}, m.scroll)
		return
	}
	m.clampStreamScroll(m.scroll)
}

func (m *model) jumpStreamMessage(delta int) tea.Cmd {
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		return nil
	}
	prevFocus := m.streamVisibleFocusKey()
	cur := -1
	for i, msg := range msgs {
		if msg.ID == m.streamSelected {
			cur = i
			break
		}
	}
	if cur < 0 {
		if delta >= 0 {
			cur = 0
		} else {
			cur = len(msgs) - 1
		}
	} else {
		cur = max(0, min(cur+delta, len(msgs)-1))
	}
	m.streamSelected = msgs[cur].ID
	m.streamFollow = false
	lines := m.streamLines(m.streamViewportWidth())
	for i, line := range lines {
		if line.anchor == m.streamSelected {
			last := max(0, len(lines)-m.pageSize())
			m.scroll = max(0, min(i, last))
			if cur == len(msgs)-1 && m.scroll >= last {
				m.streamFollow = true
			}
			break
		}
	}
	return m.onStreamScrolled(prevFocus)
}

func (m *model) openStreamMessagePreview() tea.Cmd {
	msg := m.selectedStreamMessage()
	if msg.ID == "" {
		m.notice = "No message selected"
		return nil
	}
	m.streamSavedAnchor = m.currentStreamAnchor()
	m.streamSavedScroll = m.scroll
	m.streamSavedFollow = m.streamFollow
	m.streamSavedSelected = m.streamSelected
	m.streamHasSaved = true
	m.previewFrom = chatPanel

	if doc, ok := m.findDocument(msg.DocRef); ok {
		return m.preview(doc)
	}
	title := cmp.Or(CleanText(msg.Title), CleanText(msg.SenderName), "Message")
	if msg.Truncated && msg.ID != "" && msg.Kind != "status" {
		return m.preview(board.Document{
			Ref:   msg.ID,
			Kind:  "chat_message",
			Batch: m.team,
			Title: title,
		})
	}
	body := strings.TrimSpace(msg.Summary)
	if body == "" {
		body = "(empty message)"
	}
	m.previewDoc = board.Document{Ref: msg.ID, Title: title, Kind: msg.Kind}
	m.previewBody = body
	m.previewRows = nil
	m.previewWidth = 0
	m.switchView(previewPanel)
	return nil
}

func (m *model) returnToStreamChat() tea.Cmd {
	m.switchView(chatPanel)
	if m.streamHasSaved {
		m.streamFollow = m.streamSavedFollow
		m.streamSelected = m.streamSavedSelected
		m.streamHasSaved = false
		if m.streamFollow {
			m.snapStreamScroll()
		} else {
			m.restoreStreamAnchor(m.streamSavedAnchor, m.streamSavedScroll)
			// If the previously selected message/status disappeared while previewing,
			// resync cursor to the visible message at the restored viewport.
			found := false
			for _, msg := range m.visibleStreamMessages() {
				if msg.ID == m.streamSelected {
					found = true
					break
				}
			}
			if !found {
				m.syncStreamSelectionToViewport()
			}
		}
	} else {
		m.snapStreamScroll()
	}
	return m.loadChatDocs()
}

func (m *model) streamVisibleAnchors() (visible map[string]bool, visStart, totalLines int) {
	lines := m.streamLines(m.streamViewportWidth())
	totalLines = len(lines)
	if totalLines == 0 {
		return nil, 0, 0
	}
	page := max(1, m.pageSize())
	if m.streamFollow {
		visStart = max(0, totalLines-page)
	} else {
		visStart = max(0, min(m.scroll, totalLines-1))
	}
	visEnd := min(totalLines, visStart+page)
	visible = make(map[string]bool)
	for _, line := range lines[visStart:visEnd] {
		if line.anchor != "" {
			visible[line.anchor] = true
		}
	}
	return visible, visStart, totalLines
}

func (m *model) streamVisibleFocusKey() string {
	if !m.inTeamChat() {
		return ""
	}
	visible, _, _ := m.streamVisibleAnchors()
	if len(visible) == 0 {
		return ""
	}
	msgs := m.visibleStreamMessages()
	var anchors []string
	if m.streamFollow {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].DocRef != "" && visible[msgs[i].ID] {
				anchors = append(anchors, msgs[i].ID)
			}
		}
		return strings.Join(anchors, ",")
	}
	for _, msg := range msgs {
		if msg.DocRef != "" && visible[msg.ID] {
			anchors = append(anchors, msg.ID)
		}
	}
	return strings.Join(anchors, ",")
}

func (m *model) onStreamScrolled(prevFocus string) tea.Cmd {
	if !m.inTeamChat() {
		return nil
	}
	if m.streamVisibleFocusKey() == prevFocus {
		return nil
	}
	clear(m.chatDeferred)
	return m.loadChatDocs()
}

func (m *model) streamPriorityRefs() []string {
	if m.streamCompact {
		return nil
	}
	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		return nil
	}
	var desired []string
	add := func(ref string) {
		if ref == "" || len(desired) >= maxChatCacheDocs || slices.Contains(desired, ref) {
			return
		}
		desired = append(desired, ref)
	}
	visible, visStart, totalLines := m.streamVisibleAnchors()
	if m.streamSelected != "" {
		for _, msg := range msgs {
			if msg.ID == m.streamSelected && msg.DocRef != "" {
				add(msg.DocRef)
				break
			}
		}
	}
	if m.streamFollow {
		for i := len(msgs) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if msgs[i].DocRef != "" && visible[msgs[i].ID] {
				add(msgs[i].DocRef)
			}
		}
		for i := len(msgs) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if msgs[i].DocRef != "" {
				add(msgs[i].DocRef)
			}
		}
		return desired
	}
	firstVis, lastVis := -1, -1
	for i, msg := range msgs {
		if msg.DocRef != "" && visible[msg.ID] {
			if firstVis < 0 {
				firstVis = i
			}
			lastVis = i
		}
	}
	focusStart, focusEnd := len(msgs)-1, len(msgs)-1
	if firstVis >= 0 {
		focusStart, focusEnd = firstVis, lastVis
		for i := focusStart; i <= focusEnd && len(desired) < maxChatCacheDocs; i++ {
			add(msgs[i].DocRef)
		}
	} else {
		if visStart < totalLines/2 {
			focusStart, focusEnd = 0, 0
		}
		add(msgs[focusStart].DocRef)
	}
	for dist := 1; len(desired) < maxChatCacheDocs && (focusStart-dist >= 0 || focusEnd+dist < len(msgs)); dist++ {
		if focusEnd+dist < len(msgs) {
			add(msgs[focusEnd+dist].DocRef)
		}
		if focusStart-dist >= 0 {
			add(msgs[focusStart-dist].DocRef)
		}
	}
	return desired
}

func extractStreamDocBody(msg board.ChatMessage, raw string) string {
	switch msg.Kind {
	case "topic":
		return extractMarkdownSection(raw, "Topic")
	case "guidance":
		return extractMarkdownSection(raw, "Guidance")
	default:
		return strings.TrimSpace(raw)
	}
}

func (m *model) streamLines(width int) []docLine {
	width = max(24, width)
	query := strings.TrimSpace(string(m.streamQuery))
	key := streamLayoutKey{
		snapVersion:  m.snapshot.Team.Version,
		bodyVersion:  m.chatBodyVersion,
		width:        width,
		pendingCount: len(m.chatPending),
		query:        query,
		selected:     m.streamSelected,
		compact:      m.streamCompact,
		follow:       m.streamFollow,
	}
	if m.streamCachedLines != nil && m.streamCacheKey == key {
		return m.streamCachedLines
	}

	msgs := m.visibleStreamMessages()
	if len(msgs) == 0 {
		empty := "No messages yet"
		if query != "" {
			empty = "No matching messages"
		}
		rows := []docLine{{text: muted.Render(empty)}}
		m.streamCacheKey = key
		m.streamCachedLines = rows
		return rows
	}

	var rows []docLine
	appendWrapped := func(anchor, prefix, body string, style lipgloss.Style, maxLines int, truncated bool, fullHint string) {
		bodyWidth := max(12, width-ansi.StringWidth(prefix)-1)
		rest := strings.TrimRight(body, "\n")
		emitted := 0
		for {
			var rawLine string
			hasMore := false
			if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
				rawLine = rest[:nl]
				rest = rest[nl+1:]
				hasMore = true
			} else {
				rawLine = rest
				rest = ""
			}
			cleaned := CleanText(rawLine)
			if cleaned == "" {
				if maxLines > 0 && emitted >= maxLines {
					truncated = true
					break
				}
				rows = append(rows, docLine{text: style.Render(prefix), anchor: anchor})
				emitted++
			} else {
				wrapped := ansi.Hardwrap(cleaned, bodyWidth, true)
				for {
					var part string
					moreParts := false
					if nl := strings.IndexByte(wrapped, '\n'); nl >= 0 {
						part = wrapped[:nl]
						wrapped = wrapped[nl+1:]
						moreParts = true
					} else {
						part = wrapped
						wrapped = ""
					}
					if maxLines > 0 && emitted >= maxLines {
						truncated = true
						break
					}
					rows = append(rows, docLine{text: style.Render(prefix) + part, anchor: anchor})
					emitted++
					if !moreParts {
						break
					}
				}
				if maxLines > 0 && emitted >= maxLines && (hasMore || wrapped != "") {
					truncated = true
					break
				}
			}
			if !hasMore {
				break
			}
		}
		if truncated && fullHint != "" {
			wrappedHint := ansi.Hardwrap("… ("+fullHint+")", bodyWidth, true)
			for part := range strings.SplitSeq(wrappedHint, "\n") {
				rows = append(rows, docLine{text: style.Render(prefix) + muted.Render(part), anchor: anchor})
			}
		}
	}

	for i, msg := range msgs {
		if i > 0 {
			rows = append(rows, docLine{text: "", anchor: msg.ID})
		}
		selected := msg.ID == m.streamSelected
		borderStyle := muted
		prefix := "│ "
		if selected {
			borderStyle = accent
			prefix = "┃ "
		}

		if msg.Kind == "status" {
			speaker := CleanText(cmp.Or(msg.SenderName, shortID(msg.Sender), "Worker"))
			if msg.SenderProvider != "" && !strings.EqualFold(msg.SenderProvider, speaker) {
				speaker += " (" + CleanText(msg.SenderProvider) + ")"
			}
			var icon, statusText string
			switch msg.State {
			case "running":
				icon = accent.Render("●")
				statusText = accent.Render("Working…")
			case "assigned", "preparing":
				icon = accent.Render("○")
				statusText = accent.Render("Assigned…")
			case "waiting", "paused":
				icon = muted.Render("○")
				statusText = muted.Render("Queued…")
			case "awaiting_reply":
				icon = accent.Render("★")
				statusText = accent.Render("Awaiting Reply")
			case "blocked", "awaiting_result", "awaiting_plan", "awaiting_children", "integration_blocked", "stale":
				icon = notice.Render("▲")
				statusText = notice.Render(stateLabel(msg.State))
			case "failed":
				icon = danger.Render("✕")
				statusText = danger.Render("Failed")
			default:
				icon = muted.Render("○")
				statusText = muted.Render(stateLabel(msg.State))
			}
			header := icon + " " + primary.Render(speaker) + "  " + statusText
			if msg.Title != "" {
				header += muted.Render("  ·  " + CleanText(msg.Title))
			}
			if selected {
				header = accent.Render("▸ ") + header
			}
			rows = append(rows, docLine{text: header, anchor: msg.ID})
			if msg.Summary != "" {
				appendWrapped(msg.ID, prefix, msg.Summary, borderStyle, 16, false, "")
			}
			continue
		}

		fromMain := msg.SenderRole == "Main" || msg.Kind == "topic" || msg.Kind == "guidance" || msg.Kind == "assign"
		sender := CleanText(cmp.Or(msg.SenderName, shortID(msg.Sender), "Agent"))
		if !fromMain {
			var meta []string
			if msg.SenderProvider != "" && !strings.EqualFold(msg.SenderProvider, sender) {
				meta = append(meta, msg.SenderProvider)
			}
			if msg.SenderRole != "" && !strings.EqualFold(msg.SenderRole, sender) && !strings.EqualFold(msg.SenderRole, msg.SenderProvider) {
				meta = append(meta, msg.SenderRole)
			}
			if len(meta) > 0 {
				sender += " (" + CleanText(strings.Join(meta, "/")) + ")"
			}
		}
		recipient := CleanText(cmp.Or(msg.RecipientName, shortID(msg.Recipient)))

		var dirBadge string
		switch msg.Kind {
		case "topic":
			dirBadge = accent.Render("★")
			if !selected {
				borderStyle = accent
			}
		case "guidance":
			dirBadge = notice.Render("★")
			if !selected {
				borderStyle = notice
			}
		case "assign", "message":
			if fromMain {
				dirBadge = accent.Render("▶")
			} else {
				dirBadge = primary.Render("◀")
			}
		default:
			dirBadge = good.Render("◀")
		}

		header := dirBadge + " " + primary.Render(sender)
		if recipient != "" {
			header += muted.Render(" → ") + primary.Render(recipient)
		}
		if msg.Round > 0 {
			header += muted.Render(fmt.Sprintf("  R%d", msg.Round))
		}
		if msg.Stance != "" {
			header += "  " + stanceBadge(msg.Stance)
		}
		if msg.Commit != "" {
			sha := msg.Commit
			if len(sha) > 7 {
				sha = sha[:7]
			}
			header += "  " + good.Render("["+CleanText(sha)+"]")
		}
		if at := unixTime(msg.Time); !at.IsZero() {
			header += muted.Render("  " + at.Format("15:04:05"))
		}
		if selected {
			header = accent.Render("▸ ") + header
		}
		rows = append(rows, docLine{text: header, anchor: msg.ID})
		if msg.Title != "" && (msg.Kind == "assign" || msg.Kind == "topic" || msg.Kind == "guidance") {
			rows = append(rows, docLine{text: borderStyle.Render(prefix) + muted.Render(CleanText(msg.Title)), anchor: msg.ID})
		}

		body := strings.TrimSpace(msg.Summary)
		var errMsg string
		var deferredNotice bool
		var bodyTruncated bool
		if !m.streamCompact && msg.DocRef != "" {
			if loaded, ok := m.chatBodies[msg.DocRef]; ok {
				bodyTruncated = m.chatTruncated[msg.DocRef]
				if extracted := extractStreamDocBody(msg, loaded); extracted != "" {
					body = extracted
				} else if bodyTruncated && body == "" {
					body = "(leading whitespace truncated)"
				}
			} else if failMsg, failed := m.chatErrors[msg.DocRef]; failed {
				errMsg = failMsg
			} else if m.isChatRefLoading(msg.DocRef) {
				if body == "" {
					body = "Loading message…"
				}
			} else {
				deferredNotice = true
			}
		}
		if body == "" && errMsg == "" && !deferredNotice {
			body = "(empty message)"
		}
		hint := ""
		if msg.DocRef != "" {
			hint = "Enter for full document"
		} else if msg.Truncated {
			bodyTruncated = true
			hint = "Enter for full message"
		}
		if body != "" {
			maxLines := maxChatCardLines
			if m.streamCompact {
				maxLines = 4
			}
			appendWrapped(msg.ID, prefix, body, borderStyle, maxLines, bodyTruncated, hint)
		}
		if deferredNotice {
			appendWrapped(msg.ID, prefix, "Full body deferred by cache budget (press Enter to read full)", muted, 3, false, "")
		}
		if errMsg != "" {
			appendWrapped(msg.ID, prefix, "Preview error: "+errMsg+" (press R to retry)", notice, 4, false, "")
		}
	}

	m.streamCacheKey = key
	m.streamCachedLines = rows
	return rows
}

func (m *model) streamView(width, room int) []string {
	if room <= 0 {
		return nil
	}
	split := m.streamIsSplit(width, room)
	streamWidth := width
	if split {
		streamWidth = max(24, width-streamSidebarWidth-streamDividerWidth)
	}
	msgs := m.visibleStreamMessages()
	total := len(m.snapshot.Chat)
	modeLabel := "Full"
	if m.streamCompact {
		modeLabel = "Compact"
	}
	followLabel := "History"
	if m.streamFollow {
		followLabel = "Live tail"
	}
	countLabel := fmt.Sprintf("%d messages", len(msgs))
	if len(msgs) != total {
		countLabel = fmt.Sprintf("%d/%d matches", len(msgs), total)
	} else if m.snapshot.ChatTruncated && m.snapshot.ChatTotal > 0 {
		countLabel = fmt.Sprintf("latest %d of %d", len(msgs), m.snapshot.ChatTotal)
	}
	heading := accent.Render("CHAT") + muted.Render(fmt.Sprintf("  ·  %s  ·  %s  ·  %s", countLabel, modeLabel, followLabel))

	lines := m.streamLines(streamWidth)
	bodyRoom := max(0, room-1)
	start := min(m.scroll, max(0, len(lines)-bodyRoom))
	right := make([]string, 0, room)
	right = append(right, heading)
	for _, line := range lines[start:min(len(lines), start+bodyRoom)] {
		right = append(right, line.text)
	}
	if !split {
		return right
	}
	left := m.streamSidebar(streamSidebarWidth, room)
	rows := make([]string, 0, room)
	for i := 0; i < room; i++ {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		rows = append(rows, pad(l, streamSidebarWidth)+muted.Render(" │ ")+r)
	}
	return rows
}

func (m *model) streamSidebar(width, room int) []string {
	var rows []string
	rows = append(rows, accent.Render(fmt.Sprintf("WORKERS (%d)", len(m.snapshot.Workers))))
	if len(m.snapshot.Workers) == 0 {
		rows = append(rows, muted.Render("  No workers yet"))
	} else {
		for _, w := range m.snapshot.Workers {
			if len(rows) >= room {
				break
			}
			var dot string
			switch {
			case w.Busy || w.Starting:
				dot = accent.Render("●")
			case w.Online:
				dot = good.Render("●")
			default:
				dot = muted.Render("○")
			}
			label := CleanText(cmp.Or(w.Role, w.Name, w.Provider, shortID(w.ID)))
			activity := w.Activity()
			rows = append(rows, fitText(dot+" "+label+" "+muted.Render(activity), width))
		}
	}
	if len(rows)+2 < room {
		rows = append(rows, muted.Render(strings.Repeat("─", width)))
		rows = append(rows, accent.Render(fmt.Sprintf("TASKS (%d/%d)", m.snapshot.Team.Done, m.snapshot.Team.Total)))
		for _, t := range m.snapshot.Tasks {
			if len(rows) >= room {
				break
			}
			var dot string
			switch {
			case t.State == "done":
				dot = good.Render("✓")
			case t.State == "running":
				dot = accent.Render("●")
			case t.Hold || board.NeedsAttention(t.State):
				dot = notice.Render("▲")
			default:
				dot = muted.Render("○")
			}
			rows = append(rows, fitText(dot+" "+CleanText(t.Title), width))
		}
	}
	return rows
}
