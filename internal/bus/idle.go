package bus

import (
	"context"
	"time"
)

// Touch starts a new idle period after a client operation. Scheduler commits
// also update lastActivity, so worker retirement starts a full idle period.
func (b *Broker) Touch() {
	b.mu.Lock()
	b.lastActivity = time.Now()
	b.mu.Unlock()
}

// IdleDelay returns zero only when the daemon may stop. Called on an accept
// timeout with no requests in flight, never on the normal request path.
func (b *Broker) IdleDelay(ctx context.Context, timeout time.Duration) time.Duration {
	b.mu.Lock()
	remaining := time.Until(b.lastActivity.Add(timeout))
	watching := len(b.watchers) > 0 || len(b.waiting) > 0 || len(b.wakeTimers) > 0
	b.mu.Unlock()
	if remaining > 0 {
		return remaining
	}
	if watching || !b.tick.TryLock() {
		return min(timeout, time.Second)
	}
	defer b.tick.Unlock()
	keys, err := b.keys(ctx)
	if err != nil {
		return timeout
	}
	for _, key := range keys {
		busy, err := b.hasWork(ctx, key)
		if err != nil || busy {
			return timeout
		}
	}
	return 0
}

func (b *Broker) hasWork(ctx context.Context, key string) (bool, error) {
	db, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err := tx.loadTeam(key); err != nil {
		return false, err
	}
	// Retained terminals can outlive this daemon. Other cleanup failures
	// still need the scheduler to retry before idle exit.
	if len(tx.PendingCloses) > 0 || (tx.SessionCleanupAt != 0 && tx.RexSession != "" && !b.cleanupRetry[key].retained) {
		return true, nil
	}
	for _, m := range tx.Members {
		if m.Parent != "" && (m.Online || m.Starting || m.Busy || m.ExitTask != "") {
			return true, nil
		}
	}
	stop, err := tx.dispatchStop()
	if err != nil {
		return false, err
	}
	for _, d := range tx.Discussions {
		if stop == "" && (d.State == discussionStateRunning || d.State == discussionStateSynthesizing) {
			return true, nil
		}
	}
	for _, j := range tx.Tasks {
		switch j.State {
		case "waiting":
			if stop == "" {
				return true, nil
			}
		case "preparing", "assigned", "running", awaitingPeerReply, "awaiting_children", "pending_integration", "integrating":
			return true, nil
		}
	}
	if !supportsRootPush(tx.MainAgent) || tx.MainSession == "" {
		return false, nil
	}
	// A queued result for a host without push, or an already notified result,
	// stays on disk without keeping the process alive.
	msgs, err := tx.rootPending(ctx, tx.RootWakeSeq)
	if err != nil || len(msgs) == 0 {
		return false, err
	}
	return tx.RootWakeFailures < maxWakeRetries || msgs[len(msgs)-1].Seq != tx.RootWakeFailedSeq, nil
}
