package bus

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type rootWaker interface {
	WakeRoot(ctx context.Context, agent, session, prompt string) error
}

const (
	wakeKindsSQL = `'task.result','task.review','task.rebase_conflict','task.integration_blocked','task.blocked','task.failed',
		'task.cancel','context.updated','decision.request','decision.response','message.question','message.send','message.reply'`
	wakePageSize   = 50
	maxWakeRetries = 3
)

func supportsRootPush(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex", "opencode":
		return true
	default:
		return false
	}
}

func (tx *transaction) rootMember() *member {
	for _, a := range tx.Members {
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

func rootDelegateNext(mainAgent string, writeMode bool) string {
	var wait string
	switch strings.ToLower(strings.TrimSpace(mainAgent)) {
	case "claude code", "claude":
		wait = "Run watch_command with --stream in Monitor, or run it in a background shell that notifies this session."
	case "codex", "opencode", "pi", "omp":
		wait = "Agenta can automatically wake this session after agenta install. Use watch_command if wake is unavailable."
	default:
		wait = "Run watch_command in the background if the shell can notify this session. Otherwise wait in the foreground."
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
		selectMsg+` AND d.actor=? AND d.state='queued' AND m.seq>? AND m.kind IN (`+wakeKindsSQL+`) ORDER BY m.seq LIMIT ?`,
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
		if m.Task != "" {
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
		maxSeq = lastSeq
		summary = rootWakeSummary(tx.team, msgs)
		prompt = rootWakePrompt(tx.team, msgs)
		return nil
	})
	if err != nil || maxSeq == 0 {
		b.clearWakeDebounce(k)
		return err
	}
	if active, rem := b.watcherRemaining(k); active {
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
