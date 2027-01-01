package bus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WaitRequest waits for unread team events without acknowledging them.
type WaitRequest struct {
	Root, Directory, MainAgent, MainSession string
	Team                                    string        `json:"team,omitempty"`
	Token                                   string        `json:"-"`
	After                                   int64         `json:"after,omitempty"`
	Until                                   string        `json:"until,omitempty"`
	Stream                                  bool          `json:"stream,omitempty"`
	Wait                                    time.Duration `json:"wait_ns,omitempty"`
}

// WaitEvent is a compact read-only summary of a queued event.
type WaitEvent struct {
	Batch string `json:"batch,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Seq   int64  `json:"seq"`
	ID    string `json:"id"`
	Kind  string `json:"type"`
	From  string `json:"from,omitempty"`
	Task  string `json:"task,omitempty"`
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
}

// WaitResult reports ready events and team completion state.
type WaitResult struct {
	Team      string      `json:"team"`
	Workspace string      `json:"workspace,omitempty"`
	Cursor    int64       `json:"cursor"`
	AllDone   bool        `json:"all_done"`
	More      bool        `json:"more,omitempty"`
	Prompt    string      `json:"prompt,omitempty"`
	Events    []WaitEvent `json:"events"`
}

const watcherGraceWindow = 5 * time.Second

// WaitEvents blocks until matching queued events arrive (or all tasks finish
// when Until == "all_done"), up to 25 seconds per call. It never acknowledges
// events so the waking agent can still call receive with full context.
func (b *Broker) WaitEvents(ctx context.Context, req WaitRequest) (WaitResult, error) {
	if req.After < 0 || req.Wait < 0 || req.Wait > 30*time.Second {
		return WaitResult{}, errors.New("invalid wait parameters")
	}
	until := req.Until
	if until == "" {
		until = "any"
	}
	if until != "any" && until != "all_done" {
		return WaitResult{}, errors.New("until must be any or all_done")
	}
	target, err := b.resolveWaitTarget(ctx, req)
	if err != nil {
		return WaitResult{}, err
	}
	handOff := false
	if req.Token == "" {
		finish := b.watchRoot(target.scope)
		defer func() { finish(handOff && ctx.Err() == nil) }()
	}

	deadline := time.Now().Add(req.Wait)
	inspect := func() (WaitResult, error) {
		res, err := b.inspectWait(ctx, target, req)
		handOff = err == nil
		return res, err
	}
	for {
		changed := b.watch()
		res, err := inspect()
		if err != nil {
			return WaitResult{}, err
		}
		ready := (until == "any" && len(res.Events) > 0) || (until == "all_done" && res.AllDone)
		if ready || req.Wait == 0 || req.Stream && res.AllDone {
			return res, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return res, nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			return WaitResult{}, ctx.Err()
		case <-timer.C:
			return inspect()
		case <-changed:
			timer.Stop()
		}
	}
}

type waitTarget struct {
	scope   rootWatch
	actorID string
}

func workerWaitTarget(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, token string) (waitTarget, error) {
	var target waitTarget
	err := db.QueryRowContext(ctx, "SELECT team,actor FROM identities WHERE key=?", workerKey(token)).
		Scan(&target.scope.teamID, &target.actorID)
	if errors.Is(err, sql.ErrNoRows) {
		return waitTarget{}, errors.New("unknown worker identity")
	}
	return target, err
}

func (b *Broker) resolveWaitTarget(ctx context.Context, req WaitRequest) (waitTarget, error) {
	if req.Token != "" {
		return workerWaitTarget(ctx, b.db, req.Token)
	}
	teamID := strings.TrimSpace(req.Team)
	if teamID == "" {
		return waitTarget{}, errors.New("specify --team or run inside a managed worker")
	}
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return waitTarget{}, err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return waitTarget{}, errors.New("unknown team")
		}
		return waitTarget{}, err
	}
	if err := tx.checkWaitController(req); err != nil {
		return waitTarget{}, err
	}
	root := tx.rootMember()
	if root == nil {
		return waitTarget{}, errors.New("team has no root member")
	}
	return waitTarget{scope: tx.rootWatch(), actorID: root.ID}, nil
}

func (b *Broker) inspectWait(ctx context.Context, target waitTarget, req WaitRequest) (WaitResult, error) {
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WaitResult{}, err
	}
	defer func() { _ = db.Rollback() }()
	teamID, actorID := target.scope.teamID, target.actorID
	if req.Token != "" {
		current, err := workerWaitTarget(ctx, db, req.Token)
		if err != nil {
			return WaitResult{}, err
		}
		if current != target {
			return WaitResult{}, errors.New("worker identity changed during watch")
		}
	}
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		return WaitResult{}, err
	}
	if req.Token == "" {
		if tx.rootWatch() != target.scope {
			return WaitResult{}, errors.New("this session does not control the selected team")
		}
		if err := tx.checkWaitController(req); err != nil {
			return WaitResult{}, err
		}
	}
	after := req.After
	msgs, err := tx.pendingEvents(ctx, actorID, after, wakePageSize+1)
	if err != nil {
		return WaitResult{}, err
	}
	more := len(msgs) > wakePageSize
	if more {
		msgs = msgs[:wakePageSize]
	}

	cur := after
	outEvents := make([]WaitEvent, 0, len(msgs))
	for _, m := range msgs {
		if m.Seq > cur {
			cur = m.Seq
		}
		ev := WaitEvent{Seq: m.Seq, ID: m.ID, Kind: m.Kind, From: m.From, Task: m.Task}
		if m.Task != "" {
			if j := tx.task(m.Task); j != nil {
				ev.Title, ev.Batch = j.Title, j.Batch
			}
		}
		text := m.Text
		if strings.HasPrefix(m.Kind, "discussion.") {
			if dev, ok := decodeDiscussionEvent(tx.team, m.Text); ok {
				ev.Title = dev.Title
				ev.Batch = dev.Batch
				ev.Ref = dev.Ref
				text = fmt.Sprintf("Discussion %s (%s): %s after round %d/%d", dev.Discussion, dev.Title, dev.State, dev.Round, dev.MaxRounds)
				if dev.Reason != "" {
					text += " — " + dev.Reason
				}
			}
		} else if referencesResult(m.Kind) {
			ev.Ref = m.Text
			if body, e := tx.resultNoticeBody(m.Text); e == nil {
				text = body
			}
		}
		ev.Text = short(text, 240)
		outEvents = append(outEvents, ev)
	}

	res := WaitResult{
		Team:      tx.ID,
		Workspace: tx.Root,
		Cursor:    cur,
		AllDone:   actorTasksAllDone(tx.team, actorID),
		More:      more,
		Events:    outEvents,
	}
	// Plugin watchers also listen for peer mail after the last task. Listing
	// expiry affects discovery only. Existing links survive until disconnect.
	if req.Stream && req.Token == "" && (res.AllDone || len(tx.Tasks) == 0) {
		var enabled bool
		err := tx.db.QueryRowContext(ctx, "SELECT enabled FROM session_endpoints WHERE team=? AND actor=? ORDER BY enabled DESC LIMIT 1", tx.ID, actorID).Scan(&enabled)
		if err == nil {
			res.AllDone = !enabled
		} else if !errors.Is(err, sql.ErrNoRows) {
			return WaitResult{}, err
		}
	}
	if len(msgs) > 0 {
		res.Prompt = rootWakePrompt(tx.team, msgs)
	}
	return res, nil
}

func actorTasksAllDone(t *team, actorID string) bool {
	for _, d := range t.Discussions {
		if d.Owner == actorID && (d.State == discussionStateRunning || d.State == discussionStateSynthesizing || d.State == discussionStateBlocked) {
			return false
		}
	}
	owned := 0
	for _, j := range t.Tasks {
		if j.Owner != actorID {
			continue
		}
		owned++
		if !j.finished() {
			return false
		}
	}
	return owned > 0
}
