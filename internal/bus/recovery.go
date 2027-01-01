package bus

import (
	"context"
	"errors"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
)

type probeHost interface {
	Alive(context.Context, string) (bool, error)
}

type workerPaneHost interface {
	WorkerPaneSession(ctx context.Context, block string, pid int, previousSession string) (string, error)
}

type workerPaneTarget struct {
	previousSession string
	session         string
}

const launchUncertainReason = "Launch outcome uncertain. Check the terminal before retrying. Retry only if the worker did not start."

// Authenticate again after the Rex lookup. The owner might have retried
// the missing launch and rotated the worker credential while Rex replied.
func (b *Broker) registerWorkerPane(ctx context.Context, r Request) (any, error) {
	if r.Token == "" {
		return nil, errors.New("only a worker can register a pane")
	}
	var p struct {
		Block string
		PID   int
		Proof string
	}
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	if p.Block == "" || p.PID <= 0 || p.Proof == "" {
		return nil, errors.New("worker pane registration requires a block ID, process ID and launch proof")
	}
	proofHash := hash(p.Proof)
	var target workerPaneTarget
	status, err := b.updateWorkerPane(ctx, r, p.Block, proofHash, &target)
	if err != nil {
		return nil, err
	}
	if status == "verify" {
		host, ok := b.host.(workerPaneHost)
		if !ok {
			return nil, errors.New("worker pane recovery requires Rex process verification")
		}
		bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		session, err := host.WorkerPaneSession(bounded, p.Block, p.PID, target.previousSession)
		if err != nil {
			if ctx.Err() == nil && (errors.Is(err, rex.ErrWorkerPaneVerificationUnavailable) || errors.Is(err, context.DeadlineExceeded)) {
				return object{"status": "pending"}, nil
			}
			return nil, err
		}
		if session == "" {
			return nil, errors.New("worker pane is unavailable")
		}
		target.session = session
		if status, err = b.updateWorkerPane(ctx, r, p.Block, proofHash, &target); err != nil {
			return nil, err
		}
	}
	return object{"status": status}, nil
}

func (b *Broker) updateWorkerPane(ctx context.Context, r Request, block, proofHash string, target *workerPaneTarget) (string, error) {
	db, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db, host: b.host, home: b.home}
	if err := tx.identify(r); err != nil {
		return "", err
	}
	a := tx.me
	if a.Parent == "" || !a.Online {
		return "", errors.New("pane registration requires an active worker")
	}
	if a.PaneProofHash != proofHash {
		return "", errors.New("pane registration does not match the worker launch")
	}
	if a.Starting {
		return "pending", nil
	}
	if a.Block != "" {
		if a.Block != block {
			return "", errors.New("worker is already associated with a different pane")
		}
		return "registered", nil
	}
	if !a.LaunchUncertain {
		return "ignored", nil
	}
	if target.session == "" {
		target.previousSession = tx.RexSession
		return "verify", nil
	}
	if tx.RexSession != target.previousSession {
		// The prior lookup cannot establish that the new recorded target
		// has disappeared. Check again with a fresh snapshot.
		return "pending", nil
	}
	if block == tx.OriginBlock {
		return "", errors.New("worker pane is outside the expected Rex target")
	}
	for _, peer := range tx.Members {
		if peer != a && peer.Block == block {
			return "", errors.New("pane belongs to another worker")
		}
	}
	a.Block, a.LaunchUncertain = block, false
	tx.RexSession, tx.Anchor, tx.SessionCleanupAt = target.session, block, 0
	if err := tx.confirmLaunch(tx.task(a.Active)); err != nil {
		return "", err
	}
	tx.dirty = true
	return "registered", tx.commit(b)
}

func (tx *transaction) confirmLaunch(j *task) error {
	if j == nil || j.Reason != launchUncertainReason {
		return nil
	}
	j.Reason = ""
	tx.dirty = true
	if err := tx.updateQueuedNotice(j, j.Owner, "task.blocked", launchUncertainReason, "cancelled"); err != nil {
		return err
	}
	if j.Discussion != "" {
		if err := tx.updateQueuedNotice(j, j.Owner, "discussion.blocked", "", "cancelled"); err != nil {
			return err
		}
		tx.syncDiscussionState(tx.discussion(j.Discussion))
	}
	return nil
}

func (a *member) hasUnconfirmedLaunch(j *task) bool {
	// A prompt hook proves the process started even before its first receipt.
	// Missing pane registration must never allow retrying a later assignment.
	return a != nil && a.Online && !a.Busy && a.LaunchUncertain && a.Block == "" &&
		(a.FirstDelivery == "" || a.FirstDelivery == j.Message) && a.TurnDelivery != j.Message &&
		j.State == "assigned" && a.Active == j.ID && a.Current == j.Message
}

func (tx *transaction) releaseUnconfirmedLaunch(j *task, a *member) error {
	if err := tx.setState(j.Message, "cancelled"); err != nil {
		return err
	}
	a.Active, a.Current, a.Busy = "", "", false
	return tx.markOffline(a)
}

// Probe reconciles worker deaths missed by session-end hooks. Loss of the
// Rex connection alone is not evidence of an exit.
func (b *Broker) Probe(ctx context.Context) error {
	host, ok := b.host.(probeHost)
	if !ok {
		return nil
	}
	keys, err := b.keys(ctx)
	if err != nil {
		return err
	}
	for _, k := range keys {
		var live []member
		var session string
		targets := make(map[string]inputWait)
		if err = b.update(ctx, k, func(tx *transaction) error {
			session = tx.RexSession
			for _, a := range tx.Members {
				if a.Online && !a.Starting && a.Block != "" {
					live = append(live, *a)
					if j := tx.task(a.Active); j != nil && (a.InputWait != nil || j.State == "running" || j.State == "assigned") {
						targets[a.ID] = inputWait{Block: a.Block, Task: j.ID, Execution: j.Execution, Delivery: j.Message}
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, a := range live {
			c, cancel := context.WithTimeout(ctx, 2*time.Second)
			alive, e := host.Alive(c, a.Block)
			cancel()
			if alive || e != nil {
				continue
			}
			if e = b.update(ctx, k, func(tx *transaction) error {
				tx.me = tx.member(a.ID)
				if tx.me == nil || tx.me.Block != a.Block || !tx.me.Online || tx.me.Starting {
					return nil
				}
				_, e := tx.worker(ctx, "offline", nil)
				return e
			}); e != nil {
				return e
			}
		}
		if err := b.probeTerminalNeeds(ctx, k, session, targets); err != nil {
			return err
		}
	}
	return nil
}
func (b *Broker) keys(ctx context.Context) ([]string, error) {
	rows, e := b.db.QueryContext(ctx, "SELECT id FROM teams")
	if e != nil {
		return nil, e
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (b *Broker) waitEdge(ctx context.Context, r Request, reply string) (func(), error) {
	db, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db}
	if err = tx.identify(r); err != nil {
		return nil, err
	}
	m, err := tx.message(reply)
	if err != nil || m.From != tx.me.ID {
		return nil, errors.New("wait for a message sent by this member")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.waiting == nil {
		b.waiting = map[string]string{}
	}
	if _, ok := b.waiting[m.From]; ok {
		return nil, errors.New("a reply wait is already active")
	}
	edges, err := tx.activeQuestionEdges(time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if edges[m.From] != "" {
		return nil, errors.New("this task is already suspended for a reply. End the current turn")
	}
	if replyWouldCycle(m.From, m.To, func(id string) string {
		if peer := edges[id]; peer != "" {
			return peer
		}
		return b.waiting[id]
	}) {
		return nil, errors.New("reply wait cycle. Read the inbox before waiting again")
	}
	b.waiting[m.From] = m.To
	return func() { b.mu.Lock(); delete(b.waiting, m.From); b.mu.Unlock() }, nil
}
