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
	Team   string        `json:"team,omitempty"`
	Token  string        `json:"-"`
	After  int64         `json:"after,omitempty"`
	Until  string        `json:"until,omitempty"`
	Stream bool          `json:"stream,omitempty"`
	Wait   time.Duration `json:"wait_ns,omitempty"`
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
	teamID, actorID, err := b.resolveWaitTarget(ctx, req)
	if err != nil {
		return WaitResult{}, err
	}
	if req.Token == "" {
		release := b.WatchTeam(teamID)
		defer func() {
			if ctx.Err() == nil {
				b.ExtendWatcher(teamID, watcherGraceWindow)
			}
			release()
		}()
	}

	deadline := time.Now().Add(req.Wait)
	for {
		changed := b.watch()
		res, err := b.inspectWait(ctx, teamID, actorID, req.After)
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
			return b.inspectWait(ctx, teamID, actorID, req.After)
		case <-changed:
			timer.Stop()
		}
	}
}

func (b *Broker) resolveWaitTarget(ctx context.Context, req WaitRequest) (teamID, actorID string, err error) {
	if req.Token != "" {
		err = b.db.QueryRowContext(ctx, "SELECT team,actor FROM identities WHERE key=?", workerKey(req.Token)).Scan(&teamID, &actorID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", errors.New("unknown worker identity")
		}
		return teamID, actorID, err
	}
	teamID = strings.TrimSpace(req.Team)
	if teamID == "" {
		return "", "", errors.New("specify --team or run inside a managed worker")
	}
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", "", err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", errors.New("unknown team")
		}
		return "", "", err
	}
	root := tx.rootMember()
	if root == nil {
		return "", "", errors.New("team has no root member")
	}
	return teamID, root.ID, nil
}

func (b *Broker) inspectWait(ctx context.Context, teamID, actorID string, after int64) (WaitResult, error) {
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WaitResult{}, err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		return WaitResult{}, err
	}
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
		} else if m.Kind == "task.result" || m.Kind == "task.review" || m.Kind == "context.updated" {
			ev.Ref = m.Text
			var body string
			if db.QueryRowContext(ctx, "SELECT body FROM results WHERE team=? AND ref=?", teamID, m.Text).Scan(&body) == nil {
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
