package bus

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
)

type workerClose struct {
	Session, Block string
	RetryAfter     int64
}

func (a *member) cancelExit() {
	a.ExitTask, a.ExitAfter = "", 0
}

// Give the final hook time to return and the scheduler a chance to reuse
// the session. Recheck ownership and the inbox before revoking the token.
func (tx *transaction) retireIfIdle(b *Broker, a *member) error {
	if a.ExitTask == "" {
		return nil
	}
	// Neither a missing first prompt nor a turnless follow-up proves the
	// native client is done using this pane.
	if a.nativeHooks() && a.Turn == "" && (a.TurnDelivery == "" || a.isFollowUp(a.TurnDelivery)) {
		return nil
	}
	j := tx.task(a.ExitTask)
	if j == nil || j.State != "done" || j.Hold || a.Parent == "" || !a.Online ||
		a.Busy || a.Held || a.Starting || a.Current != "" || a.Active != "" ||
		a.Block == "" || a.Block == tx.OriginBlock || tx.RexSession == "" {
		return nil
	}
	for _, child := range tx.Tasks {
		if child.Owner == a.ID && !child.finished() {
			return nil
		}
	}
	var unread bool
	if err := tx.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM deliveries
		WHERE actor=? AND state IN (`+unreadStates+`))`, a.ID).Scan(&unread); err != nil || unread {
		return err
	}
	if a.ExitAfter == 0 {
		a.ExitAfter = time.Now().Add(3 * time.Second).UnixMilli()
		tx.dirty = true
	}
	if delay := time.Until(time.UnixMilli(a.ExitAfter)); delay > 0 {
		b.scheduleWake("exit:"+a.ID, delay)
		return nil
	}
	// Persist the exact pane with the offline transition. A later assignment
	// can safely start a new process even if Rex is temporarily unavailable.
	if err := tx.markOffline(a); err != nil {
		return err
	}
	if tx.PendingCloses == nil {
		tx.PendingCloses = make(map[string]workerClose)
	}
	tx.PendingCloses[a.Block] = workerClose{Session: tx.RexSession, Block: a.Block}
	return nil
}

// Called under the scheduler's tick lock, so a new worker cannot start
// between the last-worker check and the Rex session inspection.
func (b *Broker) sessionToClean(t *team) (string, []string) {
	if t.SessionCleanupAt == 0 || t.RexSession == "" || len(t.PendingCloses) != 0 {
		delete(b.cleanupRetry, t.ID)
		return "", nil
	}
	if time.Now().Before(b.cleanupRetry[t.ID]) {
		return "", nil
	}
	var workers []string
	for _, m := range t.Members {
		if m.Parent == "" {
			continue
		}
		if m.Online || m.Starting {
			delete(b.cleanupRetry, t.ID)
			return "", nil
		}
		if m.Block != "" {
			workers = append(workers, m.Block)
		}
	}
	return t.RexSession, workers
}

func (b *Broker) cleanupSession(ctx context.Context, team, session string, workers []string) error {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	gone, err := b.host.CleanupSession(bounded, session, team, workers)
	cancel()
	if err != nil {
		if !errors.Is(err, rex.ErrWorkerRunning) {
			log.Printf("clean up team session %s: %v", session, err)
		}
		if b.cleanupRetry == nil {
			b.cleanupRetry = make(map[string]time.Time)
		}
		// Leave the persisted cleanup marker for a later daemon. Retry on
		// the regular liveness tick without extending the idle deadline.
		b.cleanupRetry[team] = time.Now().Add(15 * time.Second)
		return nil
	}
	delete(b.cleanupRetry, team)
	return b.update(ctx, team, func(tx *transaction) error {
		tx.SessionCleanupAt = 0
		if gone {
			tx.RexSession, tx.Anchor = "", ""
		}
		tx.dirty = true
		return nil
	})
}

func (b *Broker) closeRetired(ctx context.Context, team string, pane workerClose) error {
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := b.host.CloseWorker(bounded, pane.Session, pane.Block)
	cancel()
	return b.update(ctx, team, func(tx *transaction) error {
		if err != nil {
			log.Printf("close completed worker %s: %v", pane.Block, err)
			// Retry on the regular liveness probe, without spinning on notifications.
			pane.RetryAfter = time.Now().Add(15 * time.Second).Unix()
			tx.PendingCloses[pane.Block] = pane
		} else {
			delete(tx.PendingCloses, pane.Block)
		}
		tx.dirty = true
		return nil
	})
}
