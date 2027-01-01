// Package dashboard renders the local Agenta team monitor.
package dashboard

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/tenfyzhong/agenta/internal/board"
)

type Client interface {
	WatchList(ctx context.Context, version int64) ([]board.Summary, int64, error)
	Watch(ctx context.Context, team, task string, version int64) (board.Snapshot, error)
	ChatPage(ctx context.Context, team, task, before, after string, limit int) (board.ChatPage, error)
	Focus(ctx context.Context, session, block string) error
	Terminals(ctx context.Context, session string, blocks []string) (map[string]string, error)
	Preview(board.Document) (string, error)
	OpenPlan(path, digest string) (cmd *exec.Cmd, cleanup func(), err error)
}

func Run(ctx context.Context, client Client, team string, showHistory bool) error {
	m := newModel(ctx, client, team, showHistory)
	defer m.cancel()
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

type panel uint8

const (
	chatPanel panel = iota
	tasksPanel
	workersPanel
	detailsPanel
	graphPanel
	eventsPanel
	helpPanel
	plansPanel
	resultsPanel
	discussionsPanel
	discussionChatPanel
	previewPanel
	teamPanel
)

type model struct {
	fileIndex                  int
	fileQuery                  []rune
	discIndex                  int
	discQuery                  []rune
	streamQuery                []rune
	streamSelected             string
	streamCompact              bool
	streamFollow               bool
	streamCollapsed            map[string]bool
	streamCollapseVer          int64
	streamSavedScroll          int
	streamSavedFollow          bool
	streamSavedAnchor          chatAnchor
	streamSavedSelected        string
	streamSavedSelectedVisible bool
	streamHasSaved             bool
	streamOlder                []board.ChatMessage
	streamOlderCursor          string
	streamHasMore              bool
	streamDetached             bool
	streamHasNewer             bool
	streamNewerCursor          string
	streamBufferVersion        int64
	streamPageReqID            int64
	streamPageLoading          int8 // 0=idle, -1=loading older, +1=loading newer
	streamPageBusy             bool
	streamPagePending          int8 // queued direction (-1 or +1) waiting for cancelled RPC to exit
	streamPageCancel           context.CancelFunc
	streamMaxBuffer            int
	streamOlderVersion         int64
	streamCacheKey             streamLayoutKey
	streamCachedLines          []docLine
	chatDiscID                 string
	chatSelected               string
	chatCompact                bool
	chatFollow                 bool
	chatCollapsed              map[string]bool
	chatCollapseVer            int64
	chatSavedScroll            int
	chatSavedFollow            bool
	chatSavedAnchor            chatAnchor
	chatHasSaved               bool
	chatBodies                 map[string]string
	chatTruncated              map[string]bool
	chatBodyOrder              []string
	chatBodyBytes              int
	chatWorkSet                map[string]bool
	chatDeferred               map[string]bool
	chatErrors                 map[string]string
	chatPending                map[string]bool
	chatBodyVersion            int64
	chatCacheKey               chatLayoutKey
	chatCachedLines            []docLine
	previewFrom                panel
	previewDoc                 board.Document
	previewBody                string
	previewRows                []docLine
	previewWidth               int

	ctx       context.Context
	request   context.Context
	cancel    context.CancelFunc
	stopWatch context.CancelFunc
	client    Client

	team       string
	generation int
	snapshot   board.Snapshot
	version    int64
	retries    int
	loaded     bool
	problem    error
	lastGood   time.Time
	now        time.Time

	teams        []board.Summary
	pickerTeams  []board.Summary
	pickerWidths teamWidths
	pickerQuery  []rune
	showHistory  bool

	width, height                int
	panel, list                  panel
	task, worker                 string
	picker                       int
	sidebarTasks, sidebarWorkers int
	detailRef                    string
	detailScroll                 int
	scroll                       int
	count                        int
	pendingG                     *graphDelay
	attention                    bool
	editing                      bool
	query                        []rune
	notice                       string
	action                       *actionDialog
	focusPending                 bool
	openingPlan                  bool
	terminalStates               map[string]string
	workerNames                  map[string]string
	taskLabelsByID               map[string]string
	nextTerminals                time.Time
	readingTerms                 bool
}

type snapshotMsg struct {
	team       string
	generation int
	snapshot   board.Snapshot
	err        error
}

type chatPageMsg struct {
	team        string
	generation  int
	reqID       int64
	snapVersion int64
	newer       bool
	page        board.ChatPage
	err         error
}

type listMsg struct {
	generation int
	version    int64
	teams      []board.Summary
	err        error
}

type retryMsg struct{ generation int }
type tickMsg time.Time
type focusMsg struct {
	generation int
	label      string
	note       string
	err        error
}

type terminalsMsg struct {
	generation int
	states     map[string]string
}

type planPreparedMsg struct {
	generation int
	cmd        *exec.Cmd
	cleanup    func()
	err        error
}

type planClosedMsg struct {
	generation int
	err        error
}

func newModel(ctx context.Context, client Client, team string, showHistory bool) *model {
	ctx, cancel := context.WithCancel(ctx)
	m := &model{ctx: ctx, cancel: cancel, client: client, showHistory: showHistory, width: 100, height: 30, now: time.Now()}
	m.setTeam(team)
	return m
}

func (m *model) setTeam(team string) {
	m.streamCompact = false
	m.sidebarWorkers = 0
	m.team = team
	m.retries, m.loaded, m.problem, m.lastGood = 0, false, nil, time.Time{}
	m.snapshot = board.Snapshot{}
	m.action = nil
	m.workerNames = nil
	m.previewRows, m.previewBody, m.fileQuery = nil, "", nil
	m.discIndex, m.discQuery, m.previewFrom = 0, nil, chatPanel
	m.chatDiscID, m.chatSelected, m.chatCompact, m.chatFollow = "", "", false, false
	m.chatCollapsed, m.chatCollapseVer = nil, 0
	m.chatSavedScroll, m.chatSavedFollow, m.chatSavedAnchor, m.chatHasSaved = 0, false, chatAnchor{}, false
	m.chatBodies, m.chatTruncated, m.chatBodyOrder, m.chatBodyBytes = nil, nil, nil, 0
	m.chatErrors = nil
	m.chatBodyVersion, m.chatCacheKey, m.chatCachedLines = 0, chatLayoutKey{}, nil
	m.worker, m.notice = "", ""
	m.terminalStates = nil
	m.resetConversation("")
}

func (m *model) resetConversation(task string) {
	if m.stopWatch != nil {
		m.stopWatch()
	}
	m.request, m.stopWatch = context.WithCancel(m.ctx)
	m.generation++
	m.version = -1
	m.sidebarTasks = -1
	m.task, m.snapshot.TaskID = task, task
	m.snapshot.Chat, m.snapshot.ChatCursor = nil, ""
	m.snapshot.ChatTotal, m.snapshot.ChatStatusTotal, m.snapshot.ChatTruncated = 0, 0, false
	m.chatPending, m.chatDeferred, m.chatWorkSet = nil, nil, nil
	m.pendingG, m.count = nil, 0
	m.streamQuery, m.streamSelected, m.streamFollow = nil, "", true
	m.streamCollapsed, m.streamCollapseVer = nil, 0
	m.streamSavedScroll, m.streamSavedFollow, m.streamSavedAnchor, m.streamSavedSelected, m.streamSavedSelectedVisible, m.streamHasSaved = 0, false, chatAnchor{}, "", false, false
	m.cancelStreamPageLoad()
	m.streamOlder, m.streamOlderCursor, m.streamHasMore, m.streamOlderVersion = nil, "", false, 0
	m.streamDetached, m.streamHasNewer, m.streamNewerCursor = false, false, ""
	m.streamBufferVersion = -1
	m.streamPageBusy, m.streamPagePending = false, 0
	m.streamCacheKey, m.streamCachedLines = streamLayoutKey{}, nil
	m.panel, m.list, m.scroll = chatPanel, chatPanel, 0

	m.editing, m.attention, m.query = false, false, nil
	m.readingTerms, m.nextTerminals = false, time.Time{}
	m.focusPending = false
	m.openingPlan = false
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(tea.SetWindowTitle("Agenta Dashboard"), tick(), m.refresh())
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) refresh() tea.Cmd {
	ctx, team, task, generation, version, client := m.request, m.team, m.snapshot.TaskID, m.generation, m.version, m.client
	if team == "" {
		return func() tea.Msg {
			teams, next, err := client.WatchList(ctx, version)
			return listMsg{generation: generation, teams: teams, version: next, err: err}
		}
	}
	return func() tea.Msg {
		snapshot, err := client.Watch(ctx, team, task, version)
		return snapshotMsg{team: team, generation: generation, snapshot: snapshot, err: err}
	}
}

func (m *model) scheduleRefresh(delay time.Duration) tea.Cmd {
	generation := m.generation
	return tea.Tick(delay, func(time.Time) tea.Msg { return retryMsg{generation: generation} })
}

func (m *model) failed(err error) tea.Cmd {
	m.problem, m.version = err, -1
	m.retries = min(m.retries+1, 4)
	return m.scheduleRefresh(time.Second << (m.retries - 1))
}

func (m *model) connected() {
	m.loaded, m.problem, m.retries = true, nil, 0
	m.lastGood = time.Now()
}

func (m *model) readTerminals() tea.Cmd {
	if m.readingTerms || m.nextTerminals.After(m.now) || m.snapshot.Team.Session == "" {
		return nil
	}
	var blocks []string
	for _, worker := range m.snapshot.Workers {
		if worker.Online && worker.Block != "" {
			blocks = append(blocks, worker.Block)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	m.readingTerms = true
	m.nextTerminals = m.now.Add(4 * time.Second)
	generation, request, client, session := m.generation, m.request, m.client, m.snapshot.Team.Session
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(request, 3*time.Second)
		defer cancel()
		states, err := client.Terminals(ctx, session, blocks)
		if err != nil {
			states = nil
		}
		return terminalsMsg{generation: generation, states: states}
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		var anchor chatAnchor
		prevScroll := m.scroll
		preserveChatAnchor := m.team != "" && m.panel == discussionChatPanel && !m.chatFollow
		preserveStreamAnchor := m.inTeamChat() && !m.streamFollow
		if preserveChatAnchor {
			anchor = m.currentChatAnchor()
		} else if preserveStreamAnchor {
			anchor = m.currentStreamAnchor()
		}
		m.width, m.height = msg.Width, msg.Height
		if m.team != "" && m.panel == discussionChatPanel {
			if preserveChatAnchor {
				m.restoreChatAnchor(anchor, prevScroll)
			} else {
				m.clampOrSnapChatScroll()
				m.ensureChatSelectionVisible()
			}
			return m, m.loadChatDocs()
		} else if m.inTeamChat() {
			if preserveStreamAnchor {
				m.restoreStreamAnchor(anchor, prevScroll)
				m.ensureStreamSelectionVisible()
			} else {
				m.clampOrSnapStreamScroll()
			}
			return m, m.loadChatDocs()
		} else if m.team != "" && m.loaded && !m.browsing() && m.panel != m.list && m.panel != discussionsPanel {
			m.scroll = min(m.scroll, max(0, len(m.documentLines())-m.pageSize()))
		}
	case tea.KeyMsg:
		return m, m.handleKey(msg)
	case tea.MouseMsg:
		if m.action != nil {
			break
		}
		return m, m.handleMouse(msg)
	case actionMsg:
		m.applyActionResult(msg)
	case *graphDelay:
		if msg != nil && m.pendingG == msg {
			m.pendingG = nil
			if m.team != "" && msg.count == 0 {
				m.switchView(graphPanel)
			}
		}
	case tickMsg:
		m.now = time.Time(msg)
		return m, tea.Batch(tick(), m.readTerminals())
	case snapshotMsg:
		if msg.generation != m.generation || msg.team != m.team {
			break
		}
		if msg.err != nil {
			return m, m.failed(msg.err)
		}
		var anchor chatAnchor
		prevScroll := m.scroll
		preserveChatAnchor := m.panel == discussionChatPanel && !m.chatFollow
		preserveStreamAnchor := m.panel == chatPanel && !m.streamFollow
		if preserveChatAnchor {
			anchor = m.currentChatAnchor()
		} else if preserveStreamAnchor {
			anchor = m.currentStreamAnchor()
		}
		if msg.snapshot.TaskID != m.snapshot.TaskID {
			m.notice = "Task conversations require an updated Agenta daemon"
			return m, m.selectConversation("")
		}
		if msg.snapshot.TaskID != "" && indexOfTask(msg.snapshot.Tasks, msg.snapshot.TaskID) < 0 {
			m.notice = "Task no longer available"
			return m, m.selectConversation("")
		}
		prevSnap := m.snapshot
		m.snapshot, m.version = msg.snapshot, msg.snapshot.Team.Version
		effAnchor, effFollow := anchor, m.streamFollow
		if m.panel != chatPanel && m.streamHasSaved {
			effAnchor, effFollow = m.streamSavedAnchor, m.streamSavedFollow
		}
		m.reconcileStreamPagination(prevSnap, effAnchor, effFollow)
		m.indexLabels()
		m.connected()
		m.syncSelection()
		m.syncStreamSelection()
		cmds := []tea.Cmd{m.refresh(), m.readTerminals()}
		if m.panel == discussionChatPanel {
			if preserveChatAnchor {
				m.restoreChatAnchor(anchor, prevScroll)
			} else {
				m.snapChatScroll()
			}
			if cmd := m.loadChatDocs(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if m.panel == chatPanel {
			if preserveStreamAnchor {
				m.restoreStreamAnchor(anchor, prevScroll)
				m.ensureStreamSelectionVisible()
			} else {
				m.snapStreamScroll()
			}
			if cmd := m.loadChatDocs(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return m, tea.Batch(cmds...)
	case listMsg:
		if msg.generation != m.generation {
			break
		}
		if msg.err != nil {
			return m, m.failed(msg.err)
		}
		selected := m.selectedTeam()
		m.teams, m.version = msg.teams, msg.version
		m.pickerWidths = measureTeams(msg.teams)
		m.updateTeamPicker(selected)
		m.connected()
		if m.version < 0 {
			return m, m.scheduleRefresh(2 * time.Second)
		}
		return m, m.refresh()
	case retryMsg:
		if msg.generation == m.generation {
			return m, m.refresh()
		}
	case terminalsMsg:
		if msg.generation == m.generation {
			m.terminalStates = msg.states
			m.readingTerms = false
		}
	case focusMsg:
		if msg.generation == m.generation {
			m.focusPending = false
			if msg.err != nil {
				m.notice = "Cannot open terminal · " + msg.err.Error()
			} else if msg.note != "" {
				m.notice = msg.note
			} else {
				m.notice = "Opened " + msg.label
				if m.panel == workersPanel {
					return m, m.returnToStreamChat()
				}
			}
		}
	case previewMsg:
		if m.panel == previewPanel && msg.team == m.team && msg.ref == m.previewDoc.Ref {
			m.previewRows = nil
			m.previewBody = msg.body
			if msg.err != nil {
				m.previewBody = msg.err.Error()
			}
		}
	case chatPageMsg:
		if msg.generation != m.generation || msg.team != m.team {
			break
		}
		m.streamPageBusy = false
		if m.streamPageCancel != nil && msg.reqID == m.streamPageReqID {
			m.streamPageCancel()
			m.streamPageCancel = nil
		}
		if msg.reqID != m.streamPageReqID {
			// Stale/cancelled RPC exited. If the user queued a new page request
			// while waiting for cancellation, dispatch it cleanly now.
			if pending := m.streamPagePending; pending != 0 {
				m.streamPagePending = 0
				m.streamPageLoading = 0
				if pending < 0 {
					return m, m.loadOlderChatPage()
				}
				return m, m.loadNewerChatPage()
			}
			break
		}
		m.streamPageLoading = 0
		if msg.err != nil {
			m.notice = "Cannot load chat history · " + msg.err.Error()
			break
		}
		var anchor chatAnchor
		prevScroll := m.scroll
		preserve := m.inTeamChat() && !m.streamFollow
		if preserve {
			anchor = m.currentStreamAnchor()
		}
		if msg.page.TaskID != m.snapshot.TaskID {
			m.notice = "Task history requires an updated Agenta daemon"
			break
		}
		if msg.newer {
			m.appendNewerChatPage(msg.page, msg.snapVersion)
		} else {
			m.prependOlderChatPage(msg.page, msg.snapVersion)
		}
		if preserve {
			if !m.restoreStreamAnchor(anchor, prevScroll) && msg.newer {
				// Forward paging evicted or dropped the old buffer (so the old
				// anchor is gone); position cleanly at the first surviving
				// forward row instead of clamping prevScroll to the bottom.
				if firstID := firstHistoryID(m.allStreamMessages()); firstID != "" {
					m.restoreStreamAnchor(chatAnchor{id: firstID, offset: 0}, 0)
				} else {
					m.clampStreamScroll(0)
				}
			}
			m.ensureStreamSelectionVisible()
		} else if m.inTeamChat() {
			if !msg.newer && m.streamDetached {
				// Detached from live tail after explicit older-history load:
				// pause follow and show the newly loaded older range cleanly.
				m.streamFollow = false
				m.clampStreamScroll(0)
				m.ensureStreamSelectionVisible()
			} else {
				m.clampOrSnapStreamScroll()
			}
		} else {
			m.reconcileSavedStreamViewport(msg.newer)
		}
		if m.inTeamChat() {
			return m, m.loadChatDocs()
		}
	case chatDocMsg:
		if msg.team == m.team {
			var anchor chatAnchor
			prevScroll := m.scroll
			preserveChatAnchor := m.panel == discussionChatPanel && !m.chatFollow
			preserveStreamAnchor := m.panel == chatPanel && !m.streamFollow
			selectedVisible := preserveStreamAnchor && m.streamSelectionVisible()
			if preserveChatAnchor {
				anchor = m.currentChatAnchor()
			} else if preserveStreamAnchor {
				anchor = m.currentStreamAnchor()
			}
			delete(m.chatPending, msg.ref)
			if msg.err != nil {
				if m.chatErrors == nil {
					m.chatErrors = make(map[string]string)
				}
				m.chatErrors[msg.ref] = msg.err.Error()
			} else {
				delete(m.chatErrors, msg.ref)
				m.storeChatBody(msg.ref, msg.body)
			}
			m.chatBodyVersion++
			if m.panel == discussionChatPanel {
				if preserveChatAnchor {
					m.restoreChatAnchor(anchor, prevScroll)
				} else {
					m.clampOrSnapChatScroll()
					m.ensureChatSelectionVisible()
				}
				return m, m.loadChatDocs()
			}
			if m.panel == chatPanel {
				if preserveStreamAnchor {
					m.restoreStreamAnchor(anchor, prevScroll)
					m.keepStreamSelectionVisible(selectedVisible)
				} else {
					m.clampOrSnapStreamScroll()
				}
				return m, m.loadChatDocs()
			}
		}
	case planPreparedMsg:
		if msg.generation != m.generation {
			if msg.cleanup != nil {
				msg.cleanup()
			}
			break
		}
		if msg.err != nil {
			m.openingPlan = false
			m.notice = "Cannot open document · " + msg.err.Error()
			break
		}
		if msg.cmd == nil {
			m.openingPlan = false
			break
		}
		cleanup, generation := msg.cleanup, msg.generation
		return m, tea.ExecProcess(msg.cmd, func(err error) tea.Msg {
			if cleanup != nil {
				cleanup()
			}
			return planClosedMsg{generation: generation, err: err}
		})
	case planClosedMsg:
		m.openingPlan = false
		if msg.generation == m.generation && msg.err != nil {
			m.notice = "Cannot open document · " + msg.err.Error()
		}
	}
	return m, nil
}

func (m *model) quit() tea.Cmd {
	m.cancel()
	return tea.Quit
}

func (m *model) handleKey(key tea.KeyMsg) tea.Cmd {
	if m.action != nil {
		if key.String() == "ctrl+c" || key.String() == "ctrl+d" {
			return m.quit()
		}
		return m.handleActionKey(key)
	}
	// Bubble Tea can deliver quick sequences such as gg or 12j in one event.
	if key.Type == tea.KeyRunes && len(key.Runes) > 1 && !key.Paste && !key.Alt && !m.editing {
		var cmds []tea.Cmd
		for i, r := range key.Runes {
			if m.editing {
				key.Runes = key.Runes[i:]
				if cmd := m.handleSearch(key); cmd != nil {
					cmds = append(cmds, cmd)
				}
				break
			}
			cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			if m.ctx.Err() != nil {
				return cmd
			}
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return tea.Batch(cmds...)
	}
	k := key.String()
	// Capture the currently visible fold target BEFORE dismissing any transient
	// notice banner (which expands viewport body room and would otherwise
	// expose a previously hidden card to Space/z on the same keypress).
	var foldTarget string
	if k == " " || k == "z" {
		if m.panel == chatPanel {
			foldTarget = m.streamTargetAnchor()
		} else if m.panel == discussionChatPanel {
			foldTarget = m.chatTargetAnchor()
		}
	}
	if m.notice != "" {
		m.notice = ""
		if m.inTeamChat() && k != "enter" {
			m.clampOrSnapStreamScroll()
		} else if m.team != "" && m.panel == discussionChatPanel {
			m.clampOrSnapChatScroll()
		}
	}
	if k == "ctrl+c" || k == "ctrl+d" {
		return m.quit()
	}
	if m.editing {
		return m.handleSearch(key)
	}
	if cmd, handled := m.handleMotion(k); handled {
		return cmd
	}
	if k == "esc" {
		k = "q"
	}
	if m.team == "" {
		return m.handlePicker(k)
	}
	switch k {
	case "x":
		m.openActions()
	case "p", "r":
		if k == "p" && m.panel == previewPanel {
			return m.openPlan(m.previewDoc.Path)
		}
		if k == "p" && m.panel == discussionChatPanel {
			return m.openChatDocumentInEditor()
		}
		target := plansPanel
		if k == "r" {
			target = resultsPanel
		}
		if target != m.panel {
			m.fileIndex, m.fileQuery = 0, nil
			m.switchView(target)
		}
	case "c":
		if m.panel != discussionsPanel {
			m.discIndex, m.discQuery = 0, nil
			if id := m.findTask(m.snapshot.TaskID).Discussion; id != "" {
				for i, d := range m.snapshot.Discussions {
					if d.ID == id {
						m.discIndex = i
						break
					}
				}
			}
			m.switchView(discussionsPanel)
		}
	case "f":
		if m.panel == discussionChatPanel {
			anchor := m.currentChatAnchor()
			prevScroll := m.scroll
			m.chatCompact = !m.chatCompact
			clear(m.chatDeferred)
			if m.chatFollow {
				m.snapChatScroll()
			} else {
				m.restoreChatAnchor(anchor, prevScroll)
			}
			return m.loadChatDocs()
		}
		if m.panel == chatPanel {
			anchor := m.currentStreamAnchor()
			prevScroll := m.scroll
			m.streamCompact = !m.streamCompact
			clear(m.chatDeferred)
			if m.streamFollow {
				m.snapStreamScroll()
			} else {
				m.restoreStreamAnchor(anchor, prevScroll)
				m.ensureStreamSelectionVisible()
			}
			return m.loadChatDocs()
		}
	case " ", "z":
		if m.panel == chatPanel {
			return m.toggleStreamMessageFold(foldTarget)
		}
		if m.panel == discussionChatPanel {
			return m.toggleChatCardFold(foldTarget)
		}
	case "R":
		if m.panel == discussionChatPanel || m.panel == chatPanel {
			return m.retryChatDocs()
		}
	case "O":
		if m.panel == chatPanel {
			return m.loadOlderChatPage()
		}
	case "s":
		if m.panel == discussionChatPanel {
			return m.openChatSummaryPreview()
		}
	case "a", "q", "h":
		if k != "a" && m.panel == previewPanel {
			if m.previewFrom == detailsPanel {
				m.switchView(detailsPanel)
				m.scroll = min(m.detailScroll, max(0, len(m.documentLines())-m.pageSize()))
				return nil
			}
			if m.previewFrom == chatPanel {
				return m.returnToStreamChat()
			}
			if m.previewFrom == discussionChatPanel {
				return m.returnToDiscussionChat()
			}
			if m.previewFrom == discussionsPanel {
				m.switchView(discussionsPanel)
			} else if m.previewDoc.Kind == "result" {
				m.switchView(resultsPanel)
			} else {
				m.switchView(plansPanel)
			}
			return nil
		}
		if k != "a" && m.panel == discussionChatPanel {
			m.switchView(discussionsPanel)
			return nil
		}
		if k != "a" && m.panel != m.list {
			m.switchView(m.list)
			if m.panel == chatPanel {
				m.restoreStreamViewport()
				return m.loadChatDocs()
			}
			break
		}
		if k != "a" && m.panel != chatPanel {
			return m.returnToStreamChat()
		}
		m.setTeam("")
		return m.refresh()
	case "t", "w":
		m.openPicker(k == "w")
	case "i":
		m.switchView(teamPanel)
	case "l", "o", "d":
		if m.inTeamChat() {
			id := m.snapshot.TaskID
			if id == "" {
				id = m.selectedStreamMessage().TaskID
			}
			if m.findTask(id).ID == "" {
				m.notice = "Select a task to view details"
				return nil
			}
			m.task = id
		}
		m.detailRef = ""
		m.switchView(detailsPanel)
	case "e":
		m.switchView(eventsPanel)
	case "?":
		m.switchView(helpPanel)
	case "b":
		m.attention = !m.attention
		m.switchView(tasksPanel)
		m.syncSelection()
	case "/":
		m.editing = true
		if !m.browsing() && m.panel != discussionsPanel && m.panel != chatPanel {
			m.switchView(m.list)
		}
	case "enter":
		if m.panel == chatPanel {
			return m.openStreamMessagePreview()
		}
		if m.panel == discussionsPanel {
			return m.openDiscussionChat()
		}
		if m.browsing() {
			if docs := m.documents(); len(docs) > 0 {
				m.previewFrom = m.panel
				return m.preview(docs[min(m.fileIndex, len(docs)-1)])
			}
		}
		if m.panel == tasksPanel {
			if task := m.selectedTask(); task.ID != "" {
				return m.selectConversation(task.ID)
			}
			return nil
		}
		if m.panel == detailsPanel && !m.detailsShowsWorker() {
			if d, ok := m.detailFile(); ok {
				return m.previewDetail(d)
			}
		}
		if m.panel == workersPanel || m.panel == detailsPanel {
			return m.focus()
		}
	}
	return nil
}

func (m *model) handleMouse(msg tea.MouseMsg) tea.Cmd {
	if m.editing || !m.loaded {
		return nil
	}
	if cmd, handled := m.navigationMouse(msg); handled {
		return cmd
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		dir := 1
		if msg.Button == tea.MouseButtonWheelUp {
			dir = -1
		}
		prevFocus := ""
		if m.panel == discussionChatPanel {
			prevFocus = m.chatVisibleFocusKey()
		} else if m.inTeamChat() {
			prevFocus = m.streamVisibleFocusKey()
		}
		m.moveBy(3 * dir)
		if m.inTeamChat() {
			m.syncStreamSelectionToViewport()
			return m.onStreamScrolled(prevFocus, dir)
		}
		return m.onChatScrolled(prevFocus)
	case tea.MouseButtonLeft:
		if msg.Action == tea.MouseActionPress && m.team != "" {
			if m.inTeamChat() {
				return m.handleStreamClick(msg.X, msg.Y)
			}
			if m.panel == discussionChatPanel {
				return m.handleChatroomClick(msg.X, msg.Y)
			}
			if m.browsing() {
				header, footer, _ := m.frame(m.width, m.height)
				docs := m.documents()
				room := m.height - len(header) - len(footer)
				row := msg.Y - len(header) - 1
				i := max(0, min(m.fileIndex, len(docs)-1)-room+2) + row
				if row >= 0 && row < room-1 && i < len(docs) {
					m.fileIndex = i
					m.previewFrom = m.panel
					return m.preview(docs[i])
				}
				return nil
			}

		}
	}
	return nil
}

func (m *model) switchView(p panel) {
	if m.panel == chatPanel && p != chatPanel {
		m.saveStreamViewport()
	}
	if p != previewPanel {
		m.previewRows = nil
		m.previewBody = ""
	}
	m.panel = p
	m.scroll = 0
	if p == chatPanel {
		m.query, m.attention = nil, false
		m.task = m.snapshot.TaskID
	}
	if p == chatPanel || p == tasksPanel || p == workersPanel {
		m.list = p
	}
}

func (m *model) selectedTeam() string {
	if m.picker < len(m.pickerTeams) && m.picker >= 0 {
		return m.pickerTeams[m.picker].ID
	}
	return ""
}

func (m *model) updateTeamPicker(selected string) {
	query := strings.ToLower(strings.TrimSpace(string(m.pickerQuery)))
	if m.showHistory && query == "" {
		m.pickerTeams = m.teams
	} else {
		m.pickerTeams = nil
		for _, team := range m.teams {
			if !m.showHistory && !team.Active() {
				continue
			}
			if query != "" && !match(query, team.TeamTitle, team.Title, team.ID, team.MainAgent, team.MainSession) {
				continue
			}
			m.pickerTeams = append(m.pickerTeams, team)
		}
	}
	m.picker = max(0, min(m.picker, len(m.pickerTeams)-1))
	for i, team := range m.pickerTeams {
		if team.ID == selected {
			m.picker = i
			return
		}
	}
}

func (m *model) handlePicker(k string) tea.Cmd {
	switch k {
	case "h":
		selected := m.selectedTeam()
		m.showHistory = !m.showHistory
		m.updateTeamPicker(selected)
	case "/":
		m.editing = true
	case "q":
		return m.quit()
	case "l", "o", "enter":
		if team := m.selectedTeam(); team != "" {
			m.setTeam(team)
			return m.refresh()
		}
	case "?":
		m.notice = "j/k move, gg/G first/last, Ctrl+F/B page, / search, n/N matches, l, o or Enter open, h history."
	}
	return nil
}

func (m *model) focus() tea.Cmd {
	if m.detailsShowsWorker() {
		return m.focusWorker(m.selectedWorker(), "")
	}
	task := m.selectedTask()
	worker := m.findWorker(task.Worker)
	if worker.ID == "" {
		m.notice = "No worker is assigned to this task"
		return nil
	}
	note := ""
	if worker.Active != "" && worker.Active != task.ID {
		note = "Opened worker · now assigned to " + m.taskLabel(worker.Active)
	}
	return m.focusWorker(worker, note)
}

func (m *model) focusWorker(worker board.Worker, note string) tea.Cmd {
	if m.focusPending {
		return nil
	}
	if m.problem != nil {
		m.notice = "Terminal routing will resume when the service reconnects"
		return nil
	}
	if !worker.Online || worker.Block == "" || m.snapshot.Team.Session == "" {
		m.notice = "This worker has no Rex terminal to open"
		return nil
	}
	m.focusPending = true
	ctx, client, generation := m.request, m.client, m.generation
	session, block, label := m.snapshot.Team.Session, worker.Block, m.workerName(worker)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		err := client.Focus(ctx, session, block)
		return focusMsg{generation: generation, label: label, note: note, err: err}
	}
}

func (m *model) syncSelection() {
	tasks := m.visibleTasks()
	workers := m.visibleWorkers()
	if m.list == chatPanel && m.snapshot.TaskID != "" {
		m.task = m.snapshot.TaskID
	} else if len(tasks) > 0 && indexOfTask(tasks, m.task) < 0 {
		m.task = tasks[0].ID
	}
	if len(workers) > 0 && indexOfWorker(workers, m.worker) < 0 {
		m.worker = workers[0].ID
	}
}

func indexOfTask(tasks []board.Task, id string) int {
	for i, task := range tasks {
		if task.ID == id {
			return i
		}
	}
	return -1
}

func indexOfWorker(workers []board.Worker, id string) int {
	for i, worker := range workers {
		if worker.ID == id {
			return i
		}
	}
	return -1
}

func (m *model) visibleTasks() []board.Task {
	query := strings.ToLower(strings.TrimSpace(string(m.query)))
	var visible []board.Task
	for _, task := range m.snapshot.Tasks {
		if m.attention && !task.ReviewPaused && !task.Hold && !board.NeedsAttention(task.State) {
			continue
		}
		if query != "" {
			worker := m.findWorker(task.Worker)
			if !match(query, m.taskLabel(task.ID), task.Key, task.ID, task.State, task.Reason, m.workerName(worker), worker.Role, worker.Model) {
				continue
			}
		}
		visible = append(visible, task)
	}
	return visible
}

func (m *model) visibleWorkers() []board.Worker {
	query := strings.ToLower(strings.TrimSpace(string(m.query)))
	var visible []board.Worker
	for _, worker := range m.snapshot.Workers {
		if query == "" || match(query, m.workerName(worker), worker.ID, worker.Title, worker.Model, worker.Role, m.taskLabel(worker.Active), worker.Activity()) {
			visible = append(visible, worker)
		}
	}
	return visible
}

func match(query string, fields ...string) bool {
	return strings.Contains(strings.ToLower(strings.Join(fields, " ")), query)
}

func (m *model) selectedTask() board.Task {
	for _, task := range m.visibleTasks() {
		if task.ID == m.task {
			return task
		}
	}
	return board.Task{}
}

func (m *model) selectedWorker() board.Worker {
	for _, worker := range m.visibleWorkers() {
		if worker.ID == m.worker {
			return worker
		}
	}
	return board.Worker{}
}

func (m *model) openPlan(path string) tea.Cmd {
	if m.openingPlan {
		return nil
	}
	if path == "" {
		m.notice = "No file is available for this document"
		return nil
	}
	m.openingPlan = true
	client, generation := m.client, m.generation
	var digest string
	for _, doc := range m.snapshot.Documents {
		if doc.Path == path {
			digest = doc.Digest
			break
		}
	}
	return func() tea.Msg {
		cmd, cleanup, err := client.OpenPlan(path, digest)
		return planPreparedMsg{generation: generation, cmd: cmd, cleanup: cleanup, err: err}
	}
}

func (m *model) findTask(id string) board.Task {
	if id == "" {
		return board.Task{}
	}
	for _, task := range m.snapshot.Tasks {
		if task.ID == id {
			return task
		}
	}
	return board.Task{}
}

func (m *model) findWorker(id string) board.Worker {
	for _, worker := range m.snapshot.Workers {
		if worker.ID == id {
			return worker
		}
	}
	return board.Worker{}
}

func (m *model) taskLabel(id string) string {
	if id == "" {
		return "—"
	}
	if label, ok := m.taskLabelsByID[id]; ok {
		return label
	}
	return fmt.Sprintf("Task %s", shortID(id))
}

func (m *model) indexLabels() {
	m.taskLabelsByID = make(map[string]string, len(m.snapshot.Tasks))
	for i, task := range m.snapshot.Tasks {
		m.taskLabelsByID[task.ID] = fmt.Sprintf("T%d  %s", i+1, taskTitle(task))
	}
	counts := make(map[string]int, len(m.snapshot.Workers))
	for _, worker := range m.snapshot.Workers {
		counts[workerLabel(worker)]++
	}
	m.workerNames = make(map[string]string, len(m.snapshot.Workers))
	for _, worker := range m.snapshot.Workers {
		label := workerLabel(worker)
		if counts[label] > 1 {
			label += " (" + shortID(worker.ID) + ")"
		}
		m.workerNames[worker.ID] = label
	}
}

func (m *model) workerName(worker board.Worker) string {
	return fallback(m.workerNames[worker.ID], workerLabel(worker))
}
