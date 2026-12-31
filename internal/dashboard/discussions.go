package dashboard

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

func (m *model) visibleDiscussions() []board.Discussion {
	query := strings.ToLower(strings.TrimSpace(string(m.discQuery)))
	var visible []board.Discussion
	for _, d := range m.snapshot.Discussions {
		if query != "" {
			fields := []string{d.ID, d.Title, d.State, d.Mode, d.PlanRef, d.Reason}
			for _, p := range d.Participants {
				fields = append(fields, p.Key, p.Provider, p.Role, p.LatestStance)
			}
			if !match(query, fields...) {
				continue
			}
		}
		visible = append(visible, d)
	}
	return visible
}

func (m *model) selectedDiscussion() board.Discussion {
	discs := m.visibleDiscussions()
	if len(discs) == 0 {
		return board.Discussion{}
	}
	return discs[min(m.discIndex, len(discs)-1)]
}

func latestDiscussionDocRef(d board.Discussion) string {
	if d.SummaryRef != "" {
		return d.SummaryRef
	}
	for i := len(d.Rounds) - 1; i >= 0; i-- {
		if d.Rounds[i].DocRef != "" {
			return d.Rounds[i].DocRef
		}
	}
	return d.TopicRef
}

func (m *model) previewDiscussionDoc(d board.Discussion, from panel) tea.Cmd {
	if d.ID == "" {
		return nil
	}
	targetRef := latestDiscussionDocRef(d)
	for _, doc := range m.snapshot.Documents {
		if doc.Ref == targetRef {
			m.previewFrom = from
			return m.preview(doc)
		}
	}
	m.notice = "No preview document available for this discussion"
	return nil
}

func discussionStateStyle(state string) lipgloss.Style {
	switch state {
	case "converged", "synthesized", "concluded":
		return good
	case "running", "synthesizing", "awaiting_reply":
		return accent
	case "blocked", "max_rounds":
		return notice
	default:
		return muted
	}
}

func discussionStateLabel(state string) string {
	switch state {
	case "max_rounds":
		return "Max Rounds"
	case "awaiting_reply":
		return "Awaiting Reply"
	default:
		return wordsLabel(state)
	}
}

func stancePills(d board.Discussion) string {
	parts := make([]string, 0, len(d.Participants))
	for _, p := range d.Participants {
		stance := p.LatestStance
		if stance == "" {
			stance = "…"
		}
		parts = append(parts, fmt.Sprintf("%s:%s", p.Key, stance))
	}
	return strings.Join(parts, " · ")
}

func (m *model) discussionRows(width, room int) []string {
	discs := m.visibleDiscussions()
	rows := []string{accent.Render(fmt.Sprintf("%s   %d discussions", panelName(discussionsPanel), len(discs)))}
	if len(discs) == 0 {
		return append(rows, muted.Render("No discussions in this team"))
	}
	preview := m.discussionPreviewLines(m.selectedDiscussion(), width)
	listRoom := max(2, room-len(preview)-1)
	if len(preview) == 0 {
		listRoom = room
	}
	index := min(m.discIndex, len(discs)-1)
	start := max(0, index-(listRoom-1)+1)
	for i := start; i < len(discs) && len(rows) < listRoom; i++ {
		d := discs[i]
		state := discussionStateStyle(d.State).Render(discussionStateLabel(d.State))
		rounds := fmt.Sprintf("R%d/%d", d.Round, d.MaxRounds)
		left := arrow(i == index) + CleanText(d.Title)
		if width >= 72 {
			left += "  " + muted.Render(CleanText(stancePills(d)))
		}
		meta := pad(state, 12) + pad(rounds, 7) + muted.Render(pad(d.Mode, 10))
		rows = append(rows, columns(left, meta, width, ansi.StringWidth(meta)))
	}
	if len(preview) > 0 && len(rows) < room {
		rows = append(rows, muted.Render(strings.Repeat("─", width)))
		for _, line := range preview {
			if len(rows) >= room {
				break
			}
			rows = append(rows, line)
		}
	}
	return rows
}

func (m *model) discussionPreviewLines(d board.Discussion, width int) []string {
	if d.ID == "" {
		return nil
	}
	lines := []string{
		primary.Render(CleanText(d.Title)) + "  " + discussionStateStyle(d.State).Render(discussionStateLabel(d.State)) +
			muted.Render(fmt.Sprintf("  ·  %s  ·  R%d/%d  ·  %s", d.Mode, d.Round, d.MaxRounds, shortID(d.ID))),
	}
	if d.PlanRef != "" {
		lines = append(lines, detail("Plan", d.PlanRef))
	}
	if d.Reason != "" {
		lines = append(lines, notice.Render(CleanText("Reason  "+d.Reason)))
	}
	if d.Stalled && d.StallReason != "" {
		lines = append(lines, notice.Render(CleanText("Stalled  "+d.StallReason)))
	}
	if d.Synthesizer != nil {
		label := CleanText(d.Synthesizer.Key)
		if d.Synthesizer.Provider != "" {
			label += " (" + CleanText(d.Synthesizer.Provider) + ")"
		}
		lines = append(lines, detail("Arbiter", label))
	}
	if len(d.Participants) > 0 {
		lines = append(lines, detail("Participants", stancePills(d)))
	}
	if len(d.Rounds) > 0 {
		lines = append(lines, accent.Render("Stance Matrix"))
		var header strings.Builder
		header.WriteString(pad("Participant", 16))
		for _, rd := range d.Rounds {
			header.WriteString(pad(fmt.Sprintf("R%d", rd.Round), 12))
		}
		lines = append(lines, muted.Render(header.String()))
		for _, p := range d.Participants {
			var row strings.Builder
			row.WriteString(pad(CleanText(p.Key), 16))
			for _, rd := range d.Rounds {
				cell := "—"
				for _, turn := range rd.Turns {
					if turn.Participant == p.Key {
						cell = fallback(turn.Stance, turn.State)
						break
					}
				}
				row.WriteString(pad(CleanText(cell), 12))
			}
			lines = append(lines, ansi.Truncate(row.String(), width, "…"))
		}
	}
	return lines
}
