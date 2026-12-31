package bus

import (
	"strings"
	"time"
)

// Claude may omit the final turn ID. Leave a short window for an explicit
// report or a correlated hook before another assignment can start.
const nativeEndGrace = 3 * time.Second

const missingTurnReason = "No matching turn ID. Complete the current delivery explicitly or retry it."

func (r *Request) workerSession(provider string) string {
	switch provider {
	case "codex":
		return r.CodexThread
	case "claude":
		return r.ClaudeSession
	default:
		return ""
	}
}

func (a *member) nativeHooks() bool {
	return a.Provider == "codex" || a.Provider == "claude"
}

// A turnless Claude callback is unambiguous only on the first delivery.
func (a *member) firstClaudeDelivery() bool {
	return a.Provider == "claude" && a.TurnDelivery != "" && a.TurnDelivery == a.FirstDelivery
}

func (a *member) matchesCancelledTurn(p hookEvent) bool {
	if p.Turn == a.Turn {
		return p.Turn != "" || !a.nativeHooks() || a.firstClaudeDelivery()
	}
	// Antigravity reads the optional transcript independently at each
	// hook. One missing ID is safe only within the bound session.
	return (a.Provider == "agy" || a.Provider == "antigravity") &&
		(p.Turn == "" || a.Turn == "") && a.Session != "" && p.Session == a.Session
}

func (a *member) acceptsNativeStart(p hookEvent, delivery string) bool {
	if a.EndedTurns[p.Turn] {
		return false
	}
	if delivery != "" {
		return delivery == a.Current
	}
	// An unmarked manual turn is meaningful only in the bound session.
	return a.Session != ""
}

func (a *member) releaseDelivery() {
	if a.Provider == "claude" && a.Current == a.TurnDelivery && a.isFollowUp(a.Current) &&
		(a.TurnEndAfter != 0 || !a.Busy && a.Turn == "") && a.Online {
		// A late callback may have arrived before the report. Start the
		// grace period at the later of the two.
		a.deferNativeEnd()
	}
	a.Current = ""
}

func (a *member) deferNativeEnd() {
	a.Busy = true
	a.TurnEndAfter = time.Now().Add(nativeEndGrace).UnixMilli()
}

// Follow-up callbacks without a turn ID must never publish their text.
// Codex normally supplies a turn ID, so wait for it before automatic wake.
// Claude relies on explicit reports and manual follow-up delivery.
func (tx *transaction) turnlessEnd(a *member, p hookEvent) (object, error) {
	ignored := object{"status": "ignored"}
	if a.Provider != "claude" {
		return ignored, nil
	}
	if a.TurnEndAfter == 0 {
		a.deferNativeEnd()
		tx.dirty = true
	}
	if a.Current != a.TurnDelivery || p.Kind == "stop" && strings.TrimSpace(p.Text) != "" {
		return ignored, nil
	}
	if j := tx.task(a.Active); j != nil && j.Message == a.Current {
		return tx.awaitResult(j, missingTurnReason)
	}
	return ignored, nil
}

func (a *member) recordEndedTurn() {
	if a.Turn == "" {
		return
	}
	if a.EndedTurns == nil {
		a.EndedTurns = make(map[string]bool)
	}
	a.EndedTurns[a.Turn] = true
}

func (a *member) settleUnconfirmedTurn() {
	// Ignore delayed callbacks for the old prompt, but keep the pane open
	// because the end event did not confirm that prompt's turn ID.
	a.recordEndedTurn()
	a.Busy, a.TurnEndAfter, a.Turn = false, 0, ""
}

func (tx *transaction) settleNativeEnds(b *Broker) error {
	for _, a := range tx.Members {
		if a.TurnEndAfter == 0 {
			continue
		}
		if delay := time.Until(time.UnixMilli(a.TurnEndAfter)); delay > 0 {
			b.scheduleWake("end:"+a.ID, delay)
			continue
		}
		a.settleUnconfirmedTurn()
		tx.dirty = true
		if a.Current == "" || a.Current != a.TurnDelivery {
			continue
		}
		if _, err := tx.unreportedEnd(a, missingTurnReason); err != nil {
			return err
		}
	}
	return nil
}

func (tx *transaction) unreportedEnd(a *member, reason string) (object, error) {
	if j := tx.task(a.Active); j != nil && j.Message == a.Current {
		return tx.awaitResult(j, reason)
	}
	// Leave unanswered questions available through receive and send(reply_to)
	// without reserving the worker for a turn that already ended.
	m, err := tx.message(a.Current)
	if err != nil {
		return nil, err
	}
	a.Current = ""
	if m.Kind == "message.question" || m.Kind == "decision.request" {
		err = tx.setState(m.ID, "uncertain")
	}
	return object{"status": "ignored"}, err
}

// Return nil to let the ordinary Stop or interrupt handler finish this turn.
func (tx *transaction) checkNativeEnd(a *member, p hookEvent) (object, error) {
	ignored := object{"status": "ignored"}
	if !a.Busy || a.EndedTurns[p.Turn] {
		return ignored, nil
	}
	// TurnDelivery survives an explicit report until the native turn ends.
	followUp := a.isFollowUp(a.TurnDelivery)
	if followUp && p.Turn == "" {
		return tx.turnlessEnd(a, p)
	}
	a.TurnEndAfter = 0
	missingStartID := a.Turn == ""
	if missingStartID {
		a.Turn = p.Turn
	}
	a.recordEndedTurn()
	if a.Current == "" {
		return nil, nil
	}
	matched := a.Current == a.TurnDelivery
	if matched && (!followUp || !missingStartID) {
		return nil, nil
	}
	// Manual turns and ambiguous callbacks cannot report an assignment.
	// Current still prevents wake and retirement until an explicit report.
	a.Busy = false
	tx.dirty = true
	if matched {
		if p.Kind == "interrupt" {
			return tx.unreportedEnd(a, "The worker reported an interruption without a matching prompt. Check the worker before retrying.")
		}
		return tx.unreportedEnd(a, "The prompt hook did not identify this turn. Complete the current delivery or retry it.")
	}
	return ignored, nil
}

func (tx *transaction) awaitResult(j *task, reason string) (object, error) {
	if j.State == "awaiting_result" {
		return object{"status": j.State}, nil
	}
	j.State, j.Reason = "awaiting_result", reason
	if j.Discussion != "" {
		return object{"status": j.State}, tx.onDiscussionTurnFailed(j, j.State, reason)
	}
	_, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "task.blocked", Text: reason})
	return object{"status": j.State}, err
}
