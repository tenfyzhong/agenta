package bus

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type rootWaker interface {
	WakeRoot(ctx context.Context, agent, session, prompt string) error
}

type rootWakeProbe interface {
	CanWakeRoot(ctx context.Context, agent, session string) bool
}

const (
	wakeKindsSQL = `'budget.exhausted','task.result','task.review','task.rebase_conflict','task.integration_blocked','task.blocked','task.failed',
		'task.cancel','context.updated','decision.request','decision.response','message.question','message.send','message.reply',
		'discussion.turn_ready','discussion.converged','discussion.synthesized','discussion.max_rounds','discussion.blocked',
		'session.invited','session.connected','session.message','session.reply','team.transfer_requested','dashboard.action',
		'task.reply_required','worker.needs_input','task.overlap','artifact.published'`
	wakePageSize   = 50
	maxWakeRetries = 3
)

const (
	wakeModePush           = "push"
	wakeModePluginWatch    = "plugin_watch"
	wakeModeBackgroundWait = "background_wait"
	wakeModeWait           = "wait"
)

func supportsRootPush(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex", "opencode", "open code":
		return true
	default:
		return false
	}
}

func (b *Broker) probeRootPush(ctx context.Context, r Request) bool {
	agent := strings.TrimSpace(r.MainAgent)
	session := strings.TrimSpace(r.MainSession)
	if agent == "" || session == "" {
		if savedAgent, savedSession := b.lookupRootIdentity(ctx, r); savedAgent != "" || savedSession != "" {
			if agent == "" {
				agent = savedAgent
			}
			if session == "" {
				session = savedSession
			}
		}
	}
	if !supportsRootPush(agent) || session == "" {
		return false
	}
	if probe, ok := b.host.(rootWakeProbe); ok {
		return probe.CanWakeRoot(ctx, agent, session)
	}
	_, ok := b.host.(rootWaker)
	return ok
}

func (b *Broker) lookupRootIdentity(ctx context.Context, r Request) (string, string) {
	scope, err := b.resolveRootWatch(ctx, r)
	if err != nil {
		return "", ""
	}
	teamID := scope.teamID
	if teamID == "" {
		return "", ""
	}
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", ""
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		return "", ""
	}
	return strings.TrimSpace(tx.MainAgent), strings.TrimSpace(tx.MainSession)
}

func (tx *transaction) rootWakeMode() string {
	agent := strings.ToLower(strings.TrimSpace(tx.MainAgent))
	session := strings.TrimSpace(tx.MainSession)
	switch agent {
	case "codex", "opencode", "open code":
		if tx.pushReady && session != "" {
			return wakeModePush
		}
		return wakeModeWait
	case "pi", "omp":
		return wakeModePluginWatch
	case "antigravity", "agy", "claude code", "claude":
		return wakeModeBackgroundWait
	default:
		return wakeModeWait
	}
}

func (t *team) rootMember() *member {
	for _, a := range t.Members {
		if a.Parent == "" {
			return a
		}
	}
	return nil
}

func (tx *transaction) latestActorSeq(actorID string) int64 {
	var seq int64
	_ = tx.db.QueryRow(`SELECT coalesce(MAX(m.seq), 0) FROM messages m JOIN deliveries d USING(seq) WHERE m.team=? AND d.actor=?`, tx.ID, actorID).Scan(&seq)
	return seq
}

func rootDelegateNext(mode, mainAgent string, writeMode bool) string {
	var wait string
	switch mode {
	case wakeModePush:
		wait = "Agenta will automatically wake this session. End your turn without polling."
	case wakeModePluginWatch:
		wait = "Agenta will automatically wake this session after agenta install; end your turn without polling, or run watch_command if wake is unavailable."
	case wakeModeBackgroundWait:
		switch strings.ToLower(strings.TrimSpace(mainAgent)) {
		case "claude code", "claude":
			wait = "Run watch_command with --stream in Monitor, or run it once in a background shell without polling."
		default:
			wait = "Run watch_command once in the background and end your turn to wait for notification; do not poll."
		}
	default:
		if supportsRootPush(mainAgent) {
			wait = "Automatic wake is unavailable; run watch_command once in the background or foreground without short polling loops."
		} else {
			wait = "Run watch_command once in the background if the shell notifies this session, otherwise once in the foreground without polling."
		}
	}
	next := wait + " On wake run agenta call receive. See agenta help collect for the batch."
	if writeMode {
		next += " Review task.review before accepting. For task.rebase_conflict see agenta help integrate."
	}
	return next
}

func (tx *transaction) rootPending(ctx context.Context, after int64) ([]message, error) {
	root := tx.rootMember()
	if root == nil {
		return nil, nil
	}
	return tx.pendingEvents(ctx, root.ID, after, wakePageSize)
}

func (tx *transaction) pendingEvents(ctx context.Context, actor string, after int64, limit int) ([]message, error) {
	rows, err := tx.db.QueryContext(ctx,
		selectMsg+` AND d.actor=? AND d.state='queued' AND m.seq>? AND m.kind IN (`+wakeKindsSQL+`)`+availableInvitations+` ORDER BY m.seq LIMIT ?`,
		tx.ID, actor, after, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var msgs []message
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

func rootWakeSummary(t *team, msgs []message) string {
	var parts []string
	limit := min(len(msgs), 4)
	for _, m := range msgs[:limit] {
		label := m.Kind
		if strings.HasPrefix(m.Kind, "discussion.") {
			if dev, ok := decodeDiscussionEvent(t, m.Text); ok && dev.Title != "" {
				label += ": " + dev.Title
			}
		} else if m.Task != "" {
			if j := t.task(m.Task); j != nil && j.Title != "" {
				label += ": " + j.Title
			}
		}
		parts = append(parts, label)
	}
	summary := strings.Join(parts, "; ")
	if len(msgs) > limit {
		summary += fmt.Sprintf("; +%d more", len(msgs)-limit)
	}
	return summary
}

func rootWakePrompt(t *team, msgs []message) string {
	header := "Agenta update for team " + t.ID
	if title := t.publicTitle(); title != "" {
		header += " (" + title + ")"
	}
	noun := "event"
	if len(msgs) != 1 {
		noun = "events"
	}
	summary := rootWakeSummary(t, msgs)
	if t.ControlKey != "" {
		return fmt.Sprintf(
			"%s: %d new %s ready (%s). Run AGENTA_TEAM=%s agenta call receive in this session until the inbox is empty. Team workspace: %q.",
			header, len(msgs), noun, summary, t.ID, t.Root,
		)
	}
	return fmt.Sprintf(
		"%s: %d new %s ready (%s). In workspace %q, run agenta call receive in this session until the inbox is empty. Then use agenta help collect for results.",
		header, len(msgs), noun, summary, t.Root,
	)
}

func (b *Broker) wakeRoot(ctx context.Context, k string) error {
	waker, ok := b.host.(rootWaker)
	if !ok {
		return nil
	}
	var agent, session, prompt, summary, rootID string
	var maxSeq int64
	var watch rootWatch
	now := time.Now().Unix()

	err := b.update(ctx, k, func(tx *transaction) error {
		if !supportsRootPush(tx.MainAgent) || strings.TrimSpace(tx.MainSession) == "" {
			return nil
		}
		root := tx.rootMember()
		if root == nil {
			return nil
		}
		msgs, err := tx.rootPending(ctx, tx.RootWakeSeq)
		if err != nil || len(msgs) == 0 {
			return err
		}
		lastSeq := msgs[len(msgs)-1].Seq
		if lastSeq == tx.RootWakeFailedSeq && tx.RootWakeFailures > 0 {
			if tx.RootWakeFailures >= maxWakeRetries {
				return nil
			}
			backoff := int64(15 * tx.RootWakeFailures)
			if now-tx.RootWakeAt < backoff {
				return nil
			}
		}
		agent = tx.MainAgent
		session = tx.MainSession
		rootID = root.ID
		watch = tx.rootWatch()
		maxSeq = lastSeq
		summary = rootWakeSummary(tx.team, msgs)
		prompt = rootWakePrompt(tx.team, msgs)
		return nil
	})
	if err != nil || maxSeq == 0 {
		b.clearWakeDebounce(k)
		return err
	}
	if active, rem := b.watcherRemaining(watch); active {
		if rem > 0 {
			b.scheduleWake(k, rem+50*time.Millisecond)
		}
		return nil
	}
	if b.deferWake(k, maxSeq) {
		return nil
	}
	wakeErr := waker.WakeRoot(ctx, agent, session, prompt)
	return b.update(ctx, k, func(tx *transaction) error {
		now := time.Now().Unix()
		tx.RootWakeAt = now
		tx.dirty = true
		if wakeErr != nil {
			if tx.RootWakeFailedSeq == maxSeq {
				tx.RootWakeFailures++
			} else {
				tx.RootWakeFailedSeq = maxSeq
				tx.RootWakeFailures = 1
			}
			return tx.dashboardEvent(now, "", rootID, "root.wake_failed", agent+": "+wakeErr.Error())
		}
		if maxSeq > tx.RootWakeSeq {
			tx.RootWakeSeq = maxSeq
		}
		tx.RootWakeFailedSeq = 0
		tx.RootWakeFailures = 0
		return tx.dashboardEvent(now, "", rootID, "root.wake_sent", summary)
	})
}
