package bus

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

func (a *member) acceptsNativeStart(p hookEvent, delivery string) bool {
	if a.EndedTurns[p.Turn] {
		return false
	}
	if delivery != "" {
		return delivery == a.Current
	}
	// An unmarked manual turn cannot claim a pending delivery.
	return a.Current == "" || a.Session != "" || p.Session == ""
}

// Return nil to let the ordinary Stop or interrupt handler finish this turn.
func (tx *transaction) checkNativeEnd(a *member, p hookEvent) (object, error) {
	ignored := object{"status": "ignored"}
	if !a.Busy || a.EndedTurns[p.Turn] {
		return ignored, nil
	}
	// TurnDelivery survives an explicit report until the native turn ends.
	followUp := a.isFollowUp(a.TurnDelivery)
	if followUp && a.Turn != "" && p.Turn == "" {
		return ignored, nil
	}
	missingStartID := a.Turn == ""
	if missingStartID {
		a.Turn = p.Turn
	}
	if a.Turn != "" {
		// A later assignment may miss its prompt hook, leaving no current
		// turn ID to compare against callbacks from earlier assignments.
		if a.EndedTurns == nil {
			a.EndedTurns = make(map[string]bool)
		}
		a.EndedTurns[a.Turn] = true
	}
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
	if matched && p.Turn != "" {
		if j := tx.task(a.Active); j != nil && j.Message == a.Current {
			return tx.awaitResult(j, "The prompt hook did not identify this turn. Complete the current delivery or retry it.")
		}
	}
	return ignored, nil
}

func (tx *transaction) awaitResult(j *task, reason string) (object, error) {
	j.State, j.Reason = "awaiting_result", reason
	_, err := tx.emit(message{From: tx.me.ID, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "task.blocked", Text: reason})
	return object{"status": j.State}, err
}
