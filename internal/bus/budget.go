package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
)

// Limits are cumulative for the team. Replacing a policy never resets usage.
type teamBudget struct {
	MaxAssignments int64  `json:"max_assignments,omitempty"`
	MaxCost        int64  `json:"max_cost_micros,omitempty"`
	Deadline       int64  `json:"deadline_ms,omitempty"`
	Notice         string `json:"notice,omitempty"`
}

type usageReport struct {
	Input     *int64 `json:"input_tokens,omitempty"`
	Output    *int64 `json:"output_tokens,omitempty"`
	CacheRead *int64 `json:"cache_read_tokens,omitempty"`
	Cost      *int64 `json:"cost_micros,omitempty"`
}

func init() {
	helpTopics["budget.set"] = helpTopic{summary: "Replace team dispatch limits (root only). Counts are cumulative. Running turns finish.", fields: map[string]string{
		"max_assignments": "Positive team-wide assignment count, including retries, reviews and discussion turns.",
		"max_cost_micros": "Reported spend threshold in millionths of a US dollar. Unreported costs remain unknown.",
		"seconds":         "Wall clock seconds starting now, up to one year.",
		"clear":           "Set true alone to remove all limits without resetting counters.",
	}}
	helpTopics["budget.status"] = helpTopic{summary: "Show limits, reported usage and missing observations by worker for this team."}
	helpTopics["usage.report"] = helpTopic{summary: "Record observed usage for one received assignment. Leave unknown fields out. Repeated reports must agree.", fields: map[string]string{
		"delivery":          "Assignment message ID. Workers may report only their own usage. The root can report delayed measurements.",
		"cost_micros":       "Cost in millionths of a US dollar.",
		"input_tokens":      "Reported input token count.",
		"output_tokens":     "Reported output token count.",
		"cache_read_tokens": "Reported cache read token count.",
	}}
	helpTopics["complete"].fields["usage"] = "Optional observed cost_micros, input_tokens, output_tokens and cache_read_tokens for this delivery. Never estimate."
}

func (tx *transaction) budgetCall(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "usage.report":
		var p struct {
			Delivery string
			usageReport
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		if err := tx.recordUsage(p.Delivery, p.usageReport); err != nil {
			return nil, err
		}
		return object{"delivery": p.Delivery, "status": "recorded"}, nil
	case "budget.set":
		if tx.me.Parent != "" {
			return nil, errors.New("only the root can set the team budget")
		}
		var p struct {
			MaxAssignments int64 `json:"max_assignments"`
			MaxCost        int64 `json:"max_cost_micros"`
			Seconds        int64
			Clear          bool
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		if p.MaxAssignments < 0 || p.MaxCost < 0 || p.Seconds < 0 || p.Seconds > 365*86400 || p.Clear != (p.Seconds == 0 && p.MaxAssignments == 0 && p.MaxCost == 0) {
			return nil, errors.New("supply positive budget limits or clear alone")
		}
		if err := tx.clearBudgetNotice(); err != nil {
			return nil, err
		}
		tx.Budget = nil
		if !p.Clear {
			tx.Budget = &teamBudget{MaxAssignments: p.MaxAssignments, MaxCost: p.MaxCost}
			if p.Seconds > 0 {
				tx.Budget.Deadline = time.Now().UnixMilli() + p.Seconds*1000
			}
		}
		tx.dirty = true
	default:
		if err := decode(raw, &struct{}{}); err != nil {
			return nil, err
		}
	}
	return tx.budgetStatus()
}

func (tx *transaction) recordUsage(delivery string, u usageReport) error {
	if u == (usageReport{}) {
		return errors.New("provide at least one observed usage counter")
	}
	for _, v := range []*int64{u.Input, u.Output, u.CacheRead, u.Cost} {
		if v != nil && (*v < 0 || *v > 1_000_000_000_000) {
			return errors.New("usage counters must be between zero and one trillion")
		}
	}
	m, err := tx.message(delivery)
	if err != nil || m.Kind != "task.assign" || m.State != "acknowledged" || tx.me.Parent != "" && m.To != tx.me.ID {
		return errors.New("usage requires a received assignment owned by this worker or team root")
	}
	// Fill missing observations while rejecting conflicting or duplicate charges.
	res, err := tx.db.Exec(`INSERT INTO assignment_usage(seq,input,output,cache_read,cost)
	VALUES(?,?,?,?,?) ON CONFLICT(seq) DO UPDATE SET
	input=coalesce(input,excluded.input),output=coalesce(output,excluded.output),
	cache_read=coalesce(cache_read,excluded.cache_read),cost=coalesce(cost,excluded.cost)
	WHERE (input IS NULL OR excluded.input IS NULL OR input=excluded.input)
	AND (output IS NULL OR excluded.output IS NULL OR output=excluded.output)
	AND (cache_read IS NULL OR excluded.cache_read IS NULL OR cache_read=excluded.cache_read)
	AND (cost IS NULL OR excluded.cost IS NULL OR cost=excluded.cost)`, m.Seq, u.Input, u.Output, u.CacheRead, u.Cost)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("usage disagrees with a previous report")
	}
	tx.dirty = true
	return nil
}

type memberUsage struct {
	Agent    string `json:"agent"`
	Provider string `json:"provider"`
	board.Usage
}
type budgetSnapshot struct {
	board.Usage
	Limits    *teamBudget   `json:"limits"`
	Exhausted string        `json:"exhausted"`
	Workers   []memberUsage `json:"workers"`
}

func (tx *transaction) budgetStatus() (budgetSnapshot, error) {
	s := budgetSnapshot{Limits: tx.Budget}
	rows, err := tx.db.Query(`SELECT recipient,count(*),coalesce(sum(input),0),coalesce(sum(output),0),coalesce(sum(cache_read),0),coalesce(sum(cost),0),
	count(*)-count(input),count(*)-count(output),count(*)-count(cache_read),count(*)-count(cost)
	FROM messages JOIN deliveries USING(seq) LEFT JOIN assignment_usage USING(seq)
	WHERE team=? AND kind='task.assign' AND state!='cancelled' GROUP BY recipient ORDER BY recipient`, tx.ID)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var w memberUsage
		if err := rows.Scan(&w.Agent, &w.Assignments, &w.Input, &w.Output, &w.CacheRead, &w.Cost, &w.MissingInput, &w.MissingOutput, &w.MissingCacheRead, &w.MissingCost); err != nil {
			return s, err
		}
		if m := tx.member(w.Agent); m != nil {
			w.Provider = m.Provider
		}
		s.Workers = append(s.Workers, w)
		s.Assignments += w.Assignments
		s.Input += w.Input
		s.Output += w.Output
		s.CacheRead += w.CacheRead
		s.Cost += w.Cost
		s.MissingInput += w.MissingInput
		s.MissingOutput += w.MissingOutput
		s.MissingCacheRead += w.MissingCacheRead
		s.MissingCost += w.MissingCost
	}
	if tx.Budget != nil {
		switch b := tx.Budget; {
		case b.MaxCost > 0 && s.Cost >= b.MaxCost:
			s.Exhausted = "max_cost_micros"
		case b.Deadline > 0 && time.Now().UnixMilli() >= b.Deadline:
			s.Exhausted = "seconds"
		case b.MaxAssignments > 0 && s.Assignments >= b.MaxAssignments:
			s.Exhausted = "max_assignments"
		}
	}
	return s, rows.Err()
}

func (tx *transaction) dispatchStop() (string, error) {
	if tx.Budget == nil {
		return "", nil
	}
	s, err := tx.budgetStatus()
	return s.Exhausted, err
}

func (tx *transaction) dispatchAllowed() (bool, error) {
	return tx.checkDispatch(false)
}

func (tx *transaction) clearBudgetNotice() error {
	if tx.Budget == nil || tx.Budget.Notice == "" {
		return nil
	}
	if err := tx.cancelUnread(tx.Budget.Notice); err != nil {
		return err
	}
	tx.Budget.Notice = ""
	tx.dirty = true
	return nil
}

// A queued assignment has already consumed its count slot. Recheck
// time and spend before offering it, without interrupting an offered turn.
func (tx *transaction) budgetOfferFilter(a *member) (string, error) {
	if tx.Budget == nil || a.Active == "" || a.Current != "" {
		return "", nil
	}
	if j := tx.task(a.Active); j == nil || j.State != "assigned" {
		return "", nil
	}
	allowed, err := tx.checkDispatch(true)
	if err != nil || allowed {
		return "", err
	}
	return " AND (m.kind!='task.assign' OR d.state!='queued')", nil
}

func (tx *transaction) checkDispatch(reserved bool) (bool, error) {
	stop, err := tx.dispatchStop()
	if err != nil {
		return false, err
	}
	// A withdrawn unread delivery releases its slot. Once work resumes,
	// the next limit hit needs a fresh notice.
	if stop == "" {
		return true, tx.clearBudgetNotice()
	}
	if reserved && stop == "max_assignments" {
		return true, nil
	}
	if tx.Budget.Notice == "" {
		root := tx.rootMember()
		m, err := tx.emit(message{From: root.ID, To: root.ID, Kind: "budget.exhausted", Text: fmt.Sprintf("Team dispatch paused at %s. Inspect budget.status and use budget.set to resume.", stop)})
		if err != nil {
			return false, err
		}
		tx.Budget.Notice = m.ID
	}
	return false, nil
}
