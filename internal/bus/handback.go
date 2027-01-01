package bus

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const terminalBlockThreshold = 15 * time.Second

type terminalProbeHost interface {
	WorkerTerminals(context.Context, string, []string) (map[string]string, error)
}

type inputWait struct {
	Block, Task, Execution, Delivery string
	Since                            int64
	Notified                         bool
}

func (b *Broker) probeTerminalNeeds(ctx context.Context, key, session string, targets map[string]inputWait) error {
	host, ok := b.host.(terminalProbeHost)
	if !ok || session == "" || len(targets) == 0 {
		return nil
	}
	blocks := make([]string, 0, len(targets))
	for _, target := range targets {
		blocks = append(blocks, target.Block)
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	states, _ := host.WorkerTerminals(bounded, session, blocks)
	now := time.Now().UnixMilli()
	return b.update(ctx, key, func(tx *transaction) error {
		if tx.RexSession != session {
			return nil
		}
		for _, a := range tx.Members {
			if target, ok := targets[a.ID]; ok {
				if err := tx.recordTerminalState(a, target, states[target.Block], now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (tx *transaction) handback(a *member) (any, error) {
	if !a.Online || a.Starting || a.Busy || a.Current != "" || a.TurnEndAfter != 0 || a.LaunchUncertain ||
		a.UnclaimedLaunch || a.nativeHooks() && a.Session == "" {
		return nil, errors.New("handback requires a confirmed idle session with no offered delivery")
	}
	a.Held, a.TakenOver, a.ExitAfter = false, false, 0
	if j := tx.task(a.Active); j != nil && j.State == "assigned" && a.needsFreshLaunchForFollowUp() &&
		(j.Mode == "read" || j.ReplyWait == "") {
		a.ExitTask = j.ID
	}
	tx.dirty = true
	return object{"agent": a.ID, "held": false, "taken_over": false}, nil
}

func (t *team) needsInput(a *member) bool {
	w := a.InputWait
	j := t.task(a.Active)
	return w != nil && w.Notified && a.Online && j != nil &&
		w.Block == a.Block && w.Task == j.ID && w.Execution == j.Execution && w.Delivery == j.Message
}

func (tx *transaction) recordTerminalState(a *member, snap inputWait, state string, now int64) error {
	j := tx.task(a.Active)
	if !a.Online || a.Starting || a.Block != snap.Block || j == nil ||
		j.ID != snap.Task || j.Execution != snap.Execution || j.Message != snap.Delivery {
		return nil
	}
	if j.State != "running" && j.State != "assigned" {
		state = "idle"
	}
	w := a.InputWait
	same := w != nil && w.Block == snap.Block && w.Task == snap.Task &&
		w.Execution == snap.Execution && w.Delivery == snap.Delivery
	if state != "blocked" {
		if w != nil && (!same || state != "" || !w.Notified) {
			a.InputWait = nil
			tx.dirty = true
		}
		return nil
	}
	if !same {
		snap.Since = now
		a.InputWait = &snap
		tx.dirty = true
		return nil
	}
	if w.Notified || now-w.Since < terminalBlockThreshold.Milliseconds() {
		return nil
	}
	w.Notified = true
	tx.dirty = true
	body := fmt.Sprintf("Rex reports worker %s waiting for input at pane %s. Inspect the native terminal to continue.", a.ID, a.Block)
	notice := message{From: a.ID, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "worker.needs_input", Text: body}
	if _, err := tx.emit(notice); err != nil {
		return err
	}
	if root := tx.rootMember(); root != nil && root.ID != j.Owner {
		notice.To = root.ID
		_, err := tx.emit(notice)
		return err
	}
	return nil
}
