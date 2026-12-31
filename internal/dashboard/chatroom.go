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
	maxChatInFlight   = 4
	maxChatCacheDocs  = 48
	maxChatCacheBytes = 8 * 1024 * 1024
)

type chatLayoutKey struct {
	discID       string
	snapVersion  int64
	bodyVersion  int64
	width        int
	pendingCount int
	compact      bool
	follow       bool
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
	m.chatFollow = true
	m.chatHasSaved = false
	m.switchView(discussionChatPanel)
	cmd := m.loadChatDocs()
	m.snapChatScroll()
	return cmd
}

func (m *model) returnToDiscussionChat() tea.Cmd {
	m.switchView(discussionChatPanel)
	if m.chatHasSaved {
		m.chatFollow = m.chatSavedFollow
		m.chatHasSaved = false
		if m.chatFollow {
			m.snapChatScroll()
		} else {
			m.clampChatScroll(m.chatSavedScroll)
		}
	} else {
		m.snapChatScroll()
	}
	return m.loadChatDocs()
}

func (m *model) storeChatBody(ref, body string) {
	if m.chatBodies == nil {
		m.chatBodies = make(map[string]string)
	}
	if prev, ok := m.chatBodies[ref]; ok {
		m.chatBodyBytes -= len(prev)
		if idx := slices.Index(m.chatBodyOrder, ref); idx >= 0 {
			m.chatBodyOrder = slices.Delete(m.chatBodyOrder, idx, idx+1)
		}
	}
	m.chatBodies[ref] = body
	m.chatBodyOrder = append(m.chatBodyOrder, ref)
	m.chatBodyBytes += len(body)
	for len(m.chatBodyOrder) > maxChatCacheDocs || (len(m.chatBodyOrder) > 1 && m.chatBodyBytes > maxChatCacheBytes) {
		evict := m.chatBodyOrder[0]
		m.chatBodyOrder = m.chatBodyOrder[1:]
		if old, ok := m.chatBodies[evict]; ok {
			m.chatBodyBytes -= len(old)
			delete(m.chatBodies, evict)
		}
	}
}

func (m *model) retryChatDocs() tea.Cmd {
	if len(m.chatErrors) == 0 {
		m.notice = "No failed previews to retry"
		return nil
	}
	clear(m.chatErrors)
	m.chatBodyVersion++
	m.notice = "Retrying failed previews"
	return m.loadChatDocs()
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

func (m *model) loadChatDocs() tea.Cmd {
	if m.panel != discussionChatPanel {
		return nil
	}
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return nil
	}
	if m.chatBodies == nil {
		m.chatBodies = make(map[string]string)
	}
	if m.chatPending == nil {
		m.chatPending = make(map[string]bool)
	}
	slots := maxChatInFlight - len(m.chatPending)
	if slots <= 0 {
		return nil
	}

	// Build a bounded working set: always include topic and guidance, and in
	// full mode include turn results (newest first so live tail loads fastest).
	var desired []string
	addDesired := func(ref string) {
		if ref == "" || len(desired) >= maxChatCacheDocs || slices.Contains(desired, ref) {
			return
		}
		desired = append(desired, ref)
	}
	addDesired(d.TopicRef)
	for _, g := range d.Guidance {
		addDesired(g.Ref)
	}
	if !m.chatCompact && m.chatBodyBytes < maxChatCacheBytes {
		for i := len(d.Rounds) - 1; i >= 0; i-- {
			rd := d.Rounds[i]
			for j := len(rd.Turns) - 1; j >= 0; j-- {
				if rd.Turns[j].ResultRef != "" {
					addDesired(rd.Turns[j].ResultRef)
				}
			}
		}
	}

	var refs []string
	for _, ref := range desired {
		if len(refs) >= slots {
			break
		}
		if m.chatPending[ref] {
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
	if len(refs) == 0 {
		return nil
	}
	client, team := m.client, m.team
	cmds := make([]tea.Cmd, 0, len(refs))
	for _, ref := range refs {
		doc, ok := m.findDocument(ref)
		if !ok {
			continue
		}
		m.chatPending[ref] = true
		dCopy := doc
		cmds = append(cmds, func() tea.Msg {
			body, err := client.Preview(dCopy)
			return chatDocMsg{team: team, ref: dCopy.Ref, body: body, err: err}
		})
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
}

func (m *model) openChatSummaryPreview() tea.Cmd {
	d := m.activeChatDiscussion()
	if d.ID == "" {
		return nil
	}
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

func stanceBadge(stance string) string {
	label := "[" + strings.ToUpper(stance) + "]"
	switch stance {
	case "agree":
		return good.Render(label)
	case "propose":
		return accent.Render(label)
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
		width:        width,
		pendingCount: len(m.chatPending),
		compact:      m.chatCompact,
		follow:       m.chatFollow,
	}
	if m.chatCachedLines != nil && m.chatCacheKey == key {
		return m.chatCachedLines
	}
	var rows []docLine
	addText := func(line string) {
		rows = append(rows, docLine{text: line})
	}
	addWrappedBlock := func(prefix, body string, style lipgloss.Style) {
		bodyWidth := max(12, width-ansi.StringWidth(prefix)-1)
		for _, rawLine := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
			cleaned := CleanText(rawLine)
			if cleaned == "" {
				addText(style.Render(prefix))
				continue
			}
			for _, part := range strings.Split(ansi.Hardwrap(cleaned, bodyWidth, true), "\n") {
				addText(style.Render(prefix) + part)
			}
		}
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
		label := p.Key
		if p.Provider != "" {
			label += " (" + p.Provider + ")"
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
	if topicBody, ok := m.chatBodies[d.TopicRef]; ok && strings.TrimSpace(topicBody) != "" {
		topic := extractMarkdownSection(topicBody, "Topic")
		if topic != "" {
			addText("")
			addText(accent.Render("Topic"))
			addWrappedBlock("┃ ", topic, accent)
		}
	} else if errMsg := m.chatErrors[d.TopicRef]; errMsg != "" {
		addText(notice.Render("┃ Topic preview error: " + CleanText(errMsg) + " (press R to retry)"))
	} else if d.TopicRef != "" {
		addText(muted.Render("┃ Loading topic…"))
	}

	// Group steering guidance by the round it precedes.
	guidanceByRound := make(map[int][]board.DiscussionGuidance)
	for _, g := range d.Guidance {
		guidanceByRound[g.BeforeRound] = append(guidanceByRound[g.BeforeRound], g)
	}

	for _, rd := range d.Rounds {
		for _, g := range guidanceByRound[rd.Round] {
			addText("")
			gHeader := notice.Render("★ Root Steering Guidance")
			if g.PlanRef != "" {
				gHeader += muted.Render("  ·  plan " + g.PlanRef)
			}
			if at := unixTime(g.CreatedAt); !at.IsZero() {
				gHeader += muted.Render("  ·  " + at.Format("15:04:05"))
			}
			addText(gHeader)
			if gBody, ok := m.chatBodies[g.Ref]; ok && strings.TrimSpace(gBody) != "" {
				addWrappedBlock("┃ ", extractMarkdownSection(gBody, "Guidance"), notice)
			} else if errMsg := m.chatErrors[g.Ref]; errMsg != "" {
				addText(notice.Render("┃ Guidance preview error: " + CleanText(errMsg) + " (press R to retry)"))
			} else {
				addText(muted.Render("┃ Loading guidance…"))
			}
		}

		addText("")
		dividerLabel := fmt.Sprintf("── Round %d ", rd.Round)
		fill := max(2, width-ansi.StringWidth(dividerLabel))
		addText(muted.Render(dividerLabel + strings.Repeat("─", fill)))

		// Show completed messages first in chronological completion order,
		// followed by in-progress / pending / failed turns.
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

		for _, turn := range turns {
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
				speaker += muted.Render(" (" + strings.Join(metaParts, "/") + ")")
			}

			addText("")
			if turn.State == "done" {
				header := "● " + speaker
				if turn.Stance != "" {
					header += "  " + stanceBadge(turn.Stance)
				}
				if at := unixTime(turn.CompletedAt); !at.IsZero() {
					header += muted.Render("  " + at.Format("15:04:05"))
				}
				addText(header)

				body := strings.TrimSpace(turn.Summary)
				var errMsg string
				if !m.chatCompact && turn.ResultRef != "" {
					if loaded, ok := m.chatBodies[turn.ResultRef]; ok && strings.TrimSpace(loaded) != "" {
						body = strings.TrimSpace(loaded)
					} else if msg, failed := m.chatErrors[turn.ResultRef]; failed {
						errMsg = msg
					} else if m.chatPending[turn.ResultRef] && body == "" {
						body = "Loading message…"
					}
				}
				if body == "" && errMsg == "" {
					body = "(empty response)"
				}
				if body != "" {
					addWrappedBlock("│ ", body, muted)
				}
				if errMsg != "" {
					addWrappedBlock("│ ", "Preview error: "+errMsg+" (press R to retry)", notice)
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
			addText("○ " + speaker + "  " + statusText)
			if turn.Reason != "" {
				addWrappedBlock("│ ", turn.Reason, notice)
			}
		}
	}

	if d.State != "running" {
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
