package dashboard

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

const (
	maxChatInFlight   = 4
	maxChatCacheDocs  = 48
	maxChatCacheBytes = 8 * 1024 * 1024
	maxChatBodyBytes  = 64 * 1024
	maxChatCardLines  = 200
)

// clipChatBody bounds a single chatroom preview body to maxChatBodyBytes at a
// valid UTF-8 rune boundary and clones the truncated slice so large source
// documents are not pinned in memory.
func clipChatBody(body string) (string, bool) {
	if len(body) <= maxChatBodyBytes {
		return body, false
	}
	cut := maxChatBodyBytes
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return strings.Clone(body[:cut]), true
}

type chatLayoutKey struct {
	discID       string
	snapVersion  int64
	bodyVersion  int64
	collapseVer  int64
	selected     string
	width        int
	pendingCount int
	compact      bool
	follow       bool
}

type chatAnchor struct {
	id     string
	offset int
}

type chatDocMsg struct {
	team, ref, body string
	err             error
}

func (m *model) openDiscussionChat() tea.Cmd {
	d := m.selectedDiscussion()
	if d.ID == "" {
		return nil
	}
	m.chatDiscID = d.ID
	m.chatSelected = ""
	m.chatCollapsed = nil
	m.chatCollapseVer = 0
	m.chatFollow = true
	m.chatHasSaved = false
	m.chatWorkSet = nil
	clear(m.chatDeferred)
	m.chatBodyVersion++
	m.switchView(discussionChatPanel)
	m.snapChatScroll()
	return m.loadChatDocs()
}

func (m *model) currentChatAnchor() chatAnchor {
	lines := m.chatLines()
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

func (m *model) restoreChatAnchor(a chatAnchor, fallbackScroll int) {
	if a.id == "" {
		m.clampChatScroll(fallbackScroll)
		m.ensureChatSelectionVisible()
		return
	}
	lines := m.chatLines()
	for i, line := range lines {
		if line.anchor != a.id {
			continue
		}
		end := i
		for end+1 < len(lines) && lines[end+1].anchor == a.id {
			end++
		}
		off := min(a.offset, max(0, end-i))
		m.clampChatScroll(i + off)
		m.ensureChatSelectionVisible()
		return
	}
	m.clampChatScroll(fallbackScroll)
	m.ensureChatSelectionVisible()
}

func isCollapsibleChatAnchor(anchor string) bool {
	return anchor == "topic" || strings.HasPrefix(anchor, "guide:") || strings.HasPrefix(anchor, "turn:") || strings.HasPrefix(anchor, "synthesis:")
}

func (m *model) chatCollapsibleAnchors() []string {
	lines := m.chatLines()
	var anchors []string
	seen := make(map[string]bool)
	for _, line := range lines {
		if isCollapsibleChatAnchor(line.anchor) && !seen[line.anchor] {
			seen[line.anchor] = true
			anchors = append(anchors, line.anchor)
		}
	}
	return anchors
}

// renderedDocRange is the Single Source of Truth for the exact [start, end)
// line slice rendered by View(), hit-tested by mouse clicks, and targeted by
// Space/z folding in both chatPanel and discussionChatPanel.
func renderedDocRange(totalLines, scroll, bodyRoom int) (start, end int) {
	if totalLines <= 0 || bodyRoom <= 0 {
		return 0, 0
	}
	start = max(0, min(scroll, max(0, totalLines-bodyRoom)))
	end = min(totalLines, start+bodyRoom)
	return start, end
}

// chatBodyRoom returns the exact number of body lines rendered by View() for
// chatPanel and discussionChatPanel (0 when only frame, heading, and controls fit).
func (m *model) chatBodyRoom() int {
	width, height := max(1, m.width), max(1, m.height)
	header, footer, _ := m.frame(width, height)
	room := max(0, height-len(header)-len(footer))
	return max(0, room-1)
}

func (m *model) chatTargetAnchor() string {
	lines := m.chatLines()
	visStart, visEnd := renderedDocRange(len(lines), m.scroll, m.chatBodyRoom())
	if visStart >= visEnd {
		return ""
	}
	visible, _, _ := m.chatVisibleAnchors()
	if isCollapsibleChatAnchor(m.chatSelected) && visible[m.chatSelected] {
		return m.chatSelected
	}
	if m.chatFollow {
		for i := visEnd - 1; i >= visStart; i-- {
			if isCollapsibleChatAnchor(lines[i].anchor) {
				return lines[i].anchor
			}
		}
	}
	for _, line := range lines[visStart:visEnd] {
		if isCollapsibleChatAnchor(line.anchor) {
			return line.anchor
		}
	}
	return ""
}

func (m *model) ensureChatSelectionVisible() {
	if m.panel != discussionChatPanel || m.chatSelected == "" {
		return
	}
	visible, _, _ := m.chatVisibleAnchors()
	if isCollapsibleChatAnchor(m.chatSelected) && visible[m.chatSelected] {
		return
	}
	m.chatSelected = ""
	if target := m.chatTargetAnchor(); target != "" && visible[target] {
		m.chatSelected = target
	}
}

func (m *model) chatInitialCardIndex(anchors []string, delta int) int {
	lines := m.chatLines()
	visStart, visEnd := renderedDocRange(len(lines), m.scroll, m.chatBodyRoom())
	base := -1
	if visStart < visEnd {
		if delta < 0 || m.chatFollow {
			for i := visEnd - 1; i >= visStart; i-- {
				if idx := slices.Index(anchors, lines[i].anchor); idx >= 0 {
					base = idx
					break
				}
			}
		} else {
			for i := visStart; i < visEnd; i++ {
				if idx := slices.Index(anchors, lines[i].anchor); idx >= 0 {
					base = idx
					break
				}
			}
		}
	}
	if base < 0 {
		if delta >= 0 {
			for i := visStart; i < len(lines); i++ {
				if idx := slices.Index(anchors, lines[i].anchor); idx >= 0 {
					base = idx
					break
				}
			}
			if base < 0 {
				base = len(anchors) - 1
			}
		} else {
			for i := min(visEnd-1, len(lines)-1); i >= 0; i-- {
				if idx := slices.Index(anchors, lines[i].anchor); idx >= 0 {
					base = idx
					break
				}
			}
			if base < 0 {
				base = 0
			}
		}
	}
	if delta > 0 {
		return max(0, min(base+delta-1, len(anchors)-1))
	}
	if delta < 0 {
		return max(0, min(base+delta+1, len(anchors)-1))
	}
	return base
}

func (m *model) jumpChatCard(delta int) tea.Cmd {
	if m.panel != discussionChatPanel {
		return nil
	}
	anchors := m.chatCollapsibleAnchors()
	if len(anchors) == 0 {
		return nil
	}
	prevFocus := m.chatVisibleFocusKey()
	cur := slices.Index(anchors, m.chatSelected)
	if cur < 0 {
		cur = m.chatInitialCardIndex(anchors, delta)
	} else {
		cur = max(0, min(cur+delta, len(anchors)-1))
	}
	m.chatSelected = anchors[cur]
	m.chatFollow = false
	lines := m.chatLines()
	for i, line := range lines {
		if line.anchor == m.chatSelected {
			m.clampChatScroll(i)
			break
		}
	}
	return m.onChatScrolled(prevFocus)
}

func (m *model) toggleChatCardFold(anchor string) tea.Cmd {
	if m.panel != discussionChatPanel || !isCollapsibleChatAnchor(anchor) {
		return nil
	}
	if m.chatCollapsed == nil {
		m.chatCollapsed = make(map[string]bool)
	}
	savedAnchor := m.currentChatAnchor()
	prevScroll := m.scroll
	wasFollowing := m.chatFollow
	if wasFollowing {
		anchors := m.chatCollapsibleAnchors()
		if len(anchors) == 0 || anchors[len(anchors)-1] != anchor {
			m.chatFollow = false
			wasFollowing = false
		}
	}
	nextCollapsed := !m.chatCollapsed[anchor]
	if nextCollapsed {
		m.chatCollapsed[anchor] = true
	} else {
		delete(m.chatCollapsed, anchor)
	}
	m.chatSelected = anchor
	m.chatCollapseVer++
	if wasFollowing {
		m.snapChatScroll()
	} else {
		m.restoreChatAnchor(savedAnchor, prevScroll)
	}
	return m.scheduleChatDocs(true, false)
}

func (m *model) handleChatroomClick(x, y int) tea.Cmd {
	if m.panel != discussionChatPanel {
		return nil
	}
	width, height := max(1, m.width), max(1, m.height)
	header, footer, _ := m.frame(width, height)
	room := max(0, height-len(header)-len(footer))
	if room <= 1 || x < 0 || x >= width {
		return nil
	}
	row := y - len(header) - 1
	bodyRoom := room - 1
	if row < 0 || row >= bodyRoom {
		return nil
	}
	lines := m.chatLines()
	start, end := renderedDocRange(len(lines), m.scroll, bodyRoom)
	idx := start + row
	if idx < start || idx >= end {
		return nil
	}
	anchor := lines[idx].anchor
	if !isCollapsibleChatAnchor(anchor) {
		return nil
	}
	return m.toggleChatCardFold(anchor)
}

func (m *model) returnToDiscussionChat() tea.Cmd {
	m.switchView(discussionChatPanel)
	if m.chatHasSaved {
		m.chatFollow = m.chatSavedFollow
		m.chatHasSaved = false
		if m.chatFollow {
			m.snapChatScroll()
		} else {
			m.restoreChatAnchor(m.chatSavedAnchor, m.chatSavedScroll)
		}
	} else {
		m.snapChatScroll()
	}
	return m.loadChatDocs()
}

func (m *model) deferChatRef(ref string) {
	if m.chatDeferred == nil {
		m.chatDeferred = make(map[string]bool)
	}
	m.chatDeferred[ref] = true
}

// orderedTurns returns the discussion round's turns in the same display order
// used by chatLines (Single Source of Truth for rendering and viewport loading).
func orderedTurns(rd board.DiscussionRound) []board.DiscussionTurn {
	turns := slices.Clone(rd.Turns)
	slices.SortStableFunc(turns, func(a, b board.DiscussionTurn) int {
		aDone, bDone := a.State == "done", b.State == "done"
		if aDone != bDone {
			if aDone {
				return -1
			}
			return 1
		}
		if aDone && bDone {
			if a.CompletedOrder > 0 && b.CompletedOrder > 0 {
				if c := cmp.Compare(a.CompletedOrder, b.CompletedOrder); c != 0 {
					return c
				}
			}
			return cmp.Compare(a.CompletedAt, b.CompletedAt)
		}
		return 0
	})
	return turns
}

func (m *model) chatVisibleAnchors() (visible map[string]bool, visStart, totalLines int) {
	lines := m.chatLines()
	totalLines = len(lines)
	visStart, visEnd := renderedDocRange(totalLines, m.scroll, m.chatBodyRoom())
	if visStart >= visEnd {
		return nil, 0, totalLines
	}
	visible = make(map[string]bool)
	for _, line := range lines[visStart:visEnd] {
		if line.anchor != "" {
			visible[line.anchor] = true
		}
	}
	return visible, visStart, totalLines
}

type chatDocEntry struct {
	anchor string
	ref    string
	isTurn bool
}

// discussionSynthesesByRound groups archived and active arbiter syntheses by
// the round they follow so chatDocEntries and chatLines render them in the
// exact same chronological order (Single Source of Truth).
func discussionSynthesesByRound(d board.Discussion) (byRound map[int][]board.DiscussionTurn, trailing []board.DiscussionTurn) {
	byRound = make(map[int][]board.DiscussionTurn)
	roundExists := make(map[int]bool, len(d.Rounds))
	for _, rd := range d.Rounds {
		roundExists[rd.Round] = true
	}
	seen := make(map[string]bool)
	add := func(syn board.DiscussionTurn) {
		if syn.Task != "" {
			if seen[syn.Task] {
				return
			}
			seen[syn.Task] = true
		}
		if syn.Round > 0 && roundExists[syn.Round] {
			byRound[syn.Round] = append(byRound[syn.Round], syn)
			return
		}
		trailing = append(trailing, syn)
	}
	for _, syn := range d.SynthesisHistory {
		add(syn)
	}
	if d.Synthesis != nil {
		add(*d.Synthesis)
	}
	return byRound, trailing
}

// chatDocEntries returns all previewable documents for d in exact display
// order (Single Source of Truth matching chatLines).
func (m *model) chatDocEntries(d board.Discussion) []chatDocEntry {
	var entries []chatDocEntry
	if d.TopicRef != "" {
		entries = append(entries, chatDocEntry{anchor: "topic", ref: d.TopicRef, isTurn: false})
	}
	guidanceByRound := make(map[int][]board.DiscussionGuidance)
	for _, g := range d.Guidance {
		guidanceByRound[g.BeforeRound] = append(guidanceByRound[g.BeforeRound], g)
	}
	synByRound, synTrailing := discussionSynthesesByRound(d)
	for _, rd := range d.Rounds {
		for _, g := range guidanceByRound[rd.Round] {
			if g.Ref != "" {
				entries = append(entries, chatDocEntry{anchor: "guide:" + g.Ref, ref: g.Ref, isTurn: false})
			}
		}
		if m.chatCompact {
			continue
		}
		for _, turn := range orderedTurns(rd) {
			if turn.State == "done" && turn.ResultRef != "" {
				entries = append(entries, chatDocEntry{anchor: "turn:" + turn.Task, ref: turn.ResultRef, isTurn: true})
			}
		}
		for _, syn := range synByRound[rd.Round] {
			if syn.State == "done" && syn.ResultRef != "" {
				entries = append(entries, chatDocEntry{anchor: "synthesis:" + syn.Task, ref: syn.ResultRef, isTurn: true})
			}
		}
	}
	if !m.chatCompact {
		for _, syn := range synTrailing {
			if syn.State == "done" && syn.ResultRef != "" {
				entries = append(entries, chatDocEntry{anchor: "synthesis:" + syn.Task, ref: syn.ResultRef, isTurn: true})
			}
		}
	}
	return entries
}

// chatVisibleFocusKey identifies the ordered priority prefix of document-backed
// anchors currently intersecting the chatroom viewport. Scrolling strictly
// within the same visible message leaves this key unchanged so deferred peers
// are not re-fetched on every line scroll, while switching between Home and
// live tail updates the key when visible priority order changes.
func (m *model) chatVisibleFocusKey() string {
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return ""
	}
	visible, _, _ := m.chatVisibleAnchors()
	if len(visible) == 0 {
		return ""
	}
	entries := m.chatDocEntries(d)
	var anchors []string
	if m.chatFollow {
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].isTurn && visible[entries[i].anchor] {
				anchors = append(anchors, entries[i].anchor)
			}
		}
		for _, e := range entries {
			if !e.isTurn && visible[e.anchor] {
				anchors = append(anchors, e.anchor)
			}
		}
		return strings.Join(anchors, ",")
	}
	for _, e := range entries {
		if visible[e.anchor] {
			anchors = append(anchors, e.anchor)
		}
	}
	return strings.Join(anchors, ",")
}

func (m *model) onChatScrolled(prevFocus string) tea.Cmd {
	if m.panel != discussionChatPanel {
		return nil
	}
	m.ensureChatSelectionVisible()
	if m.chatVisibleFocusKey() == prevFocus {
		return nil
	}
	return m.scheduleChatDocs(true, false)
}

// chatPriorityRefs returns the viewport-centered working set of refs for d,
// capped at maxChatCacheDocs. In live-tail mode, visible tail turns outrank
// metadata so an 8 MiB result can render; in manual mode, documents are ranked
// from the reader's actual top visible anchor (including topic and guidance)
// so Home/scrolling back onto evicted metadata always reloads it.
func (m *model) chatPriorityRefs(d board.Discussion) []string {
	entries := m.chatDocEntries(d)
	if len(entries) == 0 {
		return nil
	}
	var desired []string
	add := func(ref string) {
		if ref == "" || len(desired) >= maxChatCacheDocs || slices.Contains(desired, ref) {
			return
		}
		desired = append(desired, ref)
	}
	visible, visStart, totalLines := m.chatVisibleAnchors()

	if m.chatFollow {
		addedVisTurn := false
		for i := len(entries) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if entries[i].isTurn && !m.chatCollapsed[entries[i].anchor] && visible[entries[i].anchor] {
				add(entries[i].ref)
				addedVisTurn = true
			}
		}
		if !addedVisTurn {
			for i := len(entries) - 1; i >= 0; i-- {
				if entries[i].isTurn && !m.chatCollapsed[entries[i].anchor] {
					add(entries[i].ref)
					break
				}
			}
		}
		for _, e := range entries {
			if !e.isTurn && !m.chatCollapsed[e.anchor] && visible[e.anchor] {
				add(e.ref)
			}
		}
		for i := len(entries) - 1; i >= 0 && len(desired) < maxChatCacheDocs; i-- {
			if entries[i].isTurn && !m.chatCollapsed[entries[i].anchor] {
				add(entries[i].ref)
			}
		}
		for _, e := range entries {
			if !e.isTurn && !m.chatCollapsed[e.anchor] {
				add(e.ref)
			}
		}
		return desired
	}

	firstVis, lastVis := -1, -1
	for i, e := range entries {
		if !m.chatCollapsed[e.anchor] && visible[e.anchor] {
			if firstVis < 0 {
				firstVis = i
			}
			lastVis = i
		}
	}
	focusStart, focusEnd := len(entries)-1, len(entries)-1
	if firstVis >= 0 {
		focusStart, focusEnd = firstVis, lastVis
		for i := focusStart; i <= focusEnd && len(desired) < maxChatCacheDocs; i++ {
			if !m.chatCollapsed[entries[i].anchor] {
				add(entries[i].ref)
			}
		}
	} else {
		if visStart < totalLines/2 {
			focusStart, focusEnd = 0, 0
		}
		if !m.chatCollapsed[entries[focusStart].anchor] {
			add(entries[focusStart].ref)
		}
	}
	for dist := 1; len(desired) < maxChatCacheDocs && (focusStart-dist >= 0 || focusEnd+dist < len(entries)); dist++ {
		if focusEnd+dist < len(entries) && !m.chatCollapsed[entries[focusEnd+dist].anchor] {
			add(entries[focusEnd+dist].ref)
		}
		if focusStart-dist >= 0 && !m.chatCollapsed[entries[focusStart-dist].anchor] {
			add(entries[focusStart-dist].ref)
		}
	}
	return desired
}

func (m *model) storeChatBody(ref, body string) {
	if m.chatBodies == nil {
		m.chatBodies = make(map[string]string)
	}
	if m.chatTruncated == nil {
		m.chatTruncated = make(map[string]bool)
	}
	body, truncated := clipChatBody(body)
	if prev, ok := m.chatBodies[ref]; ok {
		m.chatBodyBytes -= len(prev)
		if idx := slices.Index(m.chatBodyOrder, ref); idx >= 0 {
			m.chatBodyOrder = slices.Delete(m.chatBodyOrder, idx, idx+1)
		}
		delete(m.chatBodies, ref)
		delete(m.chatTruncated, ref)
	}

	// Build priority ranks from the current viewport working set so eviction
	// never displaces a higher-priority visible doc in favor of a lower-priority one.
	desired := m.activePriorityRefs()
	rank := make(map[string]int, len(desired))
	for i, r := range desired {
		rank[r] = i
	}
	refRank := func(r string) int {
		if idx, ok := rank[r]; ok {
			return idx
		}
		return len(desired) + 1
	}
	newRank := refRank(ref)

	// Evict strictly lower-priority cached entries until the new entry fits within
	// both count and byte budgets (unless cache is empty, in which case store it).
	needEvict := func() bool {
		if len(m.chatBodyOrder) == 0 {
			return false
		}
		return len(m.chatBodyOrder)+1 > maxChatCacheDocs || m.chatBodyBytes+len(body) > maxChatCacheBytes
	}
	for needEvict() {
		worstIdx := -1
		worstRank := newRank
		for i, candidate := range m.chatBodyOrder {
			if r := refRank(candidate); r > worstRank {
				worstRank = r
				worstIdx = i
			}
		}
		if worstIdx < 0 {
			// Every cached entry has higher or equal priority than ref and
			// adding ref would overflow the budget: defer ref without thrashing.
			m.deferChatRef(ref)
			return
		}
		evict := m.chatBodyOrder[worstIdx]
		m.chatBodyOrder = slices.Delete(m.chatBodyOrder, worstIdx, worstIdx+1)
		if old, ok := m.chatBodies[evict]; ok {
			m.chatBodyBytes -= len(old)
			delete(m.chatBodies, evict)
			delete(m.chatTruncated, evict)
		}
		m.deferChatRef(evict)
	}

	delete(m.chatDeferred, ref)
	m.chatBodies[ref] = body
	if truncated {
		m.chatTruncated[ref] = true
	} else {
		delete(m.chatTruncated, ref)
	}
	m.chatBodyOrder = append(m.chatBodyOrder, ref)
	m.chatBodyBytes += len(body)
}

func (m *model) retryChatDocs() tea.Cmd {
	hadWork := len(m.chatErrors) > 0 || len(m.chatDeferred) > 0
	if !hadWork {
		m.notice = "No failed previews to retry"
		if m.inTeamChat() {
			m.clampOrSnapStreamScroll()
			m.ensureStreamSelectionVisible()
		} else if m.panel == discussionChatPanel {
			m.clampOrSnapChatScroll()
			m.ensureChatSelectionVisible()
		}
		return nil
	}
	return m.scheduleChatDocsWithNotice(true, true, "Retrying previews")
}

func (m *model) activeChatDiscussion() board.Discussion {
	for _, d := range m.snapshot.Discussions {
		if d.ID == m.chatDiscID {
			return d
		}
	}
	return m.selectedDiscussion()
}

func (m *model) findDocument(ref string) (board.Document, bool) {
	if ref == "" {
		return board.Document{}, false
	}
	for _, doc := range m.snapshot.Documents {
		if doc.Ref == ref {
			return doc, true
		}
	}
	return board.Document{}, false
}

func (m *model) isChatRefLoading(ref string) bool {
	if ref == "" {
		return false
	}
	return m.chatPending[ref] || (m.chatWorkSet[ref] && !m.chatDeferred[ref])
}

func (m *model) activePriorityRefs() []string {
	if m.inTeamChat() {
		return m.streamPriorityRefs()
	}
	if m.team != "" && m.panel == discussionChatPanel {
		return m.chatPriorityRefs(m.activeChatDiscussion())
	}
	return nil
}

func (m *model) loadChatDocs() tea.Cmd {
	return m.scheduleChatDocs(false, false)
}

func (m *model) scheduleChatDocs(clearDeferred, clearErrors bool) tea.Cmd {
	return m.scheduleChatDocsWithNotice(clearDeferred, clearErrors, "")
}

func (m *model) scheduleChatDocsWithNotice(clearDeferred, clearErrors bool, noticeText string) tea.Cmd {
	if m.team == "" || (m.panel != discussionChatPanel && m.panel != chatPanel) {
		return nil
	}
	if m.panel == discussionChatPanel && m.activeChatDiscussion().ID == "" {
		return nil
	}
	if m.chatBodies == nil {
		m.chatBodies = make(map[string]string)
	}
	if m.chatPending == nil {
		m.chatPending = make(map[string]bool)
	}

	// Capture the logical anchor BEFORE any preview-state or notice mutation
	// can change card heights or footer room.
	var anchor chatAnchor
	prevScroll := m.scroll
	preserveChat := m.panel == discussionChatPanel && !m.chatFollow
	preserveStream := m.panel == chatPanel && !m.streamFollow
	selectedVisible := preserveStream && m.streamSelectionVisible()
	if preserveChat {
		anchor = m.currentChatAnchor()
	} else if preserveStream {
		anchor = m.currentStreamAnchor()
	}

	layoutChanged := false
	if noticeText != "" && m.notice != noticeText {
		m.notice = noticeText
		layoutChanged = true
	}
	if clearErrors && len(m.chatErrors) > 0 {
		clear(m.chatErrors)
		m.chatBodyVersion++
		layoutChanged = true
	}
	if clearDeferred && len(m.chatDeferred) > 0 {
		clear(m.chatDeferred)
		m.chatBodyVersion++
		layoutChanged = true
	}

	desired := m.activePriorityRefs()
	nextWorkSet := make(map[string]bool, len(desired))
	for _, ref := range desired {
		if _, ok := m.findDocument(ref); ok {
			nextWorkSet[ref] = true
		}
	}
	if !maps.Equal(m.chatWorkSet, nextWorkSet) {
		m.chatWorkSet = nextWorkSet
		m.chatBodyVersion++
		layoutChanged = true
	}

	var cmds []tea.Cmd
	slots := maxChatInFlight - len(m.chatPending)
	if slots > 0 {
		var refs []string
		for _, ref := range desired {
			if len(refs) >= slots {
				break
			}
			if !nextWorkSet[ref] || m.chatPending[ref] || m.chatDeferred[ref] {
				continue
			}
			if _, loaded := m.chatBodies[ref]; loaded {
				continue
			}
			if _, failed := m.chatErrors[ref]; failed {
				continue
			}
			refs = append(refs, ref)
		}
		if len(refs) > 0 {
			client, team := m.client, m.team
			cmds = make([]tea.Cmd, 0, len(refs))
			for _, ref := range refs {
				doc, ok := m.findDocument(ref)
				if !ok {
					continue
				}
				m.chatPending[ref] = true
				layoutChanged = true
				dCopy := doc
				cmds = append(cmds, func() tea.Msg {
					body, err := client.Preview(dCopy)
					return chatDocMsg{team: team, ref: dCopy.Ref, body: body, err: err}
				})
			}
		}
	}

	if layoutChanged {
		if m.panel == discussionChatPanel {
			if preserveChat {
				m.restoreChatAnchor(anchor, prevScroll)
			} else {
				m.clampOrSnapChatScroll()
			}
		} else if m.panel == chatPanel {
			if preserveStream {
				m.restoreStreamAnchor(anchor, prevScroll)
				m.keepStreamSelectionVisible(selectedVisible)
			} else {
				m.clampOrSnapStreamScroll()
			}
		}
	}

	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *model) clampChatScroll(target int) {
	last := max(0, len(m.chatLines())-m.pageSize())
	m.scroll = max(0, min(target, last))
}

func (m *model) clampOrSnapChatScroll() {
	if m.panel != discussionChatPanel {
		return
	}
	if m.chatFollow {
		m.snapChatScroll()
		return
	}
	m.clampChatScroll(m.scroll)
}

func (m *model) snapChatScroll() {
	if m.panel != discussionChatPanel || !m.chatFollow {
		return
	}
	last := max(0, len(m.chatLines())-m.pageSize())
	m.scroll = last
	m.ensureChatSelectionVisible()
}

func (m *model) openChatSummaryPreview() tea.Cmd {
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return nil
	}
	m.chatSavedAnchor = m.currentChatAnchor()
	m.chatSavedScroll = m.scroll
	m.chatSavedFollow = m.chatFollow
	m.chatHasSaved = true
	return m.previewDiscussionDoc(d, discussionChatPanel)
}

func (m *model) openChatDocumentInEditor() tea.Cmd {
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return nil
	}
	targetRef := latestDiscussionDocRef(d)
	if doc, ok := m.findDocument(targetRef); ok {
		return m.openPlan(doc.Path)
	}
	m.notice = "No file is available for this discussion"
	return nil
}

var reviseStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "90", Dark: "177"})

func stanceBadge(stance string) string {
	label := "[" + strings.ToUpper(stance) + "]"
	switch stance {
	case "agree", "synthesis":
		return good.Render(label)
	case "propose":
		return accent.Render(label)
	case "revise":
		return reviseStyle.Render(label)
	case "concerns":
		return notice.Render(label)
	case "object":
		return danger.Render(label)
	default:
		return muted.Render(label)
	}
}

func extractMarkdownSection(body, heading string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	target := "## " + heading
	lines := strings.Split(normalized, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == target {
			return strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
		}
	}
	return strings.TrimSpace(normalized)
}

func (m *model) chatLines() []docLine {
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return []docLine{{text: muted.Render("Select a discussion to open the chatroom")}}
	}
	width := max(24, m.width)
	key := chatLayoutKey{
		discID:       d.ID,
		snapVersion:  m.snapshot.Team.Version,
		bodyVersion:  m.chatBodyVersion,
		collapseVer:  m.chatCollapseVer,
		selected:     m.chatSelected,
		width:        width,
		pendingCount: len(m.chatPending),
		compact:      m.chatCompact,
		follow:       m.chatFollow,
	}
	if m.chatCachedLines != nil && m.chatCacheKey == key {
		return m.chatCachedLines
	}
	var rows []docLine
	currentAnchor := "header"
	addText := func(line string) {
		rows = append(rows, docLine{text: line, anchor: currentAnchor})
	}
	addMarkdownBlock := func(prefix, body string, style lipgloss.Style, maxLines int, truncated bool, fullHint string) {
		hint := ""
		if fullHint != "" {
			hint = fullHint + "; preview truncated in chatroom"
		}
		appendRenderedMarkdown(&rows, currentAnchor, prefix, body, style, width, maxLines, truncated, hint)
	}
	addNoticeBlock := func(prefix, text string, style lipgloss.Style, maxLines int) {
		appendPlainBlock(&rows, currentAnchor, prefix, text, style, width, maxLines)
	}

	// Header & Topic card.
	modeLabel := "Full"
	if m.chatCompact {
		modeLabel = "Compact"
	}
	followLabel := "Manual"
	if m.chatFollow {
		followLabel = "Live tail"
	}
	addText(
		primary.Render(CleanText(d.Title)) + "  " +
			discussionStateStyle(d.State).Render(discussionStateLabel(d.State)) +
			muted.Render(fmt.Sprintf("  ·  %s  ·  R%d/%d  ·  %s  ·  %s", d.Mode, d.Round, d.MaxRounds, modeLabel, followLabel)),
	)
	participants := make(map[string]board.DiscussionParticipant, len(d.Participants))
	roster := make([]string, 0, len(d.Participants))
	for _, p := range d.Participants {
		participants[p.Key] = p
		label := CleanText(p.Key)
		if p.Provider != "" {
			label += " (" + CleanText(p.Provider) + ")"
		}
		roster = append(roster, label)
	}
	addText(detail("Members", strings.Join(roster, " · ")))
	if d.PlanRef != "" {
		addText(detail("Plan", d.PlanRef))
	}
	if d.Reason != "" {
		addText(notice.Render(CleanText("Reason  " + d.Reason)))
	}
	if d.Stalled && d.StallReason != "" {
		addText(notice.Render(CleanText("Stalled  " + d.StallReason)))
	}
	cardPrefix := func(anchor string, fallback lipgloss.Style) (string, lipgloss.Style, string) {
		selected := m.chatSelected == anchor
		prefix := "│ "
		style := fallback
		if selected {
			prefix = "┃ "
			style = accent
		}
		chevron := muted.Render("▾")
		if m.chatCollapsed[anchor] {
			chevron = accent.Render("▸")
		}
		return prefix, style, chevron
	}
	turnDivider := muted.Render(strings.Repeat("─", max(12, width-1)))

	currentAnchor = "topic"
	if d.TopicRef != "" {
		prefix, style, chevron := cardPrefix(currentAnchor, accent)
		collapsed := m.chatCollapsed[currentAnchor]
		addText("")
		topicHeader := style.Render(prefix) + chevron + " " + accent.Render("Topic")
		if collapsed {
			topicHeader += muted.Render("  (collapsed)")
		}
		addText(topicHeader)
		if !collapsed {
			if topicBody, ok := m.chatBodies[d.TopicRef]; ok {
				topic := extractMarkdownSection(topicBody, "Topic")
				if topic != "" {
					addMarkdownBlock(prefix, topic, style, maxChatCardLines, m.chatTruncated[d.TopicRef], "q then p Docs")
				} else if m.chatTruncated[d.TopicRef] {
					addMarkdownBlock(prefix, "(leading whitespace truncated)", style, maxChatCardLines, true, "q then p Docs")
				}
			} else if errMsg := m.chatErrors[d.TopicRef]; errMsg != "" {
				addNoticeBlock(prefix, "Topic preview error: "+errMsg+" (press R to retry)", notice, 4)
			} else if m.isChatRefLoading(d.TopicRef) {
				addText(style.Render(prefix) + muted.Render("Loading topic…"))
			} else {
				addNoticeBlock(prefix, "Topic deferred by cache budget (q then p Docs)", style, 4)
			}
		}
	}

	// Group steering guidance by the round it precedes, and arbiter syntheses by
	// the round they follow (including archived SynthesisHistory across continue).
	guidanceByRound := make(map[int][]board.DiscussionGuidance)
	for _, g := range d.Guidance {
		guidanceByRound[g.BeforeRound] = append(guidanceByRound[g.BeforeRound], g)
	}
	synByRound, synTrailing := discussionSynthesesByRound(d)

	renderSynthesisCard := func(syn board.DiscussionTurn) {
		currentAnchor = "synthesis:" + syn.Task
		prefix, style, chevron := cardPrefix(currentAnchor, good)
		collapsed := m.chatCollapsed[currentAnchor]
		addText("")
		synDiv := "── Arbiter Synthesis "
		if syn.Round > 0 {
			synDiv = fmt.Sprintf("── Arbiter Synthesis (R%d) ", syn.Round)
		}
		addText(muted.Render(synDiv + strings.Repeat("─", max(2, width-ansi.StringWidth(synDiv)))))
		arbiter := primary.Render(CleanText(syn.Participant))
		if d.Synthesizer != nil && d.Synthesizer.Provider != "" {
			arbiter += muted.Render(" (" + CleanText(d.Synthesizer.Provider) + ")")
		}
		if syn.State == "done" {
			header := style.Render(prefix) + chevron + " ★ " + arbiter + "  " + stanceBadge("synthesis")
			if at := unixTime(syn.CompletedAt); !at.IsZero() {
				header += muted.Render("  " + at.Format("15:04:05"))
			}
			if collapsed {
				header += muted.Render("  (collapsed)")
			}
			addText(header)
			if !collapsed {
				body := strings.TrimSpace(syn.Summary)
				var errMsg string
				var deferredNotice bool
				var bodyTruncated bool
				if !m.chatCompact && syn.ResultRef != "" {
					if loaded, ok := m.chatBodies[syn.ResultRef]; ok {
						bodyTruncated = m.chatTruncated[syn.ResultRef]
						if trimmed := strings.TrimSpace(loaded); trimmed != "" {
							body = trimmed
						}
					} else if msg, failed := m.chatErrors[syn.ResultRef]; failed {
						errMsg = msg
					} else if m.isChatRefLoading(syn.ResultRef) {
						if body == "" {
							body = "Loading synthesis…"
						}
					} else {
						deferredNotice = true
					}
				}
				if body == "" && errMsg == "" && !deferredNotice {
					body = "(empty synthesis)"
				}
				if body != "" {
					addMarkdownBlock(prefix, body, style, maxChatCardLines, bodyTruncated, "r Results")
				}
				if deferredNotice {
					addNoticeBlock(prefix, "Full synthesis deferred by cache budget (r Results)", style, 4)
				}
				if errMsg != "" {
					addNoticeBlock(prefix, "Preview error: "+errMsg+" (press R to retry)", notice, 8)
				}
			}
		} else {
			statusText := accent.Render(stateLabel(syn.State))
			if syn.State == "running" {
				statusText = accent.Render("Synthesizing…")
			}
			header := style.Render(prefix) + chevron + " ○ " + arbiter + "  " + statusText
			if collapsed {
				header += muted.Render("  (collapsed)")
			}
			addText(header)
			if !collapsed && syn.Reason != "" {
				addNoticeBlock(prefix, syn.Reason, notice, 16)
			}
		}
	}

	for _, rd := range d.Rounds {
		for _, g := range guidanceByRound[rd.Round] {
			currentAnchor = "guide:" + g.Ref
			prefix, style, chevron := cardPrefix(currentAnchor, notice)
			collapsed := m.chatCollapsed[currentAnchor]
			addText("")
			gHeader := style.Render(prefix) + chevron + " " + notice.Render("★ Root Steering Guidance")
			if g.PlanRef != "" {
				gHeader += muted.Render("  ·  plan " + g.PlanRef)
			}
			if at := unixTime(g.CreatedAt); !at.IsZero() {
				gHeader += muted.Render("  ·  " + at.Format("15:04:05"))
			}
			if collapsed {
				gHeader += muted.Render("  (collapsed)")
			}
			addText(gHeader)
			if !collapsed {
				if gBody, ok := m.chatBodies[g.Ref]; ok {
					text := extractMarkdownSection(gBody, "Guidance")
					if text != "" {
						addMarkdownBlock(prefix, text, style, maxChatCardLines, m.chatTruncated[g.Ref], "q then p Docs")
					} else if m.chatTruncated[g.Ref] {
						addMarkdownBlock(prefix, "(leading whitespace truncated)", style, maxChatCardLines, true, "q then p Docs")
					}
				} else if errMsg := m.chatErrors[g.Ref]; errMsg != "" {
					addNoticeBlock(prefix, "Guidance preview error: "+errMsg+" (press R to retry)", notice, 4)
				} else if m.isChatRefLoading(g.Ref) {
					addText(style.Render(prefix) + muted.Render("Loading guidance…"))
				} else if g.Ref != "" {
					addNoticeBlock(prefix, "Guidance deferred by cache budget (q then p Docs)", style, 4)
				}
			}
		}

		currentAnchor = fmt.Sprintf("round:%d", rd.Round)
		addText("")
		dividerLabel := fmt.Sprintf("── Round %d ", rd.Round)
		fill := max(2, width-ansi.StringWidth(dividerLabel))
		addText(muted.Render(dividerLabel + strings.Repeat("─", fill)))

		// Show completed messages first in chronological completion order,
		// followed by in-progress / pending / failed turns.
		turns := orderedTurns(rd)

		for idx, turn := range turns {
			if idx > 0 {
				rows = append(rows, docLine{text: turnDivider})
			}
			currentAnchor = "turn:" + turn.Task
			prefix, style, chevron := cardPrefix(currentAnchor, muted)
			collapsed := m.chatCollapsed[currentAnchor]
			p := participants[turn.Participant]
			speaker := primary.Render(CleanText(turn.Participant))
			var metaParts []string
			if p.Provider != "" {
				metaParts = append(metaParts, p.Provider)
			}
			if p.Role != "" && p.Role != p.Key {
				metaParts = append(metaParts, p.Role)
			}
			if len(metaParts) > 0 {
				speaker += muted.Render(" (" + CleanText(strings.Join(metaParts, "/")) + ")")
			}

			if turn.State == "done" {
				header := style.Render(prefix) + chevron + " ● " + speaker
				if turn.Stance != "" {
					header += "  " + stanceBadge(turn.Stance)
				}
				if at := unixTime(turn.CompletedAt); !at.IsZero() {
					header += muted.Render("  " + at.Format("15:04:05"))
				}
				if collapsed {
					header += muted.Render("  (collapsed)")
				}
				addText(header)
				if collapsed {
					continue
				}

				body := strings.TrimSpace(turn.Summary)
				var errMsg string
				var deferredNotice bool
				var bodyTruncated bool
				if !m.chatCompact && turn.ResultRef != "" {
					if loaded, ok := m.chatBodies[turn.ResultRef]; ok {
						bodyTruncated = m.chatTruncated[turn.ResultRef]
						if trimmed := strings.TrimSpace(loaded); trimmed != "" {
							body = trimmed
						} else if bodyTruncated && body == "" {
							body = "(leading whitespace truncated)"
						}
					} else if msg, failed := m.chatErrors[turn.ResultRef]; failed {
						errMsg = msg
					} else if m.isChatRefLoading(turn.ResultRef) {
						if body == "" {
							body = "Loading message…"
						}
					} else {
						deferredNotice = true
					}
				}
				if body == "" && errMsg == "" && !deferredNotice {
					body = "(empty response)"
				}
				if body != "" {
					addMarkdownBlock(prefix, body, style, maxChatCardLines, bodyTruncated, "r Results")
				}
				if deferredNotice {
					addNoticeBlock(prefix, "Full body deferred by cache budget (r Results)", style, 4)
				}
				if errMsg != "" {
					addNoticeBlock(prefix, "Preview error: "+errMsg+" (press R to retry)", notice, 8)
				}
				continue
			}

			// Live status indicator for non-completed turns.
			var statusText string
			switch turn.State {
			case "running":
				statusText = accent.Render("Working…")
			case "assigned", "preparing":
				statusText = accent.Render("Assigned…")
			case "waiting":
				statusText = muted.Render("Queued…")
			case "blocked", "awaiting_result", "awaiting_plan":
				statusText = notice.Render(stateLabel(turn.State))
			case "failed":
				statusText = danger.Render("Failed")
			case "cancelled":
				statusText = muted.Render("Cancelled")
			default:
				statusText = muted.Render(stateLabel(turn.State))
			}
			header := style.Render(prefix) + chevron + " ○ " + speaker + "  " + statusText
			if collapsed {
				header += muted.Render("  (collapsed)")
			}
			addText(header)
			if !collapsed && turn.Reason != "" {
				addNoticeBlock(prefix, turn.Reason, notice, 16)
			}
		}
		for _, syn := range synByRound[rd.Round] {
			renderSynthesisCard(syn)
		}
	}

	for _, syn := range synTrailing {
		renderSynthesisCard(syn)
	}

	if d.State != "running" && d.State != "synthesizing" {
		currentAnchor = "footer"
		addText("")
		footer := discussionStateStyle(d.State).Render("■ Discussion " + discussionStateLabel(d.State))
		if d.SummaryRef != "" {
			footer += muted.Render("  ·  press s for compiled summary, p for editor")
		}
		addText(footer)
	}
	m.chatCacheKey = key
	m.chatCachedLines = rows
	return rows
}
