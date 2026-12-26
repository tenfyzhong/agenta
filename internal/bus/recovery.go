package bus

import (
	"context"
	"errors"
	"time"
)

type probeHost interface {
	Alive(context.Context, string) (bool, error)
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
		if err = b.update(ctx, k, func(tx *transaction) error {
			for _, a := range tx.Members {
				if a.Online && !a.Starting && a.Block != "" {
					live = append(live, *a)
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
				if tx.me.Block != a.Block || !tx.me.Online || tx.me.Starting {
					return nil
				}
				_, e := tx.worker(ctx, "offline", nil)
				return e
			}); e != nil {
				return e
			}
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
	for target := m.To; target != ""; target = b.waiting[target] {
		if target == m.From {
			return nil, errors.New("reply wait cycle. Read the inbox before waiting again")
		}
	}
	b.waiting[m.From] = m.To
	return func() { b.mu.Lock(); delete(b.waiting, m.From); b.mu.Unlock() }, nil
}
