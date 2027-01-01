package bus

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/origin"
)

const (
	dashboardEventLimit = 200
	dashboardChatLimit  = 500
	maxChatSummaryBytes = 8192
)

// Look up the root key only to distinguish a stored fallback label from a
// native session ID, including teams created by previous service versions.
const dashboardTeamFrom = ` FROM teams t LEFT JOIN identities i ON i.team=t.id AND i.key LIKE 'root:%'`

const dashboardSessionKinds = `'session.invited','session.connected','session.message','session.reply','session.sent','team.transfer_requested'`

const dashboardTeamVisible = `(json_array_length(CAST(t.state AS TEXT),'$.Tasks') > 0
	OR json_array_length(CAST(t.state AS TEXT),'$.Discussions') > 0
	OR EXISTS(SELECT 1 FROM json_each(CAST(t.state AS TEXT),'$.PlanVersions'))
	OR EXISTS(SELECT 1 FROM messages m WHERE m.team=t.id AND m.kind IN (` + dashboardSessionKinds + `)))`

const dashboardTeams = `SELECT t.state, coalesce(i.key,''),
	(SELECT count(*) FROM messages m JOIN deliveries d USING(seq)
	 WHERE m.team=t.id AND m.kind IN (` + dashboardSessionKinds + `) AND d.state IN (` + unreadStates + `)` +
	availableInvitations + `)` + dashboardTeamFrom + ` WHERE ` + dashboardTeamVisible

type originRef struct{ task, queue, key string }

// WatchDashboardList follows all teams, including the first task of a new team.
// Capture the cursor before reading so a racing commit wakes the next request.
func (b *Broker) WatchDashboardList(ctx context.Context, after int64) ([]board.Summary, int64, error) {
	b.mu.Lock()
	version, changed := b.signalVersion, b.signal
	b.mu.Unlock()
	if after == version {
		// Native session metadata can change without a broker notification.
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-changed:
			b.mu.Lock()
			version = b.signalVersion
			b.mu.Unlock()
		case <-time.After(2 * time.Second):
		}
	}
	teams, err := b.ListDashboard(ctx)
	return teams, version, err
}

// ListDashboard returns collaboration teams, ordered by most recent
// activity. It deliberately avoids actor resolution, which can create a team.
func (b *Broker) ListDashboard(ctx context.Context) ([]board.Summary, error) {
	rows, err := b.db.QueryContext(ctx, dashboardTeams)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var summaries []board.Summary
	receipts := make(map[string]originRef)
	for rows.Next() {
		var raw []byte
		var key string
		var inbox int
		if err := rows.Scan(&raw, &key, &inbox); err != nil {
			return nil, err
		}
		var t struct {
			PlanVersions                                                            map[string]json.RawMessage
			ID, Root, OriginBlock, SessionTitle, RexSession                         string
			TeamTitle, MainAgent, MainSession                                       string
			DashboardVersion, DashboardCreated, DashboardUpdated, DashboardFinished int64
			Tasks                                                                   []struct {
				ID, Queue, State, Title string
				Loop                    *struct{ Paused bool }
				Hold                    bool
			}
			Discussions []struct {
				State string
			}
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, err
		}
		activeDiscussions := 0
		for _, d := range t.Discussions {
			if discussionStateLive(d.State) {
				activeDiscussions++
			}
		}
		summary := board.Summary{
			ID: t.ID, Title: t.SessionTitle, Directory: t.Root, Session: t.RexSession, Origin: t.OriginBlock,
			Plans: len(t.PlanVersions), Discussions: len(t.Discussions), ActiveDiscussions: activeDiscussions,
			TeamTitle: t.TeamTitle, MainAgent: t.MainAgent, MainSession: t.MainSession,
			Version: t.DashboardVersion, Created: t.DashboardCreated, Updated: t.DashboardUpdated, Finished: t.DashboardFinished,
			SessionInbox: inbox,
		}
		for _, j := range t.Tasks {
			countDashboardTask(&summary, j.State, j.Hold || j.Loop != nil && j.Loop.Paused)
		}
		if len(t.Tasks) > 0 {
			summary.TeamTitle = cmp.Or(t.TeamTitle, t.Tasks[0].Title)
			receipts[t.ID] = originRef{t.Tasks[0].ID, t.Tasks[0].Queue, key}
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(summaries, func(a, b board.Summary) int {
		return cmp.Or(cmp.Compare(b.Updated, a.Updated), cmp.Compare(a.ID, b.ID))
	})
	// The connection is released. Prioritize live work within the lookup
	// budget without changing the user's list order.
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	for _, active := range []bool{true, false} {
		for i, s := range summaries {
			if s.Active() == active {
				b.resolveOrigin(ctx, &summaries[i], receipts[s.ID])
			}
		}
	}
	return summaries, nil
}

// The first assignment is always owned by the team root. Only decorate the
// read-only view, never the broker's routing identity or the Rex session.
func (b *Broker) resolveOrigin(ctx context.Context, s *board.Summary, ref originRef) {
	session := s.MainSession
	if session != "" && (ref.key == rootKey("session:"+session, s.Directory) || ref.key == rootKey("rex:"+session, s.Directory)) {
		session = ""
	}
	id := b.origins.Resolve(ctx, origin.Query{
		Agent: s.MainAgent, Session: session, Workspace: s.Directory,
		Task: ref.task, Queue: ref.queue, Since: s.Created,
	})
	if id.Session != "" {
		s.MainAgent, s.MainSession = id.Agent, id.Session
		s.Title = cmp.Or(id.Title, s.Title)
	}
}

// WatchDashboard waits for a different revision, or returns the current
// snapshot when the wait expires. It holds no database transaction while idle.
func (b *Broker) WatchDashboard(ctx context.Context, teamID, taskID string, afterRevision int64, wait time.Duration) (board.Snapshot, error) {
	if teamID == "" || afterRevision < 0 || wait < 0 || wait > 30*time.Second {
		return board.Snapshot{}, errors.New("invalid dashboard watch request")
	}
	if wait == 0 {
		return b.dashboardSnapshot(ctx, teamID, taskID)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		// Subscribe before the read so a commit racing with it cannot be lost.
		changed := b.watch()
		var version int64
		err := b.db.QueryRowContext(ctx, `SELECT coalesce(json_extract(CAST(t.state AS TEXT), '$.DashboardVersion'), 0)
			FROM teams t WHERE t.id=? AND `+dashboardTeamVisible, teamID).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return board.Snapshot{}, errors.New("unknown dashboard team")
		}
		if err != nil {
			return board.Snapshot{}, err
		}
		if version != afterRevision {
			return b.dashboardSnapshot(ctx, teamID, taskID)
		}
		select {
		case <-ctx.Done():
			return board.Snapshot{}, ctx.Err()
		case <-changed:
			continue
		case <-timer.C:
			return b.dashboardSnapshot(ctx, teamID, taskID)
		}
	}
}

func (b *Broker) dashboardSnapshot(ctx context.Context, teamID, taskID string) (board.Snapshot, error) {
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return board.Snapshot{}, err
	}
	defer func() { _ = db.Rollback() }()
	var raw []byte
	var key string
	var inbox int
	if err := db.QueryRowContext(ctx, dashboardTeams+" AND t.id=?", teamID).Scan(&raw, &key, &inbox); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return board.Snapshot{}, errors.New("unknown dashboard team")
		}
		return board.Snapshot{}, err
	}
	var t team
	if err := json.Unmarshal(raw, &t); err != nil {
		return board.Snapshot{}, err
	}
	snapshot := t.dashboardSnapshot(b.home)
	snapshot.Team.SessionInbox = inbox
	usage, err := (&transaction{team: &t, db: db}).budgetStatus()
	if err != nil {
		return board.Snapshot{}, err
	}
	snapshot.Usage, snapshot.BudgetStop = usage.Usage, usage.Exhausted
	byID := make(map[string]board.Usage, len(usage.Workers))
	for _, item := range usage.Workers {
		byID[item.Agent] = item.Usage
	}
	for i := range snapshot.Workers {
		w := &snapshot.Workers[i]
		w.Usage = byID[w.ID]
	}
	rows, err := db.QueryContext(ctx, `SELECT happened, task, worker, kind, detail
		FROM dashboard_events WHERE team=? ORDER BY seq DESC LIMIT ?`, teamID, dashboardEventLimit)
	if err != nil {
		return board.Snapshot{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var event board.Event
		if err := rows.Scan(&event.Time, &event.Task, &event.Worker, &event.Kind, &event.Text); err != nil {
			return board.Snapshot{}, err
		}
		snapshot.Events = append(snapshot.Events, event)
	}
	if err := rows.Err(); err != nil {
		return board.Snapshot{}, err
	}
	page, err := projectTeamChatPage(ctx, db, &t, taskID, "", "", dashboardChatLimit, true)
	if err != nil {
		return board.Snapshot{}, err
	}
	snapshot.TaskID = taskID
	snapshot.Chat = page.messages
	snapshot.ChatTotal = page.total
	snapshot.ChatStatusTotal = page.statusTotal
	snapshot.ChatTruncated = page.hasMore
	snapshot.ChatCursor = page.cursor
	if err := db.Commit(); err != nil {
		return board.Snapshot{}, err
	}
	if len(t.Tasks) > 0 {
		b.resolveOrigin(ctx, &snapshot.Team, originRef{t.Tasks[0].ID, t.Tasks[0].Queue, key})
	}
	return snapshot, nil
}

// ReadDashboardMessage returns the full persisted text of a user-visible team
// message for read-only dashboard preview without modifying delivery state.
func (b *Broker) ReadDashboardMessage(ctx context.Context, teamID, messageID string) (string, error) {
	if teamID == "" || messageID == "" {
		return "", errors.New("specify team and message ref")
	}
	var body string
	err := b.db.QueryRowContext(ctx, `SELECT body FROM messages
		WHERE team=? AND id=?
		  AND kind IN ('task.assign','message.question','message.send','message.reply','decision.request','decision.response','task.overlap',`+dashboardSessionKinds+`)`,
		teamID, messageID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("unknown dashboard message")
	}
	if err != nil {
		return "", err
	}
	return body, nil
}

// ReadDashboardChatPage returns one bounded chronological page of historical
// team chat messages strictly older than before or strictly newer than after
// (or the latest page when both are empty), using the exact same projection
// and ordering as WatchDashboard.
func (b *Broker) ReadDashboardChatPage(ctx context.Context, teamID, taskID, before, after string, limit int) (board.ChatPage, error) {
	if teamID == "" {
		return board.ChatPage{}, errors.New("specify team")
	}
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return board.ChatPage{}, err
	}
	defer func() { _ = db.Rollback() }()
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT t.state FROM teams t WHERE t.id=? AND `+dashboardTeamVisible, teamID).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return board.ChatPage{}, errors.New("unknown dashboard team")
		}
		return board.ChatPage{}, err
	}
	var t team
	if err := json.Unmarshal(raw, &t); err != nil {
		return board.ChatPage{}, err
	}
	page, err := projectTeamChatPage(ctx, db, &t, taskID, before, after, limit, false)
	if err != nil {
		return board.ChatPage{}, err
	}
	if err := db.Commit(); err != nil {
		return board.ChatPage{}, err
	}
	return board.ChatPage{
		TaskID: taskID, Messages: page.messages,
		Total:      page.total,
		Version:    t.DashboardVersion,
		HasMore:    page.hasMore,
		Cursor:     page.cursor,
		HasNewer:   page.hasNewer,
		NextCursor: page.nextCursor,
	}, nil
}

func (t *team) dashboardSnapshot(home string) board.Snapshot {
	root := t.rootMember()
	activeDiscussions := 0
	for _, d := range t.Discussions {
		if d.live() {
			activeDiscussions++
		}
	}
	snapshot := board.Snapshot{Team: board.Summary{
		ID: t.ID, Title: t.SessionTitle, Directory: t.Root, Session: t.RexSession, Origin: t.OriginBlock,
		Plans: len(t.PlanVersions), Discussions: len(t.Discussions), ActiveDiscussions: activeDiscussions,
		TeamTitle: t.publicTitle(), MainAgent: t.MainAgent, MainSession: t.MainSession,
		Version: t.DashboardVersion, Created: t.DashboardCreated, Updated: t.DashboardUpdated, Finished: t.DashboardFinished,
	}}
	index := make(map[string]*task, len(t.Tasks))
	for _, j := range t.Tasks {
		index[j.ID] = j
	}
	discIndex := make(map[string]*discussion, len(t.Discussions))
	for _, d := range t.Discussions {
		discIndex[d.ID] = d
		stalled, stallReason := d.detectStall()
		bd := board.Discussion{
			ActionRevision: t.discussionActionRevision(root, d),
			ID:             d.ID, Title: d.Title, State: d.State, Reason: d.Reason, Mode: d.Mode,
			Round: d.CurrentRound, MaxRounds: d.MaxRounds,
			Stalled: stalled, StallReason: stallReason,
			PlanRef: d.PlanRef, TopicRef: d.TopicRef, SummaryRef: d.SummaryRef,
			Created: d.CreatedAt, Updated: d.UpdatedAt, Finished: d.FinishedAt,
		}
		for _, p := range d.Participants {
			bp := board.DiscussionParticipant{
				Key: p.Key, Member: p.Member, Focus: p.Focus, LatestStance: d.latestStance(p.Key),
			}
			if m := t.member(p.Member); m != nil {
				bp.Provider, bp.Role = m.Provider, m.Role
			}
			bd.Participants = append(bd.Participants, bp)
		}
		if d.Synthesizer != nil {
			sp := board.DiscussionParticipant{
				Key: d.Synthesizer.Key, Member: d.Synthesizer.Member, Focus: d.Synthesizer.Focus,
			}
			if m := t.member(d.Synthesizer.Member); m != nil {
				sp.Provider, sp.Role = m.Provider, m.Role
			}
			bd.Synthesizer = &sp
		}
		if d.Synthesis != nil {
			state, reason := t.liveSynthesisState(*d.Synthesis)
			bd.Synthesis = &board.DiscussionTurn{
				Participant: d.Synthesis.Participant,
				Task:        d.Synthesis.Task,
				Round:       d.Synthesis.Round,
				State:       state,
				Stance:      "synthesis",
				Summary:     d.Synthesis.Summary,
				Reason:      reason,
				ResultRef:   d.Synthesis.ResultRef,
				CompletedAt: d.Synthesis.CompletedAt,
			}
		}
		for _, syn := range d.SynthesisHistory {
			state, reason := t.liveSynthesisState(syn)
			bd.SynthesisHistory = append(bd.SynthesisHistory, board.DiscussionTurn{
				Participant: syn.Participant,
				Task:        syn.Task,
				Round:       syn.Round,
				State:       state,
				Stance:      "synthesis",
				Summary:     syn.Summary,
				Reason:      reason,
				ResultRef:   syn.ResultRef,
				CompletedAt: syn.CompletedAt,
			})
		}
		for _, g := range d.Guidance {
			bd.Guidance = append(bd.Guidance, board.DiscussionGuidance{
				BeforeRound: g.BeforeRound, Ref: g.Ref, PlanRef: g.PlanRef, CreatedAt: g.CreatedAt,
			})
		}
		for _, rd := range d.Rounds {
			brd := board.DiscussionRound{Round: rd.Round, DocRef: rd.DocRef, FinishedAt: rd.FinishedAt}
			for _, turn := range rd.Turns {
				state, reason := t.liveTurnState(turn)
				brd.Turns = append(brd.Turns, board.DiscussionTurn{
					Participant: turn.Participant, Task: turn.Task, State: state,
					Stance: turn.Stance, Summary: turn.Summary, Reason: reason,
					ResultRef: turn.ResultRef, CompletedAt: turn.CompletedAt,
					CompletedOrder: turn.CompletedOrder,
				})
			}
			bd.Rounds = append(bd.Rounds, brd)
		}
		snapshot.Discussions = append(snapshot.Discussions, bd)
	}
	for _, d := range t.Documents {
		item := board.Document{Ref: d.Ref, Name: filepath.Base(d.Path), Path: filepath.Join(home, d.Path), Kind: d.Kind, Title: d.Title, Digest: d.Digest, Discussion: d.Discussion, Task: d.Task, Verification: d.Verification}
		if disc := discIndex[d.Discussion]; disc != nil {
			item.State = cmp.Or(d.State, disc.State)
			item.Title = cmp.Or(d.Title, disc.Title)
		}
		if v := t.PlanVersions[d.PlanRef]; v != nil {
			item.Plan, item.Version, item.State, item.ApprovedBy = v.ID, v.Version, v.State, v.ApprovedBy
			if name, err := filepath.Rel(filepath.Dir(t.planPath(v.Ref)), d.Path); err == nil && filepath.IsLocal(name) {
				item.Name = name
			}
			item.Title = cmp.Or(d.Title, v.Title)
		}
		if j := index[d.Task]; j != nil {
			item.Title = cmp.Or(item.Title, j.dashboardTitle())
			item.State, item.Batch = j.State, j.Batch
			if d.Kind == "result" && j.Result.Ref != d.Ref {
				item.State = "superseded"
			}
			if d.Kind == "artifact" {
				v := j.Artifacts[d.Key]
				item.State = "superseded"
				item.Version = d.ArtifactVersion
				if v.Ref == d.Ref && !v.Stale {
					item.State = "published"
				}
			}
			item.Acknowledged = j.AckedRef == d.Ref
		}
		snapshot.Documents = append(snapshot.Documents, item)
	}
	slices.SortFunc(snapshot.Documents, func(a, b board.Document) int {
		return cmp.Or(cmp.Compare(a.Plan, b.Plan), cmp.Compare(b.Version, a.Version), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Ref, b.Ref))
	})
	completed := make(map[string]int)
	for _, j := range t.Tasks {
		countDashboardTask(&snapshot.Team, j.State, j.Hold || j.Loop != nil && j.Loop.Paused)
		if j.State == "done" && !j.Hold {
			completed[j.Worker]++
		}
		item := board.Task{
			ActionRevision: t.taskActionRevision(root, j),
			CanAccept:      root != nil && j.Owner == root.ID && j.State == "review" && t.reviewAcceptError(j) == nil,
			ID:             j.ID, Key: j.Key, Title: j.dashboardTitle(), State: j.State, Worker: j.Worker, Reason: j.Reason,
			Parent: j.ParentTask, Execution: j.Execution, Branch: j.TargetBranch,
			Discussion: j.Discussion, DiscussionRound: j.DiscussionRound, Participant: j.ParticipantKey, Stance: j.Stance,
			Hold: j.Hold, Dependencies: j.Dependencies,
			Created: j.DashboardCreated, Assigned: j.DashboardAssigned, Started: j.DashboardStarted, Finished: j.DashboardFinished,
		}
		if j.PlanRef == "" || t.PlanVersions[j.PlanRef] != nil {
			item.DocumentRefs = t.required(j)
		}
		if j.Assignment != "" && !slices.Contains(item.DocumentRefs, j.Assignment) {
			item.DocumentRefs = append(item.DocumentRefs, j.Assignment)
		}
		if j.State == awaitingPeerReply {
			item.AwaitingReply = j.ReplyWait
		}
		if l := j.Loop; l != nil {
			item.ReviewRound, item.ReviewPaused, item.ReviewHistory = j.reviewRound(), l.Paused, l.History
			for _, a := range t.Members {
				if a.Queue == j.ReviewerQueue {
					item.Reviewer = a.ID
					break
				}
			}
		}
		if j.PlanRef != "" {
			if v := t.PlanVersions[j.PlanRef]; v != nil {
				item.PlanRef = v.Ref
				item.PlanVersion = v.Version
				if home != "" {
					item.PlanPath = filepath.Join(home, t.planPath(j.PlanRef))
				}
			}
		}
		// Exclude held results from task progress. Historical files remain browsable.
		switch j.State {
		case "review", "pending_integration", "integrating", "integration_blocked", "done":
			if !j.Hold {
				item.Result, item.Commit = j.Result.Summary, j.effectiveCommit()
			}
		}
		for _, dep := range j.Dependencies {
			if !dependencyReady(j, index[dep]) {
				item.WaitingFor = append(item.WaitingFor, dep)
			}
		}
		for _, input := range j.ArtifactInputs {
			_, ready := t.artifactVersion(input)
			item.ArtifactInputs = append(item.ArtifactInputs, board.ArtifactInput{Task: input.Task, Key: input.Key, Ready: ready})
		}
		snapshot.Tasks = append(snapshot.Tasks, item)
	}
	for _, a := range t.Members {
		if a.Parent == "" {
			continue
		}
		snapshot.Workers = append(snapshot.Workers, board.Worker{
			ActionRevision: t.workerActionRevision(root, a),
			CanControl:     root != nil && a.Parent == root.ID,
			ID:             a.ID, Title: a.Title, Provider: a.Provider, Role: a.Role, Model: a.Model,
			Effort: a.Effort, Mode: a.Mode, Directory: a.Dir, Block: a.Block, Active: a.Active,
			Name: a.Worker, Online: a.Online, Starting: a.Starting, Busy: a.Busy, Held: a.Held,
			Completed: completed[a.ID], Updated: a.DashboardUpdated, TakenOver: a.TakenOver, NeedsInput: t.needsInput(a),
		})
	}
	return snapshot
}

// The first assignment belongs to the root. Only its public title is safe
// to use as a fallback, never its description or a worker's instructions.
func (t *team) publicTitle() string {
	if len(t.Tasks) == 0 {
		return t.TeamTitle
	}
	return cmp.Or(t.TeamTitle, t.Tasks[0].Title)
}

func (j *task) dashboardTitle() string {
	return j.displayTitle(&member{})
}

func countDashboardTask(summary *board.Summary, state string, hold bool) {
	summary.Total++
	switch {
	case state == "done" && !hold:
		summary.Done++
	case state == "cancelled":
		summary.Cancelled++
	case state == "failed":
		summary.Failed++
	case hold || board.NeedsAttention(state):
		summary.Blocked++
	case state == "running":
		summary.Running++
	default:
		summary.Waiting++
	}
}
