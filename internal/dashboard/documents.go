package dashboard

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type previewMsg struct {
	team, ref, body string
	err             error
}

func (m *model) browsing() bool { return m.panel == plansPanel || m.panel == resultsPanel }

func (m *model) taskDocument(task board.Task) (label, path string) {
	if task.PlanPath != "" {
		return "Plan", task.PlanPath
	}
	if task.ID != "" {
		for _, doc := range m.snapshot.Documents {
			if doc.Kind == "assignment" && doc.Task == task.ID {
				return "Assignment", doc.Path
			}
		}
	}
	return "", ""
}

func (m *model) documents() []board.Document {
	var docs []board.Document
	query := strings.ToLower(strings.TrimSpace(string(m.fileQuery)))
	for _, d := range m.snapshot.Documents {
		if (d.Kind == "result") != (m.panel == resultsPanel) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(d.Name+" "+d.Title+" "+d.State+" "+d.Ref+" "+d.Task+" "+d.Batch+" "+d.Plan), query) {
			continue
		}
		docs = append(docs, d)
	}
	return docs
}

func (m *model) preview(d board.Document) tea.Cmd {
	m.previewDoc = d
	m.previewBody = "Loading..."
	m.switchView(previewPanel)
	client, team := m.client, m.team
	return func() tea.Msg {
		body, err := client.Preview(d)
		return previewMsg{team, d.Ref, body, err}
	}
}

func (m *model) documentRows(room int) []string {
	docs := m.documents()
	rows := []string{accent.Render(fmt.Sprintf("%s   %d files", panelName(m.panel), len(docs)))}
	if len(docs) == 0 {
		return append(rows, "No matching documents")
	}
	index := min(m.fileIndex, len(docs)-1)
	start := max(0, index-room+2)
	for i := start; i < len(docs) && len(rows) < room; i++ {
		d := docs[i]
		label := d.State
		if d.Version > 0 {
			label = fmt.Sprintf("v%d %s", d.Version, d.State)
		}
		if d.Acknowledged {
			label += " / acknowledged"
		}
		row := fmt.Sprintf("%-18s  %-22s  %s  %s", label, d.Name, d.Title, d.Ref)
		if i == index {
			rows = append(rows, accent.Render("> "+CleanText(row)))
		} else {
			rows = append(rows, "  "+CleanText(row))
		}
	}
	return rows
}

func (m *model) previewLines() []docLine {
	d := m.previewDoc
	if m.previewWidth != m.width || m.previewRows == nil {
		width := max(1, m.width)
		meta := []string{d.Name + "  " + d.Title + "  " + d.State, d.Path}
		if d.ApprovedBy != "" {
			meta = append(meta, fmt.Sprintf("v%d approved by %s", d.Version, d.ApprovedBy))
		}
		if d.Task != "" {
			meta = append(meta, "Task "+d.Task+"  Batch "+d.Batch)
		}
		if d.Verification != "" {
			meta = append(meta, "Verification  "+d.Verification)
		}
		m.previewRows = nil
		for _, line := range meta {
			for _, part := range strings.Split(ansi.Hardwrap(CleanText(line), width, true), "\n") {
				m.previewRows = append(m.previewRows, docLine{text: muted.Render(part)})
			}
		}
		m.previewRows = append(m.previewRows, docLine{text: muted.Render(strings.Repeat("─", width))})
		rendered, _ := renderMarkdownLines(m.previewBody, width, 0)
		for _, line := range rendered {
			m.previewRows = append(m.previewRows, docLine{text: line})
		}
		m.previewWidth = m.width
	}
	return m.previewRows
}
