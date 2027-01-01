package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/tenfyzhong/agenta/internal/board"
)

// Plans and their sources can be shared by multiple tasks. Resolve the
// broker's pinned refs, never infer ownership from filenames or plan titles.
func (m *model) taskFiles(task board.Task) []board.Document {
	if task.ID == "" {
		return nil
	}
	refs := make(map[string]bool, len(task.DocumentRefs))
	for _, ref := range task.DocumentRefs {
		if ref != "" {
			refs[ref] = true
		}
	}
	if task.PlanRef != "" {
		refs[task.PlanRef] = true
	}
	var files []board.Document
	for _, d := range m.snapshot.Documents {
		if refs[d.Ref] || d.Task == task.ID {
			files = append(files, d)
		}
	}
	order := []string{"plan", "task", "assignment", "source", "section", "result", "artifact"}
	rank := func(d board.Document) int {
		if i := slices.Index(order, d.Kind); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(files, func(a, b board.Document) int {
		if i := cmp.Compare(rank(a), rank(b)); i != 0 {
			return i
		}
		if (a.State == "superseded") != (b.State == "superseded") {
			if a.State == "superseded" {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.Version, a.Version)
	})
	return files
}

func (m *model) fileCursor(files []board.Document) int {
	return max(0, slices.IndexFunc(files, func(d board.Document) bool { return d.Ref == m.detailRef }))
}

func (m *model) appendFiles(rows []docLine, task board.Task) []docLine {
	files := m.taskFiles(task)
	if len(files) == 0 {
		return rows
	}
	rows = append(rows, docLine{text: accent.Render("FILES")})
	cursor := m.fileCursor(files)
	for i, d := range files {
		label := wordsLabel(d.Kind)
		meta := d.State
		if d.Version > 0 {
			meta = fmt.Sprintf("v%d %s", d.Version, meta)
		}
		name := CleanText(cmp.Or(d.Name, d.Path, d.Ref))
		row := arrow(i == cursor) + fmt.Sprintf("%-12s ", CleanText(label)) + link.Render(name)
		if meta != "" {
			row += muted.Render("  " + CleanText(strings.TrimSpace(meta)))
		}
		rows = append(rows, docLine{text: row, file: &files[i]})
	}
	return rows
}

func (m *model) detailFile() (board.Document, bool) {
	files := m.taskFiles(m.selectedTask())
	if len(files) == 0 {
		return board.Document{}, false
	}
	return files[m.fileCursor(files)], true
}

func (m *model) previewDetail(d board.Document) tea.Cmd {
	m.detailRef, m.detailScroll, m.previewFrom = d.Ref, m.scroll, detailsPanel
	return m.preview(d)
}

func (m *model) stepDetail(delta int) bool {
	files := m.taskFiles(m.selectedTask())
	if len(files) == 0 {
		return false
	}
	i := m.fileCursor(files)
	next := max(0, min(i+delta, len(files)-1))
	if next == i {
		return false
	}
	m.detailRef = files[next].Ref
	size := m.pageSize()
	for row, line := range m.documentLines() {
		if line.file != nil && line.file.Ref == m.detailRef {
			m.scroll = max(0, min(row, max(m.scroll, row-size+1)))
			break
		}
	}
	return true
}
