package dashboard

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

const (
	streamSidebarWidth   = 28
	streamDividerWidth   = 3
	maxStreamOlderBuffer = 5000
	streamPageSize       = 500
)

type streamLayoutKey struct {
	snapVersion  int64
	olderVersion int64
	bodyVersion  int64
	collapseVer  int64
	width        int
	pendingCount int
	query        string
	selected     string
	compact      bool
	follow       bool
	hasMore      bool
	hasNewer     bool
	pageLoading  int8
	detached     bool
}

func (m *model) inTeamChat() bool {
	return m.team != "" && m.panel == chatPanel
}

func (m *model) streamIsSplit(width, height int) bool {
	return width >= 104 && height >= 14
}

func (m *model) streamViewportWidth() int {
	width, height := max(1, m.width), max(1, m.height)
	if m.streamIsSplit(width, height) {
		return max(24, width-streamSidebarWidth-streamDividerWidth)
	}
	return max(24, width)
}

func (m *model) streamBufferCap() int {
	if m.streamMaxBuffer > 0 {
		return m.streamMaxBuffer
	}
	return maxStreamOlderBuffer
}

func (m *model) allStreamMessages() []board.ChatMessage {
	if m.streamDetached {
		return m.streamOlder
	}
	if len(m.streamOlder) == 0 {
		return m.snapshot.Chat
	}
	snapIDs := make(map[string]bool, len(m.snapshot.Chat))
	for _, msg := range m.snapshot.Chat {
		snapIDs[msg.ID] = true
	}
	out := make([]board.ChatMessage, 0, len(m.streamOlder)+len(m.snapshot.Chat))
	for _, msg := range m.streamOlder {
		if !snapIDs[msg.ID] {
			out = append(out, msg)
		}
	}
	out = append(out, m.snapshot.Chat...)
	return out
}

func (m *model) cancelStreamPageLoad() {
	m.streamPageReqID++
	m.streamPagePending = 0
	if m.streamPageCancel != nil {
		m.streamPageCancel()
		m.streamPageCancel = nil
	}
	if m.streamPageLoading != 0 {
		m.streamPageLoading = 0
		m.streamOlderVersion++
	}
}

func (m *model) reattachStreamToLiveTail() {
	m.cancelStreamPageLoad()
	staleAttached := len(m.streamOlder) > 0 && m.streamBufferVersion != m.snapshot.Team.Version
	if !m.streamDetached && !m.streamHasNewer && !staleAttached {
		return
	}
	m.streamDetached = false
	m.streamHasNewer = false
	m.streamNewerCursor = ""
	m.streamOlder = nil
	m.streamBufferVersion = -1
	m.streamHasMore = m.snapshot.ChatTruncated
	m.streamOlderCursor = m.snapshot.ChatCursor
	m.streamOlderVersion++
}

func firstHistoryID(msgs []board.ChatMessage) string {
	for _, msg := range msgs {
		if msg.Kind != "status" {
			return msg.ID
		}
	}
	return ""
}

func countHistory(msgs []board.ChatMessage) int {
	n := 0
	for _, msg := range msgs {
		if msg.Kind != "status" {
			n++
		}
	}
	return n
}

func (m *model) reconcileStreamPagination(prevSnap board.Snapshot, effAnchor chatAnchor, effFollow bool) {
	if m.streamDetached {
		return
	}
	if len(m.streamOlder) == 0 && m.streamPageLoading == 0 {
		m.streamHasMore = m.snapshot.ChatTruncated
		m.streamOlderCursor = m.snapshot.ChatCursor
		return
	}
	if len(prevSnap.Chat) == 0 {
		return
	}
	prevPrefix := prevSnap.ChatTotal - countHistory(prevSnap.Chat)
	newPrefix := m.snapshot.ChatTotal - countHistory(m.snapshot.Chat)
	// The historical prefix before snapshot.Chat is intact only when the first
	// live row ID, prefix row count, truncation flag, and older cursor are all
	// unchanged. Interior cancellations inside snapshot.Chat keep all four
	// identical and vanish automatically without disturbing streamOlder.
	if firstHistoryID(prevSnap.Chat) == firstHistoryID(m.snapshot.Chat) &&
		prevPrefix == newPrefix &&
		prevSnap.ChatTruncated == m.snapshot.ChatTruncated &&
		prevSnap.ChatCursor == m.snapshot.ChatCursor {
		return
	}
	// The historical prefix changed (either rolled forward, shrank because an
	// older unread assignment was cancelled, or became non-truncated). Fence
	// any in-flight page load immediately.
	m.cancelStreamPageLoad()
	inOlder := false
	if !effFollow && effAnchor.id != "" {
		for _, msg := range m.streamOlder {
			if msg.ID == effAnchor.id {
				inOlder = true
				break
			}
		}
	}
	// Detach streamOlder only when the prefix did NOT shrink (no older item was
	// withdrawn), older history still exists, and the user is reading inside it.
	if m.snapshot.ChatTruncated && newPrefix >= prevPrefix && inOlder &&
		len(m.streamOlder) > 0 && m.streamOlder[len(m.streamOlder)-1].Cursor != "" {
		m.streamDetached = true
		m.streamHasNewer = true
		m.streamNewerCursor = m.streamOlder[len(m.streamOlder)-1].Cursor
		m.streamOlderVersion++
		return
	}
	m.streamOlder = nil
	m.streamBufferVersion = -1
	m.streamHasMore = m.snapshot.ChatTruncated
	m.streamOlderCursor = m.snapshot.ChatCursor
	m.streamOlderVersion++
}

func effectivePageVersion(page board.ChatPage, reqSnapVersion int64) int64 {
	if page.Version > 0 {
		return page.Version
	}
	return reqSnapVersion
}

func (m *model) recordStreamBufferVersion(wasEmpty bool, pageVer int64) {
	if wasEmpty {
		m.streamBufferVersion = pageVer
	} else if m.streamBufferVersion != pageVer {
		m.streamBufferVersion = -1
	}
	if pageVer != m.snapshot.Team.Version {
		m.streamBufferVersion = -1
	}
}

func (m *model) prependOlderChatPage(page board.ChatPage, reqSnapVersion int64) {
	wasEmpty := len(m.streamOlder) == 0 && !m.streamDetached
	m.recordStreamBufferVersion(wasEmpty, effectivePageVersion(page, reqSnapVersion))
	// Combine newly fetched older rows with our current historical window so
	// the requested older rows are ALWAYS kept even when exceeding buffer cap.
	var currentHist []board.ChatMessage
	for _, msg := range m.allStreamMessages() {
		if msg.Kind != "status" {
			currentHist = append(currentHist, msg)
		}
	}
	existing := make(map[string]bool, len(currentHist))
	for _, msg := range currentHist {
		existing[msg.ID] = true
	}
	fresh := make([]board.ChatMessage, 0, len(page.Messages))
	for _, msg := range page.Messages {
		if msg.Kind == "status" || existing[msg.ID] {
			continue
		}
		existing[msg.ID] = true
		fresh = append(fresh, msg)
	}
	combined := append(fresh, currentHist...)
	capLimit := m.streamBufferCap()
	if len(combined) > capLimit {
		// Evict from the NEWEST end (tail) so the requested older rows remain
		// reachable, and record NextCursor so scrolling back down refetches
		// the evicted tail seamlessly.
		kept := combined[:capLimit]
		m.streamOlder = kept
		m.streamDetached = true
		m.streamFollow = false
		m.streamSavedFollow = false
		m.streamHasNewer = true
		if len(kept) > 0 {
			m.streamNewerCursor = kept[len(kept)-1].Cursor
		}
	} else if m.streamDetached {
		m.streamOlder = combined
	} else {
		snapIDs := make(map[string]bool, len(m.snapshot.Chat))
		for _, msg := range m.snapshot.Chat {
			snapIDs[msg.ID] = true
		}
		var olderOnly []board.ChatMessage
		for _, msg := range combined {
			if !snapIDs[msg.ID] {
				olderOnly = append(olderOnly, msg)
			}
		}
		m.streamOlder = olderOnly
	}
	m.streamHasMore = page.HasMore
	m.streamOlderCursor = page.Cursor
	if effectivePageVersion(page, reqSnapVersion) == m.snapshot.Team.Version && page.Total > m.snapshot.ChatTotal {
		m.snapshot.ChatTotal = page.Total
	}
	m.streamOlderVersion++
}

func (m *model) appendNewerChatPage(page board.ChatPage, reqSnapVersion int64) {
	wasEmpty := len(m.streamOlder) == 0
	m.recordStreamBufferVersion(wasEmpty, effectivePageVersion(page, reqSnapVersion))
	existing := make(map[string]bool, len(m.streamOlder))
	for _, msg := range m.streamOlder {
		existing[msg.ID] = true
	}
	fresh := make([]board.ChatMessage, 0, len(page.Messages))
	for _, msg := range page.Messages {
		if msg.Kind == "status" || existing[msg.ID] {
			continue
		}
		existing[msg.ID] = true
		fresh = append(fresh, msg)
	}
	combined := append(m.streamOlder, fresh...)
	capLimit := m.streamBufferCap()
	if len(combined) > capLimit {
		kept := combined[len(combined)-capLimit:]
		m.streamOlder = kept
		if len(kept) > 0 && kept[0].Cursor != "" {
			m.streamHasMore = true
			m.streamOlderCursor = kept[0].Cursor
		}
	} else {
		m.streamOlder = combined
	}
	if !page.HasNewer {
		// Reached the newest end of history: reattach cleanly to live snapshot.Chat.
		// Keep pre-overlap rows ONLY when EVERY page across the entire buffered
		// window matches the current live snapshot revision; if any earlier or
		// current page came from an older revision, reset cleanly to snapshot.Chat
		// so no cancelled assignment from any prior page can ever be resurrected.
		if m.streamBufferVersion == m.snapshot.Team.Version && m.streamBufferVersion > 0 {
			firstLive := firstHistoryID(m.snapshot.Chat)
			overlap := -1
			for i, msg := range m.streamOlder {
				if msg.ID == firstLive && firstLive != "" {
					overlap = i
					break
				}
			}
			if overlap > 0 {
				m.streamOlder = m.streamOlder[:overlap]
			} else {
				m.streamOlder = nil
			}
		} else {
			m.streamOlder = nil
		}
		if len(m.streamOlder) == 0 {
			m.streamBufferVersion = -1
			m.streamHasMore = m.snapshot.ChatTruncated
			m.streamOlderCursor = m.snapshot.ChatCursor
		} else if m.streamOlder[0].Cursor != "" {
			m.streamOlderCursor = m.streamOlder[0].Cursor
		}
		m.streamDetached = false
		m.streamHasNewer = false
		m.streamNewerCursor = ""
	} else {
		m.streamHasNewer = page.HasNewer
		m.streamNewerCursor = page.NextCursor
	}
	if effectivePageVersion(page, reqSnapVersion) == m.snapshot.Team.Version && page.Total > m.snapshot.ChatTotal {
		m.snapshot.ChatTotal = page.Total
	}
	m.streamOlderVersion++
}

func (m *model) loadOlderChatPage() tea.Cmd {
	if !m.inTeamChat() || !m.streamHasMore || m.streamPageLoading != 0 || m.streamOlderCursor == "" || m.problem != nil {
		return nil
	}
	if m.streamPageBusy {
		// A cancelled RPC is still unwinding; queue this load so actual RPCs
		// stay strictly serialized and never stack concurrent server scans.
		m.streamPagePending = -1
		m.streamPageLoading = -1
		m.streamOlderVersion++
		return nil
	}
	m.streamPageReqID++
	m.streamPageLoading = -1
	m.streamPageBusy = true
	m.streamOlderVersion++
	reqCtx, cancel := context.WithTimeout(m.request, 6*time.Second)
	m.streamPageCancel = cancel
	client, team, generation, reqID, snapVersion, cursor := m.client, m.team, m.generation, m.streamPageReqID, m.snapshot.Team.Version, m.streamOlderCursor
	return func() tea.Msg {
		defer cancel()
		page, err := client.ChatPage(reqCtx, team, cursor, "", streamPageSize)
		return chatPageMsg{team: team, generation: generation, reqID: reqID, snapVersion: snapVersion, newer: false, page: page, err: err}
	}
}

func (m *model) loadNewerChatPage() tea.Cmd {
	if !m.inTeamChat() || !m.streamHasNewer || m.streamPageLoading != 0 || m.streamNewerCursor == "" || m.problem != nil {
		return nil
	}
	if m.streamPageBusy {
		m.streamPagePending = 1
		m.streamPageLoading = 1
		m.streamOlderVersion++
		return nil
	}
	m.streamPageReqID++
	m.streamPageLoading = 1
	m.streamPageBusy = true
	m.streamOlderVersion++
	reqCtx, cancel := context.WithTimeout(m.request, 6*time.Second)
	m.streamPageCancel = cancel
	client, team, generation, reqID, snapVersion, cursor := m.client, m.team, m.generation, m.streamPageReqID, m.snapshot.Team.Version, m.streamNewerCursor
	return func() tea.Msg {
		defer cancel()
		page, err := client.ChatPage(reqCtx, team, "", cursor, streamPageSize)
		return chatPageMsg{team: team, generation: generation, reqID: reqID, snapVersion: snapVersion, newer: true, page: page, err: err}
	}
}

func (m *model) visibleStreamMessages() []board.ChatMessage {
	all := m.allStreamMessages()
	query := strings.ToLower(strings.TrimSpace(string(m.streamQuery)))
	if query == "" {
		return all
	}
	var out []board.ChatMessage
	// Search deterministically across projected snapshot fields only (never
	// dependent on which document bodies happen to reside in the 48-doc cache).
	for _, msg := range all {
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
		visible, _, _ := m.streamVisibleAnchors()
		if len(visible) > 0 {
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Kind != "status" && visible[msgs[i].ID] {
					m.streamSelected = msgs[i].ID
					return
				}
			}
			for i := len(msgs) - 1; i >= 0; i-- {
				if visible[msgs[i].ID] {
					m.streamSelected = msgs[i].ID
					return
				}
			}
		}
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
		// Unanchored top banner or inter-card separator: anchor to the first
		// visible card below with a negative screen-relative offset so
		// prepending older pages keeps that card pinned to the exact same row.
		for j := idx + 1; j < len(lines); j++ {
			if lines[j].anchor != "" {
				return chatAnchor{id: lines[j].anchor, offset: idx - j}
			}
		}
		for j := idx - 1; j >= 0; j-- {
			if lines[j].anchor != "" {
				start := j
				for start > 0 && lines[start-1].anchor == lines[j].anchor {
					start--
				}
				return chatAnchor{id: lines[j].anchor, offset: j - start}
			}
		}
		return chatAnchor{}
	}
	start := idx
	for start > 0 && lines[start-1].anchor == anchor {
		start--
	}
	return chatAnchor{id: anchor, offset: idx - start}
}

func (m *model) restoreStreamAnchor(a chatAnchor, fallbackScroll int) bool {
	if a.id == "" {
		m.clampStreamScroll(fallbackScroll)
		return false
	}
	lines := m.streamLines(m.streamViewportWidth())
	for i, line := range lines {
		if line.anchor != a.id {
			continue
		}
		if a.offset < 0 {
			m.clampStreamScroll(max(0, i+a.offset))
			return true
		}
		end := i
		for end+1 < len(lines) && lines[end+1].anchor == a.id {
			end++
		}
		off := min(a.offset, max(0, end-i))
		m.clampStreamScroll(i + off)
		return true
	}
	m.clampStreamScroll(fallbackScroll)
	return false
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

func (m *model) saveStreamViewport() {
	m.streamSavedAnchor = m.currentStreamAnchor()
	m.streamSavedScroll = m.scroll
	m.streamSavedFollow = m.streamFollow
	m.streamSavedSelected = m.streamSelected
	m.streamSavedSelectedVisible = m.streamSelectionVisible()
	m.streamHasSaved = true
}

func (m *model) reconcileSavedStreamViewport(newer bool) {
	if !m.streamHasSaved {
		return
	}
	msgs := m.allStreamMessages()
	anchorPresent := false
	if m.streamSavedAnchor.id != "" {
		for _, msg := range msgs {
			if msg.ID == m.streamSavedAnchor.id {
				anchorPresent = true
				break
			}
		}
	}
	if anchorPresent {
		return
	}
	if newer && !m.streamSavedFollow {
		firstID := firstHistoryID(msgs)
		m.streamSavedAnchor = chatAnchor{id: firstID, offset: 0}
		m.streamSavedScroll = 0
		m.streamSavedSelected = firstID
		m.streamSavedSelectedVisible = firstID != ""
	} else if !newer && m.streamDetached {
		m.streamSavedFollow = false
		m.streamSavedAnchor = chatAnchor{}
		m.streamSavedScroll = 0
		m.streamSavedSelected = ""
		m.streamSavedSelectedVisible = false
	}
}

func (m *model) streamSelectionVisible() bool {
	if !m.inTeamChat() || m.streamSelected == "" {
		return false
	}
	visible, _, _ := m.streamVisibleAnchors()
	return visible[m.streamSelected]
}

func (m *model) keepStreamSelectionVisible(wasVisible bool) {
	if !m.inTeamChat() || m.streamFollow {
		return
	}
	if m.streamSelectionVisible() {
		return
	}
	if wasVisible && m.streamSelected != "" {
		lines := m.streamLines(m.streamViewportWidth())
		first, lastCard := -1, -1
		for i, l := range lines {
			if l.anchor == m.streamSelected {
				if first < 0 {
					first = i
				}
				lastCard = i
			}
		}
		if first >= 0 {
			page := max(1, m.pageSize())
			if lastCard >= m.scroll+page {
				m.clampStreamScroll(max(0, lastCard-page+1))
			} else if first < m.scroll {
				m.clampStreamScroll(first)
			}
			if m.streamSelectionVisible() {
				return
			}
		}
	}
	m.ensureStreamSelectionVisible()
}

func (m *model) ensureStreamSelectionVisible() {
	if !m.inTeamChat() || m.streamFollow {
		return
	}
	visible, _, _ := m.streamVisibleAnchors()
	if len(visible) == 0 {
		m.syncStreamSelection()
		return
	}
	if m.streamSelected == "" || !visible[m.streamSelected] {
		m.syncStreamSelectionToViewport()
	}
}

func (m *model) restoreStreamViewport() {
	if !m.inTeamChat() {
		return
	}
	if m.streamHasSaved {
		m.streamFollow = m.streamSavedFollow
		m.streamSelected = m.streamSavedSelected
		wasVisible := m.streamSavedSelectedVisible
		anchor := m.streamSavedAnchor
		savedScroll := m.streamSavedScroll
		m.streamHasSaved = false
		if m.streamFollow {
			m.snapStreamScroll()
			return
		}
		m.restoreStreamAnchor(anchor, savedScroll)
		m.keepStreamSelectionVisible(wasVisible)
		return
	}
	m.syncStreamSelection()
	if m.streamFollow {
		m.snapStreamScroll()
		return
	}
	if m.streamSelected != "" {
		m.restoreStreamAnchor(chatAnchor{id: m.streamSelected, offset: 0}, m.scroll)
		m.ensureStreamSelectionVisible()
		return
	}
	m.clampStreamScroll(m.scroll)
	m.ensureStreamSelectionVisible()
}

func (m *model) jumpStreamMessage(delta int) tea.Cmd {
	return m.jumpStreamMessageMode(delta, false)
}

func (m *model) jumpStreamMessageWrap(delta int) tea.Cmd {
	return m.jumpStreamMessageMode(delta, true)
}

func (m *model) jumpStreamMessageMode(delta int, wrap bool) tea.Cmd {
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
	} else if wrap {
		cur = (cur + delta%len(msgs) + len(msgs)) % len(msgs)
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
			break
		}
	}
	dir := 0
	if delta < 0 {
		dir = -1
	} else if delta > 0 {
		dir = 1
	}
	return m.onStreamScrolled(prevFocus, dir)
}

func (m *model) toggleStreamMessageFold(id string) tea.Cmd {
	if !m.inTeamChat() || id == "" {
		return nil
	}
	if m.streamCollapsed == nil {
		m.streamCollapsed = make(map[string]bool)
	}
	anchor := m.currentStreamAnchor()
	prevScroll := m.scroll
	wasFollowing := m.streamFollow
	selectedVisible := !wasFollowing && m.streamSelectionVisible()
	nextCollapsed := !m.streamCollapsed[id]
	if nextCollapsed {
		m.streamCollapsed[id] = true
	} else {
		delete(m.streamCollapsed, id)
	}
	m.streamCollapseVer++
	if wasFollowing {
		m.snapStreamScroll()
	} else {
		m.restoreStreamAnchor(anchor, prevScroll)
		m.keepStreamSelectionVisible(selectedVisible)
	}
	if !nextCollapsed {
		clear(m.chatDeferred)
		return m.loadChatDocs()
	}
	return nil
}

func (m *model) handleStreamClick(x, y int) tea.Cmd {
	if !m.inTeamChat() {
		return nil
	}
	width, height := max(1, m.width), max(1, m.height)
	header, footer, _ := m.frame(width, height)
	room := max(0, height-len(header)-len(footer))
	if room <= 1 || x < 0 || x >= width {
		return nil
	}
	split := m.streamIsSplit(width, max(m.height, room))
	streamWidth := width
	if split {
		if x < streamSidebarWidth+streamDividerWidth {
			return nil
		}
		streamWidth = max(24, width-streamSidebarWidth-streamDividerWidth)
	}
	row := y - len(header) - 1
	bodyRoom := room - 1
	if row < 0 || row >= bodyRoom {
		return nil
	}
	lines := m.streamLines(streamWidth)
	start := min(m.scroll, max(0, len(lines)-bodyRoom))
	idx := start + row
	if idx < 0 || idx >= len(lines) {
		return nil
	}
	anchor := lines[idx].anchor
	if anchor == "" {
		return nil
	}
	m.streamSelected = anchor
	return m.toggleStreamMessageFold(anchor)
}

func (m *model) openStreamMessagePreview() tea.Cmd {
	msg := m.selectedStreamMessage()
	if msg.ID == "" {
		m.notice = "No message selected"
		return nil
	}
	m.saveStreamViewport()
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
	m.restoreStreamViewport()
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

func (m *model) onStreamScrolled(prevFocus string, dir int) tea.Cmd {
	if !m.inTeamChat() {
		return nil
	}
	var cmds []tea.Cmd
	last := max(0, len(m.streamLines(m.streamViewportWidth()))-m.pageSize())
	// When both edges coincide (e.g. a filtered single-screen detached window
	// where scroll == last == 0), follow the user's motion direction so Down/J
	// loads newer history while Up/K loads older history.
	if dir <= 0 && !m.streamFollow && m.scroll == 0 && m.streamHasMore {
		if cmd := m.loadOlderChatPage(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	} else if dir >= 0 && m.streamHasNewer && m.scroll >= last {
		if cmd := m.loadNewerChatPage(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if m.streamVisibleFocusKey() != prevFocus {
		if cmd := m.scheduleChatDocs(true, false); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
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
			if msg.ID == m.streamSelected && msg.DocRef != "" && !m.streamCollapsed[msg.ID] {
				add(msg.DocRef)
				break
			}
		}
	}
	if m.streamFollow {
		for i := len(msgs) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if msgs[i].DocRef != "" && !m.streamCollapsed[msgs[i].ID] && visible[msgs[i].ID] {
				add(msgs[i].DocRef)
			}
		}
		for i := len(msgs) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if msgs[i].DocRef != "" && !m.streamCollapsed[msgs[i].ID] {
				add(msgs[i].DocRef)
			}
		}
		return desired
	}
	firstVis, lastVis := -1, -1
	for i, msg := range msgs {
		if msg.DocRef != "" && !m.streamCollapsed[msg.ID] && visible[msg.ID] {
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
			if !m.streamCollapsed[msgs[i].ID] {
				add(msgs[i].DocRef)
			}
		}
	} else {
		if visStart < totalLines/2 {
			focusStart, focusEnd = 0, 0
		}
		if !m.streamCollapsed[msgs[focusStart].ID] {
			add(msgs[focusStart].DocRef)
		}
	}
	for dist := 1; len(desired) < maxChatCacheDocs && (focusStart-dist >= 0 || focusEnd+dist < len(msgs)); dist++ {
		if focusEnd+dist < len(msgs) && !m.streamCollapsed[msgs[focusEnd+dist].ID] {
			add(msgs[focusEnd+dist].DocRef)
		}
		if focusStart-dist >= 0 && !m.streamCollapsed[msgs[focusStart-dist].ID] {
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
		olderVersion: m.streamOlderVersion,
		bodyVersion:  m.chatBodyVersion,
		collapseVer:  m.streamCollapseVer,
		width:        width,
		pendingCount: len(m.chatPending),
		query:        query,
		selected:     m.streamSelected,
		compact:      m.streamCompact,
		follow:       m.streamFollow,
		hasMore:      m.streamHasMore,
		hasNewer:     m.streamHasNewer,
		pageLoading:  m.streamPageLoading,
		detached:     m.streamDetached,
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
	if m.streamPageLoading < 0 {
		rows = append(rows, docLine{text: muted.Render("Loading older history…")}, docLine{text: ""})
	} else if m.streamHasMore {
		rows = append(rows, docLine{text: muted.Render("↑ Older history available (scroll to top or press O to load more)")}, docLine{text: ""})
	}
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

	divider := muted.Render(strings.Repeat("─", max(12, width-1)))
	for i, msg := range msgs {
		if i > 0 {
			rows = append(rows, docLine{text: divider})
		}
		selected := msg.ID == m.streamSelected
		collapsed := m.streamCollapsed[msg.ID]
		borderStyle := muted
		prefix := "│ "
		if selected {
			borderStyle = accent
			prefix = "┃ "
		}
		chevron := muted.Render("▾")
		if collapsed {
			chevron = accent.Render("▸")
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
			header := borderStyle.Render(prefix) + chevron + " " + icon + " " + primary.Render(speaker) + "  " + statusText
			if msg.Title != "" {
				header += muted.Render("  ·  " + CleanText(msg.Title))
			}
			if collapsed {
				header += muted.Render("  (collapsed)")
			}
			rows = append(rows, docLine{text: header, anchor: msg.ID})
			if !collapsed && msg.Summary != "" {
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

		header := borderStyle.Render(prefix) + chevron + " " + dirBadge + " " + primary.Render(sender)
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
		if collapsed {
			header += muted.Render("  (collapsed)")
		}
		rows = append(rows, docLine{text: header, anchor: msg.ID})
		if collapsed {
			continue
		}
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

	if m.streamPageLoading > 0 {
		rows = append(rows, docLine{text: ""}, docLine{text: muted.Render("Loading newer history…")})
	} else if m.streamHasNewer {
		rows = append(rows, docLine{text: ""}, docLine{text: muted.Render("↓ Newer history available (scroll down or press G for live tail)")})
	} else if !m.streamDetached && query == "" {
		activeShown := 0
		for _, msg := range msgs {
			if msg.Kind == "status" {
				activeShown++
			}
		}
		if omitted := m.snapshot.ChatStatusTotal - activeShown; omitted > 0 {
			rows = append(rows, docLine{text: ""}, docLine{text: muted.Render(fmt.Sprintf("… %d more active/queued items (press Tab for Tasks)", omitted))})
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
	split := m.streamIsSplit(width, max(m.height, room))
	streamWidth := width
	if split {
		streamWidth = max(24, width-streamSidebarWidth-streamDividerWidth)
	}
	all := m.allStreamMessages()
	msgs := m.visibleStreamMessages()
	historyCount, activeStatuses := 0, 0
	for _, msg := range all {
		if msg.Kind == "status" {
			activeStatuses++
		} else {
			historyCount++
		}
	}
	modeLabel := "Full"
	if m.streamCompact {
		modeLabel = "Compact"
	}
	followLabel := "History"
	if m.streamFollow && !m.streamDetached && !m.streamHasNewer {
		followLabel = "Live tail"
	}
	countLabel := fmt.Sprintf("%d messages", historyCount)
	if len(msgs) != len(all) {
		countLabel = fmt.Sprintf("%d/%d matches", len(msgs), len(all))
	} else {
		if m.streamDetached {
			if m.snapshot.ChatTotal > 0 {
				countLabel = fmt.Sprintf("showing %d of %d", historyCount, max(historyCount, m.snapshot.ChatTotal))
			} else {
				countLabel = fmt.Sprintf("showing %d messages", historyCount)
			}
		} else if m.streamHasMore && m.snapshot.ChatTotal > 0 {
			countLabel = fmt.Sprintf("latest %d of %d", historyCount, max(historyCount, m.snapshot.ChatTotal))
		}
		if activeStatuses > 0 {
			if !m.streamDetached && m.snapshot.ChatStatusTotal > activeStatuses {
				countLabel += fmt.Sprintf(" (+%d/%d active)", activeStatuses, m.snapshot.ChatStatusTotal)
			} else {
				countLabel += fmt.Sprintf(" (+%d active)", activeStatuses)
			}
		}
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
