package dashboard

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

type actionClient interface {
	Act(context.Context, board.Action) (board.ActionResult, error)
}

type actionChoice struct {
	action board.Action
	title  string
	target string
	prompt string
}

type actionPhase uint8

const (
	selectAction actionPhase = iota
	writeAction
	confirmAction
	sendAction
)

type actionDialog struct {
	choices []actionChoice
	index   int
	phase   actionPhase
	text    string
	frozen  board.Action
	problem string
}

type actionMsg struct {
	generation int
	requestID  string
	err        error
}

func (m *model) actionChoices() []actionChoice {
	var choices []actionChoice
	add := func(kind, target, revision, title, label, prompt string) {
		if target != "" && revision != "" {
			choices = append(choices, actionChoice{
				action: board.Action{Team: m.team, Kind: kind, Target: target, Revision: revision},
				title:  title, target: fmt.Sprintf("%s · %s", label, target), prompt: prompt,
			})
		}
	}
	addDiscussion := func(disc board.Discussion) {
		switch disc.State {
		case "awaiting_reply", "max_rounds", "converged":
			add("guide", disc.ID, disc.ActionRevision, "Continue discussion", disc.Title, "Guidance")
		}
	}
	addWorker := func(worker board.Worker) {
		label := m.workerName(worker)
		add("question", worker.ID, worker.ActionRevision, "Ask worker", label, "Question")
		if worker.CanControl {
			add("hold", worker.ID, worker.ActionRevision, "Hold worker", label, "")
			add("release", worker.ID, worker.ActionRevision, "Release hold", label, "")
			add("handback", worker.ID, worker.ActionRevision, "Return control to Agenta", label, "")
		}
	}
	addTask := func(task board.Task) {
		label := task.Title + " · " + stateLabel(task.State)
		add("pause", task.ID, task.ActionRevision, "Pause task", label, "")
		add("resume", task.ID, task.ActionRevision, "Resume task", label, "")
		add("retry", task.ID, task.ActionRevision, "Retry task", label, "")
		if task.CanAccept {
			if task.Commit != "" {
				label += " · " + shortID(task.Commit)
			}
			add("accept", task.ID, task.ActionRevision, "Accept review", label, "")
		}
	}

	switch m.panel {
	case discussionChatPanel:
		addDiscussion(m.activeChatDiscussion())
	case discussionsPanel:
		addDiscussion(m.selectedDiscussion())
	case chatPanel:
		msg := m.selectedStreamMessage()
		add("reply", msg.ID, msg.ReplyRevision, "Reply to message", msg.SenderName, "Reply")
		for _, d := range m.snapshot.Discussions {
			if d.ID == msg.DiscussionID {
				addDiscussion(d)
				break
			}
		}
		task := m.findTask(msg.TaskID)
		addTask(task)
		w := m.findWorker(msg.Sender)
		if w.ID == "" {
			w = m.findWorker(msg.Recipient)
		}
		if w.ID == "" {
			w = m.findWorker(task.Worker)
		}
		addWorker(w)
	case workersPanel:
		addWorker(m.selectedWorker())
	case tasksPanel:
		task := m.selectedTask()
		addTask(task)
		addWorker(m.findWorker(task.Worker))
	case detailsPanel:
		switch m.list {
		case workersPanel:
			addWorker(m.selectedWorker())
		case tasksPanel:
			task := m.selectedTask()
			addTask(task)
			addWorker(m.findWorker(task.Worker))
		}
	}
	return choices
}

func (m *model) openActions() {
	if _, ok := m.client.(actionClient); !ok {
		m.notice = "Dashboard actions are unavailable"
		return
	}
	if !m.loaded || m.problem != nil {
		m.notice = "Wait for the live Dashboard connection before acting"
		return
	}
	choices := m.actionChoices()
	if len(choices) == 0 {
		m.notice = "No actions for this selection"
		return
	}
	m.action = &actionDialog{choices: choices}
}

func (m *model) handleActionKey(key tea.KeyMsg) tea.Cmd {
	d := m.action
	if key.String() == "esc" && d.phase != sendAction {
		m.action = nil
		return m.loadChatDocs()
	}
	choice := d.choices[d.index]
	switch d.phase {
	case selectAction:
		switch key.String() {
		case "j", "down":
			d.index = min(d.index+1, len(d.choices)-1)
		case "k", "up":
			d.index = max(d.index-1, 0)
		case "enter":
			if choice.prompt == "" {
				d.phase = confirmAction
			} else {
				d.phase = writeAction
			}
		}
	case writeAction:
		switch key.Type {
		case tea.KeyEnter:
			if key.Alt {
				d.appendText("\n")
			} else if strings.TrimSpace(d.text) != "" {
				d.phase = confirmAction
			}
		case tea.KeyBackspace:
			rs := []rune(d.text)
			d.text = string(rs[:max(0, len(rs)-1)])
		case tea.KeySpace:
			d.appendText(" ")
		default:
			if key.Type == tea.KeyRunes || key.Paste {
				d.appendText(string(key.Runes))
			}
		}
	case confirmAction:
		if key.String() == "y" && !key.Paste {
			return m.submitAction(choice)
		}
		if key.String() == "b" && d.frozen.RequestID == "" {
			if choice.prompt == "" {
				d.phase = selectAction
			} else {
				d.phase = writeAction
			}
		}
	}
	return nil
}

func (d *actionDialog) appendText(s string) {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	if len(d.text)+len(s) > 32768 {
		d.problem = "Message exceeds 32768 UTF-8 bytes"
		return
	}
	d.problem = ""
	d.text += s
}

func (m *model) submitAction(choice actionChoice) tea.Cmd {
	client, ok := m.client.(actionClient)
	if !ok {
		return nil
	}
	d := m.action
	if d.frozen.RequestID == "" {
		d.frozen = choice.action
		d.frozen.Text = d.text
		d.frozen.RequestID = rand.Text()
		d.frozen.Confirmed = true
	}
	d.phase, d.problem = sendAction, ""
	request, action, generation := m.request, d.frozen, m.generation
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(request, 10*time.Second)
		defer cancel()
		_, err := client.Act(ctx, action)
		return actionMsg{generation: generation, requestID: action.RequestID, err: err}
	}
}

func (m *model) applyActionResult(msg actionMsg) {
	if msg.generation != m.generation || m.action == nil || msg.requestID != m.action.frozen.RequestID {
		return
	}
	if msg.err != nil {
		m.action.phase = confirmAction
		m.action.problem = msg.err.Error()
		return
	}
	switch m.action.frozen.Kind {
	case "question":
		m.notice = "Question queued"
	case "reply":
		m.notice = "Reply queued"
	case "guide":
		m.notice = "Discussion guidance sent"
	default:
		m.notice = m.action.choices[m.action.index].title + " · recorded"
	}
	m.action = nil
}

func (d *actionDialog) controls() string {
	switch d.phase {
	case selectAction:
		return "j/k Select   Enter Choose   Esc Cancel"
	case writeAction:
		return "Enter Review   Alt+Enter New line   Esc Cancel"
	case sendAction:
		return "Submitting the confirmed action"
	default:
		if d.frozen.RequestID != "" {
			return "y Retry this request   Esc Close"
		}
		return "y Confirm   b Back   Esc Cancel"
	}
}

func (d *actionDialog) view(width, room int) []string {
	choice := d.choices[d.index]
	if d.phase == selectAction {
		lines := []string{accent.Render("Dashboard actions")}
		start, end := rowRange(len(d.choices), d.index, room-1)
		for i := start; i < end; i++ {
			item := d.choices[i]
			line := item.title + " · " + CleanText(item.target)
			if i == d.index {
				line = primary.Render("› " + line)
			} else {
				line = "  " + line
			}
			lines = append(lines, line)
		}
		return lines
	}
	lines := []string{accent.Render(choice.title), CleanText(choice.target)}
	if choice.action.Kind == "accept" {
		lines = append(lines, muted.Render("An accepted write may enter Git integration."))
	}
	if d.problem != "" {
		lines = append(lines, strings.Split(ansi.Wrap(CleanText(d.problem), width, ""), "\n")...)
	}
	if choice.prompt != "" {
		body := d.text
		if d.phase == writeAction {
			body += "▏"
		}
		var textLines []string
		for _, line := range strings.Split(body, "\n") {
			textLines = append(textLines, strings.Split(ansi.Wrap(CleanText(line), width, ""), "\n")...)
		}
		left := room - len(lines) - 1
		if left > 0 {
			lines = append(lines, muted.Render(choice.prompt))
			if len(textLines) > left {
				show := max(0, left-1)
				if d.phase == writeAction {
					textLines = append([]string{muted.Render("…")}, textLines[len(textLines)-show:]...)
				} else {
					textLines = append(textLines[:show], muted.Render("…"))
				}
			}
			lines = append(lines, textLines...)
		}
	}
	return lines
}
